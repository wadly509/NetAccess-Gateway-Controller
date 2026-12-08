package controller

import (
	"errors"
	"fmt"
	"slices"

	"netaccess/protocol"
)

// ConfigStore keeps the config the gateway applied. *store.Store implements it.
type ConfigStore interface {
	SaveConfig(protocol.ConfigPush) error
}

// Resolver serves the walled garden to clients not logged in.
// *dnsmasq.Captive implements it.
type Resolver interface {
	SetWalledGarden(domains []string) error
}

// Firewall applies block_tethering and forgets the walled garden's
// addresses, without ending sessions. *netfw.Firewall implements it.
type Firewall interface {
	SetBlockTethering(block bool) error
	FlushWalledGarden() error
}

// Applier applies the config.push of the controller (section 3.3).
type Applier struct {
	store   ConfigStore
	dns     Resolver
	fw      Firewall
	current protocol.ConfigPush
}

// NewApplier returns an applier whose config in effect is current: the last
// one the controller sent, or the walled garden and block_tethering of the
// gateway's config file.
func NewApplier(st ConfigStore, dns Resolver, fw Firewall, current protocol.ConfigPush) *Applier {
	return &Applier{store: st, dns: dns, fw: fw, current: current}
}

// Apply checks c, applies it and keeps it. If a step fails, the previous
// config stays in effect, and the error says why.
func (a *Applier) Apply(c protocol.ConfigPush) error {
	if err := protocol.CheckConfig(c); err != nil {
		return err
	}
	reached, err := a.apply(a.current, c)
	if err == nil {
		if err = a.store.SaveConfig(c); err != nil {
			err = fmt.Errorf("saving the config: %w", err)
		}
	}
	if err != nil {
		if _, rerr := a.apply(reached, a.current); rerr != nil {
			return errors.Join(err, fmt.Errorf("restoring the previous config: %w", rerr))
		}
		return err
	}
	a.current = c
	return nil
}

// apply changes what differs between from and to. It returns the config in
// effect then: to, or, if a step failed, from with the steps done before.
func (a *Applier) apply(from, to protocol.ConfigPush) (protocol.ConfigPush, error) {
	now := from
	if !slices.Equal(from.WalledGarden, to.WalledGarden) {
		if err := a.dns.SetWalledGarden(to.WalledGarden); err != nil {
			return now, fmt.Errorf("walled_garden: %w", err)
		}
		now.WalledGarden = to.WalledGarden
		removed := slices.ContainsFunc(from.WalledGarden, func(d string) bool { return !slices.Contains(to.WalledGarden, d) })
		if removed {
			if err := a.fw.FlushWalledGarden(); err != nil {
				return now, fmt.Errorf("walled_garden: %w", err)
			}
		}
	}
	if from.BlockTethering != to.BlockTethering {
		if err := a.fw.SetBlockTethering(to.BlockTethering); err != nil {
			return now, fmt.Errorf("block_tethering: %w", err)
		}
	}
	return to, nil
}
