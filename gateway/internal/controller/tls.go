// Package controller links the gateway to the controller that adopted it:
// adoption, then a WebSocket that stays open (docs/controller-konsepsyon.md,
// sections 1 to 3).
package controller

import (
	"crypto/tls"
	"errors"
	"fmt"
	"time"

	"netaccess/protocol"
)

// TLSConfig returns the TLS config for the controller. With a pin, the
// controller's certificate is accepted if, and only if, its public key has
// that pin: neither its dates nor its names are checked, since a gateway
// without a real-time clock can be years off, and an IP address has no name.
// Without a pin, the certificate must come from an authority the system
// trusts, and is checked against now.
func TLSConfig(pin string, now func() time.Time) *tls.Config {
	if pin == "" {
		return &tls.Config{MinVersion: tls.VersionTLS12, Time: now}
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		// VerifyConnection replaces the usual checks.
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("the controller sent no certificate")
			}
			if got := protocol.Pin(cs.PeerCertificates[0]); got != pin {
				return &PinError{Got: got, Want: pin}
			}
			return nil
		},
	}
}

// PinError means that the controller's key is not the one the gateway
// adopted, or the one given to adopt.
type PinError struct {
	Got, Want string
}

func (e *PinError) Error() string {
	return fmt.Sprintf("pin mismatch: the controller's key has pin %s, expected %s", e.Got, e.Want)
}
