package protocol

import "time"

// Why a ticket refuses new sessions, besides EndRevoked, EndQuota and
// EndExpired (TicketState.Refusal).
const (
	RefusedValidUntil = "valid_until" // past its valid_until, before it ran out
	RefusedTimeMode   = "time_mode"   // a time mode this version does not know
)

// TicketState is what decides whether a ticket can still be used. BytesUsed
// and SecondsUsed are totals over every gateway of the site.
type TicketState struct {
	TimeMode    string
	Minutes     int
	DataMB      int       // 0 means unlimited
	ValidUntil  time.Time // zero means no limit: a standalone gateway's own tickets
	Revoked     bool
	ActivatedAt time.Time // zero until the first login
	BytesUsed   int64
	SecondsUsed int64
}

// Refusal returns why the ticket can no longer open a session, or "" if it
// can (sections 4.6 and 4.7). EndRevoked, EndQuota and EndExpired also end a
// session in progress. RefusedValidUntil and RefusedTimeMode do not: a session
// already open runs until its own limits.
func (t TicketState) Refusal(now time.Time) string {
	if t.Revoked {
		return EndRevoked
	}
	if t.DataMB > 0 && t.BytesUsed >= int64(t.DataMB)<<20 {
		return EndQuota
	}
	pastValidUntil := !t.ValidUntil.IsZero() && !now.Before(t.ValidUntil)
	switch t.TimeMode {
	case TimeModeContinuous:
		if t.ActivatedAt.IsZero() {
			if pastValidUntil {
				return RefusedValidUntil
			}
			return ""
		}
		// Started before valid_until, the ticket runs its full time.
		if !now.Before(t.ActivatedAt.Add(time.Duration(t.Minutes) * time.Minute)) {
			return EndExpired
		}
		return ""
	case TimeModeUsage:
		if t.SecondsUsed >= int64(t.Minutes)*60 {
			return EndExpired
		}
		// Past valid_until no session may start, even with time left;
		// otherwise a paused ticket would stay valid forever.
		if pastValidUntil {
			return RefusedValidUntil
		}
		return ""
	default:
		// A mode this version does not know: refuse rather than guess.
		return RefusedTimeMode
	}
}

// Finished reports whether the ticket can no longer open any session
// (section 4.8). A finished ticket never becomes usable again, which lets the
// controller leave it out of a new gateway's first sync.
func (t TicketState) Finished(now time.Time) bool {
	return t.Refusal(now) != ""
}
