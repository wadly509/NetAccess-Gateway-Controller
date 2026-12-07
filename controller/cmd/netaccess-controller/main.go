// Command netaccess-controller runs the NetAccess controller: the API of the
// dashboard and the hub the gateways connect to.
package main

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/term"

	"netaccess/controller/internal/api"
	"netaccess/controller/internal/auth"
	"netaccess/controller/internal/config"
	"netaccess/controller/internal/hub"
	"netaccess/controller/internal/store"
	"netaccess/controller/internal/tlsself"
	"netaccess/protocol"
)

const usage = `usage:
  netaccess-controller run [-config file]
  netaccess-controller admin create [-config file] -org name -email address
  netaccess-controller pin [-config file]
`

const defaultConfig = "/etc/netaccess/controller.json"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runController(os.Args[2:])
	case "admin":
		err = admin(os.Args[2:])
	case "pin":
		err = pin(os.Args[2:])
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func runController(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	fs.Parse(args)

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	tlsConfig, pin, err := serverTLS(cfg)
	if err != nil {
		return err
	}
	if pin != "" {
		log.Printf("tls: own certificate for %s, pin %s", strings.Join(cfg.Hosts, ", "), pin)
	} else {
		log.Printf("tls: Let's Encrypt certificates for %s", strings.Join(cfg.Hosts, ", "))
	}
	h := hub.New(st)
	srv := &http.Server{
		Addr:      cfg.Listen,
		Handler:   api.New(st, h, api.Controller{URL: controllerURL(cfg), Pin: pin}),
		TLSConfig: tlsConfig,
		// The read timeouts bound API requests. The gateways' WebSockets stay
		// open: net/http clears the deadlines of a connection the hub takes
		// over. There is no WriteTimeout, which is meant for whole responses.
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServeTLS("", "") }()
	go deleteOldSessions(ctx, st)
	log.Printf("controller running on %s", cfg.Listen)

	select {
	case <-ctx.Done():
		log.Print("shutting down")
	case err = <-errc:
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutdownCtx)
	h.Shutdown()
	return err
}

// serverTLS returns the TLS config of the server, and the pin gateways check
// when the controller has its own certificate.
func serverTLS(cfg *config.Config) (*tls.Config, string, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return nil, "", err
	}
	if cfg.TLS == "acme" {
		m := &autocert.Manager{
			Prompt:     autocert.AcceptTOS,
			Cache:      autocert.DirCache(filepath.Join(cfg.DataDir, "acme")),
			HostPolicy: autocert.HostWhitelist(cfg.Hosts...),
			Email:      cfg.ACMEEmail,
		}
		// TLSConfig answers the tls-alpn-01 challenge on this port, which
		// Let's Encrypt reaches on 443.
		c := m.TLSConfig()
		c.MinVersion = tls.VersionTLS12
		return c, "", nil
	}
	cert, err := tlsself.Load(cfg.DataDir, cfg.Hosts)
	if err != nil {
		return nil, "", err
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}, protocol.Pin(cert.Leaf), nil
}

// controllerURL is the address gateways adopt the controller at: the first
// host, on the listen port.
func controllerURL(cfg *config.Config) string {
	host := cfg.Hosts[0]
	if _, port, err := net.SplitHostPort(cfg.Listen); err == nil && port != "443" {
		host = net.JoinHostPort(host, port)
	}
	return "https://" + host
}

// deleteOldSessions applies the retention of sessions (decision K9), and
// deletes expired dashboard sessions, at start, then every day, until ctx is
// done.
func deleteOldSessions(ctx context.Context, st *store.Store) {
	for {
		n, err := st.DeleteOldSessions(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("store: retention: %v", err)
		case n > 0:
			log.Printf("store: deleted %d sessions ended more than 90 days ago, of finished tickets", n)
		}
		n, err = st.DeleteExpiredUserSessions(ctx, time.Now())
		switch {
		case err != nil && ctx.Err() == nil:
			log.Printf("store: dashboard sessions: %v", err)
		case n > 0:
			log.Printf("store: deleted %d expired dashboard sessions", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(24 * time.Hour):
		}
	}
}

// openStore connects to the database and brings its schema up to date.
func openStore(ctx context.Context, cfg *config.Config) (*store.Store, error) {
	st, err := store.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	n, err := st.Migrate(ctx)
	if err != nil {
		st.Close()
		return nil, err
	}
	log.Printf("store: %d migrations applied", n)
	return st, nil
}

// admin creates the organization and its first owner. The password is read
// from the terminal, or from the first line of stdin in scripts.
func admin(args []string) error {
	if len(args) == 0 || args[0] != "create" {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("admin create", flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	org := fs.String("org", "", "organization name")
	email := fs.String("email", "", "email of the first owner")
	fs.Parse(args[1:])
	if *org == "" || *email == "" {
		return errors.New("admin create: -org and -email are required")
	}
	password, err := readPassword()
	if err != nil {
		return err
	}
	if len(password) < 8 {
		return errors.New("admin create: the password needs at least 8 characters")
	}

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	ctx := context.Background()
	st, err := openStore(ctx, cfg)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.CreateOrganization(ctx, *org, *email, auth.HashPassword(password)); err != nil {
		return fmt.Errorf("admin create: %w", err)
	}
	fmt.Printf("created organization %q with owner %s\n", *org, *email)
	return nil
}

func readPassword() (string, error) {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		line, err := bufio.NewReader(os.Stdin).ReadString('\n')
		if err != nil && !(errors.Is(err, io.EOF) && line != "") {
			return "", fmt.Errorf("read password from stdin: %w", err)
		}
		return strings.TrimRight(line, "\r\n"), nil
	}
	var typed [2]string
	for i, prompt := range []string{"Password: ", "Password again: "} {
		fmt.Fprint(os.Stderr, prompt)
		b, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", err
		}
		typed[i] = string(b)
	}
	if typed[0] != typed[1] {
		return "", errors.New("the passwords differ")
	}
	return typed[0], nil
}

// pin prints the pin of the controller's certificate, which gateways check
// when they adopt it.
func pin(args []string) error {
	fs := flag.NewFlagSet("pin", flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	fs.Parse(args)

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if cfg.TLS != "self" {
		return errors.New(`pin: only with "tls": "self"; gateways check a Let's Encrypt certificate with the system's authorities`)
	}
	_, pin, err := serverTLS(cfg)
	if err != nil {
		return err
	}
	fmt.Println(pin)
	return nil
}
