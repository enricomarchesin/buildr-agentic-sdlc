package control

import (
	"time"

	"heatctl/internal/config"
)

// targetAt returns the target in force at now (B3): the entry that most
// recently started, i.e. the latest occurrence, on a day it applies to, at
// or before the current local time. The search goes back across days and,
// if needed, across the whole week, until it finds one. now supplies only
// its local wall time; a schedule boundary changes the target at the next
// Evaluate/View, without inventing a control cycle of its own.
func targetAt(s config.Schedule, now time.Time) (float64, bool) {
	// time.Weekday runs Sunday = 0 … Saturday = 6; config.Day runs
	// Monday = 0 … Sunday = 6.
	today := (int(now.Weekday()) + 6) % 7
	minutes := now.Hour()*60 + now.Minute()
	// Eight days cover today, the previous six days and today one week
	// back: enough for any non-empty weekly schedule to have an occurrence
	// at or before now (for example, a Monday-only entry queried at 01:00
	// on Monday is still in force from last Monday).
	for back := 0; back <= 7; back++ {
		day := (today - back + 7) % 7
		best, bestMin, found := -1, 0, false
		for i, entry := range s {
			if !appliesOn(entry, day) {
				continue
			}
			m := entry.From.Hour*60 + entry.From.Minute
			if back == 0 && m > minutes {
				continue // today: only entries at or before now
			}
			if !found || m > bestMin {
				best, bestMin, found = i, m, true
			}
		}
		if found {
			return s[best].Target, true
		}
	}
	// Unreachable for a validated configuration, which guarantees a
	// non-empty schedule; report "no target" rather than panic.
	return 0, false
}

// appliesOn reports whether a schedule entry applies on the given
// config.Day. A nil Days list applies every day.
func appliesOn(entry config.ScheduleEntry, day int) bool {
	if entry.Days == nil {
		return true
	}
	for _, d := range entry.Days {
		if int(d) == day {
			return true
		}
	}
	return false
}
