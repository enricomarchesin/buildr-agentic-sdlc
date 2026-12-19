package control

import (
	"testing"
	"time"

	"heatctl/internal/config"
)

// wall returns a wall-clock time on 2026-11-04 (a Wednesday) in UTC at the
// given time of day, with no monotonic reading, like an explicit test
// timestamp. dayOffset shifts to another weekday: −2 is Monday
// 2026-11-02, +3 is Saturday 2026-11-07.
func wall(dayOffset, hour, minute int) time.Time {
	return time.Date(2026, 11, 4, hour, minute, 0, 0, time.UTC).AddDate(0, 0, dayOffset)
}

// specSchedule is the section-4 example: 06:30 → 21.0 on weekdays,
// 08:00 → 21.0 on weekends, 22:30 → 18.0 every day.
func specSchedule() config.Schedule {
	return config.Schedule{
		{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0,
			Days: []config.Day{config.Monday, config.Tuesday, config.Wednesday, config.Thursday, config.Friday}},
		{From: config.Clock{Hour: 8, Minute: 0}, Target: 21.0,
			Days: []config.Day{config.Saturday, config.Sunday}},
		{From: config.Clock{Hour: 22, Minute: 30}, Target: 18.0}, // no days: every day
	}
}

// TestTargetAtSchedule checks the B3 lookup against SPEC F3's acceptance
// criteria: the entry that most recently started, going back across days
// and across the week.
func TestTargetAtSchedule(t *testing.T) {
	monToFri := []config.Day{config.Monday, config.Tuesday, config.Wednesday,
		config.Thursday, config.Friday}

	cases := []struct {
		name     string
		schedule config.Schedule
		when     time.Time
		want     float64
	}{
		// F3.AC1: 06:30 → 21.0, 22:30 → 18.0, every day.
		{"F3.AC1 noon", config.Schedule{
			{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0},
			{From: config.Clock{Hour: 22, Minute: 30}, Target: 18.0},
		}, wall(0, 12, 0), 21.0},
		{"F3.AC1 23:00", config.Schedule{
			{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0},
			{From: config.Clock{Hour: 22, Minute: 30}, Target: 18.0},
		}, wall(0, 23, 0), 18.0},
		{"F3.AC1 03:00 (previous day)", config.Schedule{
			{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0},
			{From: config.Clock{Hour: 22, Minute: 30}, Target: 18.0},
		}, wall(0, 3, 0), 18.0},
		{"F3.AC1 exactly at an entry", config.Schedule{
			{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0},
			{From: config.Clock{Hour: 22, Minute: 30}, Target: 18.0},
		}, wall(0, 22, 30), 18.0},

		// F3.AC3 and F3.AC4: the section-4 example schedule.
		{"F3.AC3 Wednesday 07:00", specSchedule(), wall(0, 7, 0), 21.0},
		{"F3.AC3 Saturday 07:00", specSchedule(), wall(3, 7, 0), 18.0}, // from Friday 22:30
		{"F3.AC3 Saturday 09:00", specSchedule(), wall(3, 9, 0), 21.0}, // from Saturday 08:00
		{"F3.AC4 Monday 05:00", specSchedule(), wall(-2, 5, 0), 18.0},  // from Sunday 22:30

		// F3.AC5: a Sunday-only entry is in force every time of the week.
		{"F3.AC5 Monday 00:00", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Sunday}},
		}, wall(-2, 0, 0), 20.0},
		{"F3.AC5 Tuesday 12:00", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Sunday}},
		}, wall(-1, 12, 0), 20.0},
		{"F3.AC5 Sunday 09:59", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Sunday}},
		}, wall(3, 9, 59), 20.0},
		{"F3.AC5 Sunday 10:00", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Sunday}},
		}, wall(3, 10, 0), 20.0},
		{"F3.AC5 Wednesday 23:00", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Sunday}},
		}, wall(0, 23, 0), 20.0},

		// Weekday identities must not be shifted: Monday and Tuesday entries
		// have different targets so equal-target schedules cannot hide a bug.
		{"Monday only", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Monday}},
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 22.0, Days: []config.Day{config.Tuesday}},
		}, wall(-2, 11, 0), 20.0},
		{"Tuesday only", config.Schedule{
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 20.0, Days: []config.Day{config.Monday}},
			{From: config.Clock{Hour: 10, Minute: 0}, Target: 22.0, Days: []config.Day{config.Tuesday}},
		}, wall(-1, 11, 0), 22.0},

		// The search also goes back a whole week: a Monday-only entry is
		// still in force at 01:00 on the next Monday, before it re-starts.
		{"one entry a week back", config.Schedule{
			{From: config.Clock{Hour: 6, Minute: 30}, Target: 21.0, Days: monToFri},
		}, wall(-2, 1, 0), 21.0},

		// The latest occurrence wins when several entries apply the same
		// day: at 23:00 the 22:30 entry is more recent than 08:00.
		{"latest occurrence wins", specSchedule(), wall(3, 23, 0), 18.0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := targetAt(tc.schedule, tc.when)
			if !ok || got != tc.want {
				t.Errorf("targetAt(%v) = %v, %v; want %v", tc.when.Format(time.RFC3339), got, ok, tc.want)
			}
		})
	}
}

// TestTargetAtEmptySchedule: an empty schedule is invalid configuration,
// but targetAt must not panic; it reports no target.
func TestTargetAtEmptySchedule(t *testing.T) {
	if got, ok := targetAt(config.Schedule{}, wall(0, 12, 0)); ok || got != 0 {
		t.Errorf("targetAt(empty) = %v, %v; want 0, false", got, ok)
	}
}

// TestFixedTargetAtEveryHour covers F3.AC2 through the engine: a room with
// a fixed target keeps it at every time of day.
func TestFixedTargetAtEveryHour(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "bedroom", Target: fp(19.0)}},
	}))
	for h := 0; h < 24; h++ {
		snap := e.Evaluate(wall(0, h, 30))
		if target := snap.Rooms[0].Target; target == nil || *target != 19.0 {
			t.Errorf("target at %02d:30 = %v, want 19", h, target)
		}
	}
	// A room with neither target nor schedule has no target at all.
	e2 := New(baseConfig(config.Zone{ID: "ground", Rooms: []config.Room{{ID: "hallway"}}}))
	if target := e2.Evaluate(wall(0, 12, 0)).Rooms[0].Target; target != nil {
		t.Errorf("sensorless room target = %v, want nil", *target)
	}
}

// TestScheduledTargetThroughEngine checks the schedule via Evaluate and
// that a schedule boundary only takes effect at the next Evaluate/View,
// without any independent cycle of its own.
func TestScheduledTargetThroughEngine(t *testing.T) {
	sched := specSchedule()
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Schedule: &sched}},
	}))
	snap := e.Evaluate(wall(0, 12, 0))
	if target := snap.Rooms[0].Target; target == nil || *target != 21.0 {
		t.Fatalf("noon target = %v, want 21", target)
	}
	// No Evaluate between the two times: View already follows the clock.
	if target := e.View(wall(0, 23, 0)).Rooms[0].Target; target == nil || *target != 18.0 {
		t.Errorf("23:00 View target = %v, want 18", target)
	}
}
