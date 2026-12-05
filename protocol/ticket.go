package protocol

import "time"

// TicketState is what decides whether a ticket can still be used. BytesUsed
// and SecondsUsed are totals over every gateway of the site.
type TicketState struct {
	TimeMode    string
	Minutes     int
	DataMB      int // 0 means unlimited
	ValidUntil  time.Time
	Revoked     bool
	ActivatedAt time.Time // zero until the first login
	BytesUsed   int64
	SecondsUsed int64
}

// Finished reports whether the ticket can no longer open any session
// (section 4.8). A finished ticket never becomes usable again, which lets the
// controller leave it out of a new gateway's first sync. A session already
// open may still run until its own limits.
func (t TicketState) Finished(now time.Time) bool {
	if t.Revoked {
		return true
	}
	if t.DataMB > 0 && t.BytesUsed >= int64(t.DataMB)<<20 {
		return true
	}
	pastValidUntil := !now.Before(t.ValidUntil)
	switch t.TimeMode {
	case TimeModeContinuous:
		if t.ActivatedAt.IsZero() {
			return pastValidUntil
		}
		// Started before valid_until, the ticket runs its full time.
		return !now.Before(t.ActivatedAt.Add(time.Duration(t.Minutes) * time.Minute))
	case TimeModeUsage:
		// Past valid_until no session may start, even with time left;
		// otherwise a paused ticket would stay valid forever.
		return pastValidUntil || t.SecondsUsed >= int64(t.Minutes)*60
	default:
		// A mode this version does not know: refuse rather than guess.
		return true
	}
}
