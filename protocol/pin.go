package protocol

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/base32"
	"errors"
	"strings"
)

var pinEncoding = base32.StdEncoding.WithPadding(base32.NoPadding)

// Pin returns the SHA-256 of the certificate's public key (its
// SubjectPublicKeyInfo) in base32, in 13 groups of 4 characters
// (docs/controller-konsepsyon.md, section 1.5). A gateway adopted by a
// controller with its own certificate checks this instead of a certificate
// authority.
func Pin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return formatPin(pinEncoding.EncodeToString(sum[:]))
}

// ParsePin returns pin in the form Pin gives, whatever its case and however
// its groups are separated.
func ParsePin(pin string) (string, error) {
	s := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(pin))
	b, err := pinEncoding.DecodeString(s)
	if err != nil || len(b) != sha256.Size {
		return "", errors.New("a pin is 52 base32 characters (A-Z, 2-7), in 13 groups of 4")
	}
	return formatPin(pinEncoding.EncodeToString(b)), nil
}

func formatPin(s string) string {
	var groups []string
	for i := 0; i < len(s); i += 4 {
		groups = append(groups, s[i:i+4])
	}
	return strings.Join(groups, "-")
}
