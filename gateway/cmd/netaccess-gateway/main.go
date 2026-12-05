// Command netaccess-gateway runs the NetAccess WiFi gateway: DHCP and DNS,
// firewall, captive portal and ticket sessions.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"text/tabwriter"
	"time"

	"netaccess/gateway/internal/config"
	"netaccess/gateway/internal/dnsmasq"
	"netaccess/gateway/internal/netfw"
	"netaccess/gateway/internal/portal"
	"netaccess/gateway/internal/session"
	"netaccess/gateway/internal/store"
)

const usage = `usage:
  netaccess-gateway run [-config file]
  netaccess-gateway tickets create [-config file] [-n count] [-minutes m] [-mb limit] [-down kbps] [-up kbps]
  netaccess-gateway tickets list [-config file]
`

const defaultConfig = "/etc/netaccess/gateway.json"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runGateway(os.Args[2:])
	case "tickets":
		err = tickets(os.Args[2:])
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func runGateway(args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	fs.Parse(args)

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "gateway.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	fw := netfw.New(cfg)
	if err := fw.Setup(); err != nil {
		return err
	}
	sessions := session.New(st, fw)
	if err := sessions.Restore(); err != nil {
		return err
	}
	dnsmasqConf := filepath.Join(cfg.DataDir, "dnsmasq.conf")
	if err := os.WriteFile(dnsmasqConf, []byte(dnsmasq.Config(cfg)), 0o644); err != nil {
		return err
	}
	captiveConf := filepath.Join(cfg.DataDir, "dnsmasq-captive.conf")
	if err := os.WriteFile(captiveConf, []byte(dnsmasq.CaptiveConfig(cfg)), 0o644); err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv := &http.Server{
		Addr:              netip.AddrPortFrom(cfg.LANIP(), 80).String(),
		Handler:           portal.New(cfg.LANIP(), sessions, netfw.LookupMAC),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 3)
	go func() { errc <- dnsmasq.Run(ctx, dnsmasqConf) }()
	go func() { errc <- dnsmasq.Run(ctx, captiveConf) }()
	go func() { errc <- srv.ListenAndServe() }()
	go sessions.Run(ctx, 10*time.Second)
	log.Printf("gateway running: LAN %s on %s, WAN on %s", cfg.LANAddress, cfg.LANInterface, cfg.WANInterface)

	select {
	case <-ctx.Done():
		log.Print("shutting down")
	case err = <-errc:
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutdownCtx)
	return err
}

func tickets(args []string) error {
	if len(args) == 0 || (args[0] != "create" && args[0] != "list") {
		return errors.New(usage)
	}
	fs := flag.NewFlagSet("tickets "+args[0], flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	var n, minutes, mb, down, up *int
	if args[0] == "create" {
		n = fs.Int("n", 1, "number of tickets")
		minutes = fs.Int("minutes", 60, "time per ticket, counted from the first login")
		mb = fs.Int("mb", 0, "data limit in MB (0 = unlimited)")
		down = fs.Int("down", 0, "download limit in kbit/s (0 = unlimited)")
		up = fs.Int("up", 0, "upload limit in kbit/s (0 = unlimited)")
	}
	fs.Parse(args[1:])

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "gateway.db"))
	if err != nil {
		return err
	}
	defer st.Close()

	if args[0] == "create" {
		created, err := st.CreateTickets(*n, *minutes, *mb, *down, *up)
		if err != nil {
			return err
		}
		for _, t := range created {
			fmt.Println(t.Code)
		}
		return nil
	}

	all, err := st.Tickets()
	if err != nil {
		return err
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "CODE\tMINUTES\tDATA_MB\tDOWN_KBPS\tUP_KBPS\tUSED_MB\tSTATUS")
	now := time.Now()
	for _, t := range all {
		status := "in use"
		switch {
		case t.ActivatedAt.IsZero():
			status = "new"
		case t.Expired(now):
			status = "expired"
		case t.QuotaExceeded():
			status = "used up"
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%.1f\t%s\n",
			t.Code, t.Minutes, t.DataMB, t.DownKbps, t.UpKbps, float64(t.BytesUsed)/(1<<20), status)
	}
	return w.Flush()
}
