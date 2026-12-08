package protocol

import (
	"fmt"
	"strings"
)

// CheckDomain reports whether name can be in a walled garden: a lower-case
// domain of at least two labels, of letters, digits and hyphens, whose last
// label is not a number. A single label, such as "com", would open a whole
// top-level domain.
func CheckDomain(name string) error {
	labels := strings.Split(name, ".")
	if len(name) > 253 || len(labels) < 2 {
		return fmt.Errorf("invalid domain %q", name)
	}
	for _, l := range labels {
		if len(l) == 0 || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("invalid domain %q", name)
		}
		for _, c := range l {
			if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' {
				return fmt.Errorf("invalid domain %q", name)
			}
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return fmt.Errorf("invalid domain %q", name)
	}
	return nil
}

// CheckConfig reports whether a gateway can apply c (section 3.3).
func CheckConfig(c ConfigPush) error {
	for _, d := range c.WalledGarden {
		if err := CheckDomain(d); err != nil {
			return fmt.Errorf("walled_garden: %w", err)
		}
	}
	return nil
}
