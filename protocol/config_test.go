package protocol

import "testing"

func TestCheckDomain(t *testing.T) {
	for _, d := range []string{"wikipedia.org", "pay.example.com", "a-b.c0.ht", "xn--kryl-6qa.ht"} {
		if err := CheckDomain(d); err != nil {
			t.Errorf("CheckDomain(%q) = %v, want nil", d, err)
		}
	}
	for _, d := range []string{
		"", "com", "exa mple.org", "Example.com", "example.com.", ".example.com", "a..b",
		"-a.com", "a-.com", "1.2.3.4", "example.123", "x/1.2.3.4", "a.com\nserver=/#/1.1.1.1", "*.example.com",
		string(make([]byte, 64)) + ".com",
	} {
		if err := CheckDomain(d); err == nil {
			t.Errorf("CheckDomain(%q) = nil, want an error", d)
		}
	}
}

func TestCheckConfig(t *testing.T) {
	if err := CheckConfig(ConfigPush{WalledGarden: []string{"pay.example.com", "wikipedia.org"}}); err != nil {
		t.Fatal(err)
	}
	err := CheckConfig(ConfigPush{WalledGarden: []string{"wikipedia.org", "exa mple.org"}})
	if err == nil || err.Error() != `walled_garden: invalid domain "exa mple.org"` {
		t.Fatalf("CheckConfig = %v, want the error of section 3.3", err)
	}
}
