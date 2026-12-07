package store

import (
	"testing"
	"time"
)

func TestActivation(t *testing.T) {
	created := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	received := time.Date(2026, 12, 5, 14, 3, 0, 0, time.UTC)
	year := received.Sub(received.AddDate(-1, 0, 0)).Milliseconds()
	for _, c := range []struct {
		name    string
		started time.Time
		skewMS  int64
		want    time.Time
	}{
		{"right clock", received.Add(-time.Minute), 0, received.Add(-time.Minute)},
		// A Pi without RTC, a year behind: its skew gives the real time.
		{"a year behind", received.AddDate(-1, 0, 0).Add(-time.Minute), -year, received.Add(-time.Minute)},
		// Its skew changed since the session started (NTP came back):
		// never before the ticket existed...
		{"before created_at", received.AddDate(-1, 0, 0), 0, created},
		// ...nor after the report arrived.
		{"after received_at", received.Add(time.Hour), 0, received},
		{"ahead", received.Add(time.Hour - time.Minute), time.Hour.Milliseconds(), received.Add(-time.Minute)},
	} {
		if got := activation(c.started, c.skewMS, created, received); !got.Equal(c.want) {
			t.Errorf("%s: activation %v, want %v", c.name, got, c.want)
		}
	}
}
