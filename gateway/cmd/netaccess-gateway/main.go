// Command netaccess-gateway runs the NetAccess WiFi gateway: DHCP and DNS,
// firewall, captive portal and ticket sessions, and the link to a controller.
package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"netaccess/gateway/internal/config"
	"netaccess/gateway/internal/controller"
	"netaccess/gateway/internal/dnsmasq"
	"netaccess/gateway/internal/netfw"
	"netaccess/gateway/internal/portal"
	"netaccess/gateway/internal/session"
	"netaccess/gateway/internal/store"
	"netaccess/protocol"
)

const usage = `usage:
  netaccess-gateway run [-config file]
  netaccess-gateway adopt [-config file] -controller https://host -code code [-pin pin]
  netaccess-gateway tickets create [-config file] [-n count] [-minutes m] [-mb limit] [-down kbps] [-up kbps]
  netaccess-gateway tickets list [-config file]
`

const defaultConfig = "/etc/netaccess/gateway.json"

// version is the gateway software version, sent to the controller.
const version = "0.2.0"

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "run":
		err = runGateway(os.Args[2:])
	case "adopt":
		err = adopt(os.Args[2:])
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

	now, err := clock()
	if err != nil {
		return err
	}
	// The last config of the controller replaces the walled garden and
	// block_tethering of the config file; the gateway keeps it offline.
	current := protocol.ConfigPush{WalledGarden: cfg.WalledGarden, BlockTethering: cfg.BlockTethering}
	switch stored, err := st.Config(); {
	case err == nil:
		current = stored
		cfg.WalledGarden, cfg.BlockTethering = stored.WalledGarden, stored.BlockTethering
		log.Printf("config rev %d of the controller: walled garden %v, block_tethering %v", stored.Rev, stored.WalledGarden, stored.BlockTethering)
	case !errors.Is(err, store.ErrNotFound):
		return err
	}
	fw := netfw.New(cfg)
	if err := fw.Setup(); err != nil {
		return err
	}
	sessions := session.New(st, fw, now)
	if err := sessions.Restore(); err != nil {
		return err
	}
	if err := sessions.Clean(); err != nil {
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
	captive := dnsmasq.NewCaptive(cfg, captiveConf)
	errc := make(chan error, 3)
	go func() { errc <- dnsmasq.Run(ctx, dnsmasqConf) }()
	go func() { errc <- captive.Run(ctx) }()
	go func() { errc <- srv.ListenAndServe() }()
	// Its last Tick saves the time counted, before the database closes.
	ticked := make(chan struct{})
	go func() { sessions.Run(ctx, 10*time.Second); close(ticked) }()
	log.Printf("gateway running: LAN %s on %s, WAN on %s", cfg.LANAddress, cfg.LANInterface, cfg.WANInterface)
	applier := controller.NewApplier(st, captive, fw, current)
	if err := connectController(ctx, cfg, st, sessions, now, applier.Apply); err != nil {
		return err
	}

	select {
	case <-ctx.Done():
		log.Print("shutting down")
	case err = <-errc:
	}
	stop()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	srv.Shutdown(shutdownCtx)
	<-ticked
	return err
}

// connectController starts the link to the controller the gateway adopted,
// if any.
func connectController(ctx context.Context, cfg *config.Config, st *store.Store, sessions *session.Manager, now func() time.Time,
	applyConfig func(protocol.ConfigPush) error) error {
	id, err := st.Identity()
	switch {
	case errors.Is(err, store.ErrNotFound):
		log.Print("controller: none adopted; the gateway works on its own")
		return nil
	case err != nil:
		return err
	case !id.RevokedAt.IsZero():
		log.Print("controller: this gateway was revoked; new logins are refused until it adopts a controller again")
		return nil
	}
	state := func() protocol.Heartbeat {
		active, _ := st.ActiveSessions()
		return controller.State(cfg.DataDir, cfg.WANInterface, len(active))
	}
	revoked := func() error { return st.Revoke(time.Now()) }
	tickets := func(sync protocol.TicketsSync) error {
		if err := st.SaveTickets(sync.Tickets, sync.ToRev); err != nil {
			return err
		}
		// End at once the sessions of tickets the controller revoked.
		if err := sessions.Tick(); err != nil {
			log.Printf("session: %v", err)
		}
		return nil
	}
	usage := func() ([]protocol.SessionUsage, error) {
		active, err := st.ActiveSessions()
		var totals []protocol.SessionUsage
		for _, s := range active {
			totals = append(totals, protocol.SessionUsage{ID: s.UID, Seconds: s.Seconds, BytesUp: s.BytesUp, BytesDown: s.BytesDown})
		}
		return totals, err
	}
	go controller.NewClient(id, version, now, state, revoked, tickets, applyConfig, st, usage).Run(ctx)
	return nil
}

// clock returns the clock of the gateway's sessions, which it reports to its
// controller. NETACCESS_CLOCK_OFFSET (a Go duration, e.g. -8760h) shifts it,
// for tests of a gateway whose clock is wrong: libfaketime cannot change the
// clock of a static Go program, and changing the system clock would change it
// for the whole machine.
func clock() (func() time.Time, error) {
	v := os.Getenv("NETACCESS_CLOCK_OFFSET")
	if v == "" {
		return time.Now, nil
	}
	offset, err := time.ParseDuration(v)
	if err != nil {
		return nil, fmt.Errorf("NETACCESS_CLOCK_OFFSET: %w", err)
	}
	log.Printf("clock shifted by %v (NETACCESS_CLOCK_OFFSET)", offset)
	return func() time.Time { return time.Now().Add(offset) }, nil
}

// adopt makes the gateway adopt a controller with the code from the
// controller's dashboard, and keeps the identity it gets.
func adopt(args []string) error {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	path := fs.String("config", defaultConfig, "config file")
	url := fs.String("controller", "", "controller address, e.g. https://192.168.1.10")
	code := fs.String("code", "", "adoption code from the controller's dashboard")
	pinFlag := fs.String("pin", "", "pin of the controller's own certificate, from its dashboard")
	fs.Parse(args)
	if *url == "" || *code == "" {
		return errors.New("adopt: -controller and -code are required")
	}
	var pin string
	if *pinFlag != "" {
		var err error
		if pin, err = protocol.ParsePin(*pinFlag); err != nil {
			return fmt.Errorf("adopt: -pin: %w", err)
		}
	}

	cfg, err := config.Load(*path)
	if err != nil {
		return err
	}
	st, err := store.Open(filepath.Join(cfg.DataDir, "gateway.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	m := controller.Machine{Version: version}
	m.Hostname, _ = os.Hostname()
	if wan, err := net.InterfaceByName(cfg.WANInterface); err == nil {
		m.WANMAC = wan.HardwareAddr.String()
	}
	id, site, err := controller.Adopt(context.Background(), *url, *code, pin, m, confirmPin)
	if err != nil {
		return fmt.Errorf("adopt: %w", err)
	}
	deleted, err := st.Adopt(id)
	if err != nil {
		return err
	}
	fmt.Printf("Adopted: this is gateway %s of site %q.\n", id.GatewayID, site)
	fmt.Printf("Deleted the %d tickets the gateway had, and their sessions: the controller sends the tickets of its site.\n", deleted)
	fmt.Println("Restart the gateway to connect: systemctl restart netaccess-gateway")
	return nil
}

// confirmPin shows the pin of a controller the system's authorities do not
// vouch for, and asks the admin whether the dashboard shows the same.
func confirmPin(pin string) bool {
	fmt.Printf("The controller's certificate is not from a public authority. Its pin is:\n  %s\n", pin)
	fmt.Print("Is it the pin shown on the controller's dashboard? [yes/no] ")
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "yes", "y", "wi", "w":
		return true
	}
	return false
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
			return fmt.Errorf("tickets create: %w", err)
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
		switch t.State().Refusal(now) {
		case protocol.EndExpired:
			status = "expired"
		case protocol.EndQuota:
			status = "used up"
		case protocol.EndRevoked:
			status = "revoked"
		case protocol.RefusedValidUntil:
			status = "past valid_until"
		case protocol.RefusedTimeMode:
			status = "unknown time mode"
		case "":
			if t.ActivatedAt.IsZero() {
				status = "new"
			}
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%.1f\t%s\n",
			t.Code, t.Minutes, t.DataMB, t.DownKbps, t.UpKbps, float64(t.BytesUsed)/(1<<20), status)
	}
	return w.Flush()
}
