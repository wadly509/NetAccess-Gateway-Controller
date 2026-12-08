package controller

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"netaccess/protocol"
)

// fakeNetwork records what the applier changed, and fails on demand.
type fakeNetwork struct {
	walledGarden   []string
	blockTethering bool
	flushes        int
	saved          []int64

	refuse                 string // SetWalledGarden fails with this domain
	failFirewall, failSave bool
}

func (f *fakeNetwork) SetWalledGarden(domains []string) error {
	if slices.Contains(domains, f.refuse) {
		return errors.New("dnsmasq --test failed")
	}
	f.walledGarden = domains
	return nil
}

func (f *fakeNetwork) SetBlockTethering(block bool) error {
	if f.failFirewall && block != f.blockTethering {
		return errors.New("nft failed")
	}
	f.blockTethering = block
	return nil
}

func (f *fakeNetwork) FlushWalledGarden() error { f.flushes++; return nil }

func (f *fakeNetwork) SaveConfig(c protocol.ConfigPush) error {
	if f.failSave {
		return errors.New("disk full")
	}
	f.saved = append(f.saved, c.Rev)
	return nil
}

func newApplier() (*Applier, *fakeNetwork) {
	f := &fakeNetwork{walledGarden: []string{"wikipedia.org"}, blockTethering: true}
	return NewApplier(f, f, f, protocol.ConfigPush{WalledGarden: []string{"wikipedia.org"}, BlockTethering: true}), f
}

func TestApplyConfig(t *testing.T) {
	a, f := newApplier()
	// Adding a domain restarts the resolver, but forgets no address.
	c := protocol.ConfigPush{Rev: 2, WalledGarden: []string{"wikipedia.org", "pay.example.com"}, BlockTethering: true}
	if err := a.Apply(c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.walledGarden, c.WalledGarden) || f.flushes != 0 || !f.blockTethering || !slices.Equal(f.saved, []int64{2}) {
		t.Fatalf("after adding a domain: %+v", f)
	}
	// Taking one out forgets the addresses; block_tethering changes.
	c = protocol.ConfigPush{Rev: 3, WalledGarden: []string{"pay.example.com"}}
	if err := a.Apply(c); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(f.walledGarden, c.WalledGarden) || f.flushes != 1 || f.blockTethering || !slices.Equal(f.saved, []int64{2, 3}) {
		t.Fatalf("after taking a domain out: %+v", f)
	}
	// A change of plans only is saved, without touching the network.
	f.refuse, f.failFirewall = "pay.example.com", true
	c.Rev, c.Plans = 4, []protocol.Plan{{ID: "p1", TimeMode: protocol.TimeModeUsage, IdlePauseMinutes: 5}}
	if err := a.Apply(c); err != nil || !slices.Equal(f.saved, []int64{2, 3, 4}) {
		t.Fatalf("plans only: %v, saved %v", err, f.saved)
	}
}

// If a step fails, the previous config stays in effect and is not replaced
// in the database.
func TestApplyConfigFails(t *testing.T) {
	bad := protocol.ConfigPush{Rev: 2, WalledGarden: []string{"wikipedia.org", "exa mple.org"}}
	next := protocol.ConfigPush{Rev: 2, WalledGarden: []string{"pay.example.com"}}
	for _, c := range []struct {
		name string
		fail func(*fakeNetwork)
		push protocol.ConfigPush
		want string
	}{
		{"invalid domain", func(*fakeNetwork) {}, bad, `walled_garden: invalid domain "exa mple.org"`},
		{"dnsmasq refuses", func(f *fakeNetwork) { f.refuse = "pay.example.com" }, next, "walled_garden: dnsmasq --test failed"},
		{"nft fails", func(f *fakeNetwork) { f.failFirewall = true }, next, "block_tethering: nft failed"},
		{"save fails", func(f *fakeNetwork) { f.failSave = true }, next, "saving the config: disk full"},
	} {
		a, f := newApplier()
		c.fail(f)
		err := a.Apply(c.push)
		if err == nil || err.Error() != c.want {
			t.Errorf("%s: Apply = %v, want %q", c.name, err, c.want)
		}
		if !slices.Equal(f.walledGarden, []string{"wikipedia.org"}) || !f.blockTethering || len(f.saved) != 0 {
			t.Errorf("%s: the previous config is not in effect: %+v", c.name, f)
		}
		// The next config still compares with the one in effect.
		*f = fakeNetwork{walledGarden: f.walledGarden, blockTethering: f.blockTethering}
		if err := a.Apply(protocol.ConfigPush{Rev: 3, WalledGarden: []string{"wikipedia.org"}, BlockTethering: true}); err != nil ||
			f.flushes != 0 || !slices.Equal(f.saved, []int64{3}) {
			t.Errorf("%s: a config equal to the one in effect: %v, %+v", c.name, err, f)
		}
	}
	// The error names what failed when even restoring fails.
	a, f := newApplier()
	f.failSave, f.refuse = true, "wikipedia.org"
	if err := a.Apply(next); err == nil || !strings.Contains(err.Error(), "restoring the previous config") {
		t.Fatalf("Apply = %v", err)
	}
}
