package protocol

import (
	"testing"
	"time"
)

func TestFinished(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	validUntil := now.Add(time.Hour)
	continuous := TicketState{TimeMode: TimeModeContinuous, Minutes: 60, ValidUntil: validUntil}
	usage := TicketState{TimeMode: TimeModeUsage, Minutes: 10, ValidUntil: validUntil}
	with := func(t TicketState, change func(*TicketState)) TicketState {
		change(&t)
		return t
	}
	for _, c := range []struct {
		name   string
		ticket TicketState
		at     time.Time
		want   bool
	}{
		{"new ticket", continuous, now, false},
		{"never used, at valid_until", continuous, validUntil, true},
		{"continuous, started before valid_until, used after it", with(continuous, func(t *TicketState) { t.ActivatedAt = validUntil.Add(-time.Minute) }), validUntil.Add(30 * time.Minute), false},
		{"continuous, time up", with(continuous, func(t *TicketState) { t.ActivatedAt = now }), now.Add(time.Hour), true},
		{"continuous, one second left", with(continuous, func(t *TicketState) { t.ActivatedAt = now }), now.Add(time.Hour - time.Second), false},
		{"revoked", with(continuous, func(t *TicketState) { t.Revoked = true }), now, true},
		{"data used up", with(continuous, func(t *TicketState) { t.DataMB = 10; t.BytesUsed = 10 << 20 }), now, true},
		{"one byte of data left", with(continuous, func(t *TicketState) { t.DataMB = 10; t.BytesUsed = 10<<20 - 1 }), now, false},
		{"unlimited data", with(continuous, func(t *TicketState) { t.BytesUsed = 1 << 40 }), now, false},
		{"usage, time left", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 599 }), now, false},
		{"usage, time up", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 600 }), now, true},
		{"usage, paused past valid_until", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 60 }), validUntil, true},
		{"unknown time mode", with(continuous, func(t *TicketState) { t.TimeMode = "weekly" }), now, true},
	} {
		if got := c.ticket.Finished(c.at); got != c.want {
			t.Errorf("%s: Finished = %v, want %v", c.name, got, c.want)
		}
	}
}
