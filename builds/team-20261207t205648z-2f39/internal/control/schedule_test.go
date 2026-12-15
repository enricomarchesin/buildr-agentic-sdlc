package control

import (
	"testing"
	"time"

	"heatctl/internal/config"
)

// at builds a time for the schedule tests on the week of November 2026
// (Sunday the 1st to Sunday the 8th): day names the weekday.
func at(day time.Weekday, hour, minute int) time.Time {
	return time.Date(2026, 11, 1+int(day), hour, minute, 0, 0, time.UTC)
}

const (
	mon = time.Monday
	tue = time.Tuesday
	wed = time.Wednesday
	sat = time.Saturday
	sun = time.Sunday
)

// the schedule of the SPEC section 4 example: 06:30 → 21.0 on weekdays,
// 08:00 → 21.0 on Saturday and Sunday, 22:30 → 18.0 every day.
var exampleSchedule = []config.Entry{
	{From: 6*60 + 30, Target: 21.0, Days: []time.Weekday{mon, tue, wed, time.Thursday, time.Friday}},
	{From: 8 * 60, Target: 21.0, Days: []time.Weekday{sat, sun}},
	{From: 22*60 + 30, Target: 18.0},
}

func target(t *testing.T, entries []config.Entry, now time.Time) float64 {
	t.Helper()
	v, ok := scheduleTarget(entries, now)
	if !ok {
		t.Fatalf("scheduleTarget found no entry at %v", now)
	}
	return v
}

// F3.AC1: the entry that most recently started is in force, across midnight.
func TestScheduleAcrossMidnight(t *testing.T) {
	entries := []config.Entry{
		{From: 6*60 + 30, Target: 21.0},
		{From: 22*60 + 30, Target: 18.0},
	}
	if got := target(t, entries, at(mon, 12, 0)); got != 21.0 {
		t.Errorf("target at 12:00 = %v, want 21.0", got)
	}
	if got := target(t, entries, at(mon, 23, 0)); got != 18.0 {
		t.Errorf("target at 23:00 = %v, want 18.0", got)
	}
	if got := target(t, entries, at(tue, 3, 0)); got != 18.0 {
		t.Errorf("target at 03:00 = %v, want 18.0 from yesterday 22:30", got)
	}
	// The exact minute of an entry is already in force.
	if got := target(t, entries, at(tue, 6, 30)); got != 21.0 {
		t.Errorf("target at 06:30 = %v, want 21.0", got)
	}
	if got := target(t, entries, at(tue, 6, 29)); got != 18.0 {
		t.Errorf("target at 06:29 = %v, want 18.0", got)
	}
}

// F3.AC3 and F3.AC4: the search goes back across days, and across the week.
func TestScheduleExample(t *testing.T) {
	cases := []struct {
		when time.Time
		want float64
		why  string
	}{
		{at(wed, 7, 0), 21.0, "Wednesday 07:00 is after the 06:30 weekday entry"},
		{at(sat, 7, 0), 18.0, "Saturday 07:00 is still the Friday 22:30 entry"},
		{at(sat, 9, 0), 21.0, "Saturday 09:00 is after the 08:00 weekend entry"},
		{at(mon, 5, 0), 18.0, "Monday 05:00 is the Sunday 22:30 entry"},
	}
	for _, tc := range cases {
		if got := target(t, exampleSchedule, tc.when); got != tc.want {
			t.Errorf("%s: target = %v, want %v", tc.why, got, tc.want)
		}
	}
}

// F3.AC5: a schedule whose only entry is sun 10:00 → 20.0 has target 20.0 at
// every time of the week, including before the entry on Sunday itself.
func TestScheduleOnceAWeek(t *testing.T) {
	entries := []config.Entry{{From: 10 * 60, Target: 20.0, Days: []time.Weekday{sun}}}
	for _, day := range []time.Weekday{mon, tue, wed, sat, sun} {
		for _, hour := range []int{0, 9, 10, 23} {
			got := target(t, entries, at(day, hour, 30))
			if got != 20.0 {
				t.Errorf("target on %v at %02d:30 = %v, want 20.0", day, hour, got)
			}
		}
	}
}

// F3.AC2: a room with a fixed target keeps it at every time of day (B3).
func TestFixedTarget(t *testing.T) {
	room := config.Room{ID: "bedroom", Target: ptr(19.0)}
	for _, now := range []time.Time{at(mon, 0, 0), at(wed, 12, 0), at(sun, 23, 59)} {
		target := roomTarget(room, now)
		if target == nil || *target != 19.0 {
			t.Errorf("target at %v = %v, want 19.0", now, target)
		}
	}
}

// A room with neither target nor schedule has no target (B3).
func TestNoTarget(t *testing.T) {
	if roomTarget(config.Room{ID: "hallway"}, at(mon, 12, 0)) != nil {
		t.Error("a room with neither target nor schedule has a target")
	}
}

// The target follows the schedule inside a control cycle.
func TestCycleUsesSchedule(t *testing.T) {
	cfg := newTestConfig()
	cfg.Zones[0].Rooms[0].Target = nil
	cfg.Zones[0].Rooms[0].Schedule = exampleSchedule
	c, _, _ := newController(cfg)
	c.Reading("shelly:shellyht:0", 17.0, t0) // Monday 10:00, target 21.0: cold

	snap, cmds := c.Cycle(t0)
	rs := roomIn(t, snap, "living")
	if rs.Target == nil || *rs.Target != 21.0 {
		t.Fatalf("target = %v, want 21.0", rs.Target)
	}
	if !rs.Demand {
		t.Error("demand = false at 17.0 against 21.0")
	}
	wantCommands(t, cmds, Command{Zone: "ground", On: true})
}
