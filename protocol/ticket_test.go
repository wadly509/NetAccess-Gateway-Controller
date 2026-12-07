package protocol

import (
	"testing"
	"time"
)

func TestRefusal(t *testing.T) {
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
		want   string
	}{
		{"new ticket", continuous, now, ""},
		{"never used, at valid_until", continuous, validUntil, RefusedValidUntil},
		{"no valid_until", with(continuous, func(t *TicketState) { t.ValidUntil = time.Time{} }), now.AddDate(10, 0, 0), ""},
		{"continuous, started before valid_until, used after it", with(continuous, func(t *TicketState) { t.ActivatedAt = validUntil.Add(-time.Minute) }), validUntil.Add(30 * time.Minute), ""},
		{"continuous, time up", with(continuous, func(t *TicketState) { t.ActivatedAt = now }), now.Add(time.Hour), EndExpired},
		{"continuous, one second left", with(continuous, func(t *TicketState) { t.ActivatedAt = now }), now.Add(time.Hour - time.Second), ""},
		{"revoked", with(continuous, func(t *TicketState) { t.Revoked = true }), now, EndRevoked},
		{"revoked and used up", with(continuous, func(t *TicketState) { t.Revoked = true; t.DataMB = 1; t.BytesUsed = 1 << 20 }), now, EndRevoked},
		{"data used up", with(continuous, func(t *TicketState) { t.DataMB = 10; t.BytesUsed = 10 << 20 }), now, EndQuota},
		{"one byte of data left", with(continuous, func(t *TicketState) { t.DataMB = 10; t.BytesUsed = 10<<20 - 1 }), now, ""},
		{"unlimited data", with(continuous, func(t *TicketState) { t.BytesUsed = 1 << 40 }), now, ""},
		{"usage, time left", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 599 }), now, ""},
		{"usage, time up", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 600 }), now, EndExpired},
		{"usage, paused past valid_until", with(usage, func(t *TicketState) { t.ActivatedAt = now; t.SecondsUsed = 60 }), validUntil, RefusedValidUntil},
		{"unknown time mode", with(continuous, func(t *TicketState) { t.TimeMode = "weekly" }), now, RefusedTimeMode},
	} {
		if got := c.ticket.Refusal(c.at); got != c.want {
			t.Errorf("%s: Refusal = %q, want %q", c.name, got, c.want)
		}
		if got := c.ticket.Finished(c.at); got != (c.want != "") {
			t.Errorf("%s: Finished = %v, want %v", c.name, got, c.want != "")
		}
	}
}
