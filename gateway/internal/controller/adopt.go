package controller

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"time"

	"netaccess/gateway/internal/store"
	"netaccess/protocol"
)

// ErrCancelled means the admin did not confirm the controller's pin, so the
// adoption code was not sent.
var ErrCancelled = errors.New("adoption cancelled: the adoption code was not sent")

// Machine describes the gateway to the controller.
type Machine struct {
	Version  string
	WANMAC   string
	Hostname string
}

// Adopt sends the adoption code to the controller at baseURL
// (https://host[:port]) and returns the gateway's new identity and the name
// of its site (docs/controller-konsepsyon.md, sections 1.5 and 2.1).
//
// With a pin, the controller's key must have it, or nothing is sent. Without
// one, the controller's certificate must come from an authority the system
// trusts; if it does not, confirm is asked about its pin, and the code is
// sent only if it says yes. That pin is then kept.
func Adopt(ctx context.Context, baseURL, code, pin string, m Machine, confirm func(pin string) bool) (store.Identity, string, error) {
	u, err := url.Parse(baseURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || (u.Path != "" && u.Path != "/") {
		return store.Identity{}, "", fmt.Errorf("controller %q: want https://host or https://host:port", baseURL)
	}
	if pin == "" {
		if pin, err = trustOnFirstUse(ctx, u, confirm); err != nil {
			return store.Identity{}, "", err
		}
	}
	body, _ := json.Marshal(map[string]string{"code": code, "version": m.Version, "wan_mac": m.WANMAC, "hostname": m.Hostname})
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: TLSConfig(pin, time.Now)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+u.Host+"/v1/adopt", bytes.NewReader(body))
	if err != nil {
		return store.Identity{}, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return store.Identity{}, "", err
	}
	defer resp.Body.Close()
	var answer struct {
		Error     string `json:"error"`
		GatewayID string `json:"gateway_id"`
		Token     string `json:"token"`
		SiteName  string `json:"site_name"`
		WSURL     string `json:"ws_url"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		return store.Identity{}, "", fmt.Errorf("controller answered %s: %w", resp.Status, err)
	}
	if resp.StatusCode != http.StatusOK {
		return store.Identity{}, "", fmt.Errorf("the controller refused the adoption (%s): %s", resp.Status, answer.Error)
	}
	if answer.GatewayID == "" || answer.Token == "" || answer.WSURL == "" {
		return store.Identity{}, "", errors.New("the controller's answer lacks gateway_id, token or ws_url")
	}
	id := store.Identity{GatewayID: answer.GatewayID, ControllerURL: answer.WSURL, Token: answer.Token, Pin: pin}
	return id, answer.SiteName, nil
}

// trustOnFirstUse checks the controller's certificate against the system's
// authorities. If they do not vouch for it, it asks confirm about its pin and
// returns the pin, to check from now on.
func trustOnFirstUse(ctx context.Context, u *url.URL, confirm func(pin string) bool) (string, error) {
	addr := u.Host
	if u.Port() == "" {
		addr = net.JoinHostPort(u.Hostname(), "443")
	}
	d := tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: TLSConfig("", time.Now)}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err == nil {
		conn.Close()
		return "", nil
	}
	var verr *tls.CertificateVerificationError
	if !errors.As(err, &verr) {
		return "", err
	}
	pin := protocol.Pin(verr.UnverifiedCertificates[0])
	if !confirm(pin) {
		return "", ErrCancelled
	}
	return pin, nil
}
