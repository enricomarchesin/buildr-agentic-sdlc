package control

import (
	"time"

	"heatctl/internal/config"
)

// scheduleTarget returns the target of the entry that most recently started
// at or before now (B3): the latest occurrence, on a day the entry applies
// to, at or before the current local time. The search goes back across days,
// and across the week, until it finds one, so early on Monday the last entry
// that applied on Sunday is still in force. It reports false only when no
// entry can ever apply, which the configuration rules rule out.
func scheduleTarget(entries []config.Entry, now time.Time) (float64, bool) {
	minutes := now.Hour()*60 + now.Minute()
	weekday := now.Weekday()
	for back := range 8 {
		// Today: only entries whose time has come. A day before today: every
		// entry of that day started already. Eight days cover the whole
		// week and the same day last week, so an entry once a week is found
		// at every time (F3.AC5).
		cutoff := 24 * 60
		if back == 0 {
			cutoff = minutes
		}
		if _, target, ok := latestOn(entries, weekday, cutoff); ok {
			return target, true
		}
		weekday = (weekday + 6) % 7 // the day before, Sunday after Saturday
	}
	return 0, false
}

// latestOn returns the target of the entry that applies on weekday and starts
// at or before minutes, the one with the latest start. Entries that start at
// the same time on the same day cannot both apply, so the latest is unique.
func latestOn(entries []config.Entry, weekday time.Weekday, minutes int) (int, float64, bool) {
	best, target, found := -1, 0.0, false
	for _, e := range entries {
		if !appliesOnDay(e, weekday) || e.From > minutes {
			continue
		}
		if e.From > best {
			best, target, found = e.From, e.Target, true
		}
	}
	return best, target, found
}

// appliesOnDay reports whether the entry applies on the weekday: an entry
// with no days applies every day.
func appliesOnDay(e config.Entry, weekday time.Weekday) bool {
	if len(e.Days) == 0 {
		return true
	}
	for _, d := range e.Days {
		if d == weekday {
			return true
		}
	}
	return false
}
