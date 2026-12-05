package controller

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"netaccess/protocol"
)

// adoptServer is a controller with its own certificate whose only valid
// adoption code is 7KQM2XPA. It counts the adoption requests it receives.
func adoptServer(t *testing.T) (*httptest.Server, string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	cert := newCert(t, time.Now().Add(-time.Hour), time.Now().AddDate(10, 0, 0))
	srv := serveTLS(t, cert, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		var req map[string]string
		json.NewDecoder(r.Body).Decode(&req)
		if r.URL.Path != "/v1/adopt" || req["code"] != "7KQM2XPA" || req["hostname"] != "gw1" || req["version"] != "0.2.0" {
			w.WriteHeader(http.StatusForbidden)
			json.NewEncoder(w).Encode(map[string]string{"error": "unknown, used or expired adoption code"})
			return
		}
		json.NewEncoder(w).Encode(map[string]string{"gateway_id": "g1", "token": "secret", "site_name": "WiFi Delmas 33",
			"ws_url": "wss://" + r.Host + "/v1/gateway/ws"})
	}))
	return srv, protocol.Pin(cert.Leaf), &requests
}

var machine = Machine{Version: "0.2.0", WANMAC: "52:54:00:12:34:56", Hostname: "gw1"}

func never(string) bool { panic("confirm called although a pin was given") }

func TestAdoptWithPin(t *testing.T) {
	srv, pin, _ := adoptServer(t)
	id, site, err := Adopt(context.Background(), srv.URL, "7KQM2XPA", pin, machine, never)
	if err != nil {
		t.Fatal(err)
	}
	if id.GatewayID != "g1" || id.Token != "secret" || id.Pin != pin || id.ControllerURL != "wss://"+strings.TrimPrefix(srv.URL, "https://")+"/v1/gateway/ws" || site != "WiFi Delmas 33" {
		t.Fatalf("identity %+v, site %q", id, site)
	}

	_, _, err = Adopt(context.Background(), srv.URL, "WRONG234", pin, machine, never)
	if err == nil || !strings.Contains(err.Error(), "unknown, used or expired adoption code") {
		t.Fatalf("wrong code: %v, want the controller's refusal", err)
	}
}

// With a wrong pin the code never leaves the gateway, and stays valid.
func TestAdoptWrongPin(t *testing.T) {
	srv, _, requests := adoptServer(t)
	other := newCert(t, time.Now(), time.Now().Add(time.Hour))
	_, _, err := Adopt(context.Background(), srv.URL, "7KQM2XPA", protocol.Pin(other.Leaf), machine, never)
	var pinErr *PinError
	if !errors.As(err, &pinErr) || requests.Load() != 0 {
		t.Fatalf("wrong pin: %v with %d requests, want a PinError and none", err, requests.Load())
	}
}

func TestAdoptTrustOnFirstUse(t *testing.T) {
	srv, pin, requests := adoptServer(t)
	var shown string
	_, _, err := Adopt(context.Background(), srv.URL, "7KQM2XPA", "", machine, func(p string) bool { shown = p; return false })
	if !errors.Is(err, ErrCancelled) || shown != pin || requests.Load() != 0 {
		t.Fatalf("answer no: %v, pin shown %q (want %q), %d requests", err, shown, pin, requests.Load())
	}
	id, _, err := Adopt(context.Background(), srv.URL, "7KQM2XPA", "", machine, func(string) bool { return true })
	if err != nil || id.Pin != pin || requests.Load() != 1 {
		t.Fatalf("answer yes: %+v, %v, %d requests, want the pin kept", id, err, requests.Load())
	}
}

func TestAdoptBadURL(t *testing.T) {
	for _, u := range []string{"http://192.168.1.10", "192.168.1.10", "https://192.168.1.10/v1/adopt"} {
		if _, _, err := Adopt(context.Background(), u, "7KQM2XPA", "", machine, never); err == nil {
			t.Errorf("Adopt(%q) worked", u)
		}
	}
}
