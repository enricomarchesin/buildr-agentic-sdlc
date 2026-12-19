package control

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"heatctl/internal/config"
)

func fp(v float64) *float64 { return &v }

func shelly(n int) config.Sensor {
	return config.Sensor{Device: fmt.Sprintf("shelly-%d", n), Component: 0}
}

func zigbee(name string) config.Sensor { return config.Sensor{Zigbee: name} }

// baseConfig returns a config with the SPEC's default control timings and
// the given zones. Tests override Unit, Hysteresis and Schedule as needed.
func baseConfig(zones ...config.Zone) config.Config {
	return config.Config{
		Unit: config.C,
		Control: config.ControlConfig{
			CycleInterval:     time.Minute,
			Hysteresis:        0.5,
			StaleAfter:        45 * time.Minute,
			MinSwitchInterval: 5 * time.Minute,
			RelayLease:        15 * time.Minute,
			StartupGrace:      2 * time.Minute,
			ConfirmTimeout:    30 * time.Second,
		},
		Zones: zones,
	}
}

// observe feeds one reading and fails the test on rejection.
func observe(t *testing.T, e *Engine, s config.Sensor, celsius float64, at time.Time) {
	t.Helper()
	if err := e.Observe(s, celsius, at); err != nil {
		t.Fatalf("Observe(%v, %v) = %v, want nil", s, celsius, err)
	}
}

func tempOf(t *testing.T, snap Snapshot, roomID string) *float64 {
	t.Helper()
	for _, r := range snap.Rooms {
		if r.ID == roomID {
			return r.Temperature
		}
	}
	t.Fatalf("snapshot has no room %q", roomID)
	return nil
}

// TestObserveRejectsBadInput covers F2.AC2 and R3: unknown sensors,
// non-finite and out-of-range values are rejected with actionable errors,
// the boundary values are accepted, and a rejected reading never becomes
// the sensor's last valid one.
func TestObserveRejectsBadInput(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20), Sensors: []config.Sensor{shelly(1)}}},
	}))
	s := shelly(1)
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	unknown := config.Sensor{Device: "ghost", Component: 3}
	err := e.Observe(unknown, 20.0, now)
	var oe *ObserveError
	if !errorAs(err, &oe) || oe.Kind != KindUnknownSensor {
		t.Fatalf("unknown sensor: got %v, want KindUnknownSensor", err)
	}
	if !strings.Contains(err.Error(), "ghost") || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("unknown-sensor error %q should name the sensor and the reason", err)
	}
	if got := KindUnknownSensor.String(); got != "unknown_sensor" {
		t.Errorf("KindUnknownSensor.String() = %q", got)
	}

	for _, bad := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		err := e.Observe(s, bad, now)
		if !errorAs(err, &oe) || oe.Kind != KindNonFiniteValue {
			t.Fatalf("Observe(%v) = %v, want KindNonFiniteValue", bad, err)
		}
		if !strings.Contains(err.Error(), "shelly-1") {
			t.Errorf("non-finite error %q should name the sensor", err)
		}
	}
	if got := KindNonFiniteValue.String(); got != "non_finite_value" {
		t.Errorf("KindNonFiniteValue.String() = %q", got)
	}

	for _, bad := range []float64{-40.1, 85.1} {
		err := e.Observe(s, bad, now)
		if !errorAs(err, &oe) || oe.Kind != KindOutOfRange {
			t.Fatalf("Observe(%v) = %v, want KindOutOfRange", bad, err)
		}
		msg := err.Error()
		if !strings.Contains(msg, fmt.Sprintf("%v", bad)) ||
			!strings.Contains(msg, "outside the allowed range") {
			t.Errorf("range error %q should state the value and the range", msg)
		}
	}
	if got := KindOutOfRange.String(); got != "out_of_range" {
		t.Errorf("KindOutOfRange.String() = %q", got)
	}

	// Nothing valid has arrived, so the room still has no temperature:
	// every rejection above left the last-valid reading untouched.
	if temp := tempOf(t, e.Evaluate(now), "living"); temp != nil {
		t.Errorf("temperature after rejections = %v, want nil", *temp)
	}

	// The range boundary is inclusive (R3).
	for _, edge := range []float64{-40.0, 85.0} {
		observe(t, e, s, edge, now)
		if temp := tempOf(t, e.Evaluate(now), "living"); temp == nil || *temp != edge {
			t.Errorf("temperature after reading %v = %v, want %v", edge, temp, edge)
		}
	}
}

func errorAs(err error, target **ObserveError) bool {
	oe, ok := err.(*ObserveError)
	if ok {
		*target = oe
	}
	return ok
}

// TestObserveReplacesLastValidReading: a new valid reading replaces the
// old one; a rejected reading changes nothing.
func TestObserveReplacesLastValidReading(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20), Sensors: []config.Sensor{shelly(1)}}},
	}))
	s := shelly(1)
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	observe(t, e, s, 20.0, t0)
	if err := e.Observe(s, 200.0, t0.Add(time.Minute)); err == nil {
		t.Fatal("out-of-range reading accepted")
	}
	snap := e.Evaluate(t0.Add(2 * time.Minute))
	if temp := tempOf(t, snap, "living"); temp == nil || *temp != 20.0 {
		t.Errorf("temperature = %v, want 20 (the last valid reading)", temp)
	}
}

// TestRoomMean covers F2.AC1: the room temperature is the mean of its
// fresh sensors' readings.
func TestRoomMean(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID: "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20),
			Sensors: []config.Sensor{shelly(1), zigbee("living-display")}}},
	}))
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	observe(t, e, shelly(1), 19.0, now)
	observe(t, e, zigbee("living-display"), 20.0, now)
	snap := e.Evaluate(now)
	if temp := tempOf(t, snap, "living"); temp == nil || *temp != 19.5 {
		t.Errorf("temperature = %v, want 19.5", temp)
	}
	for _, r := range snap.Rooms {
		if r.ID == "living" && (len(r.Readings) != 2 || r.Readings[0] != 19.0 || r.Readings[1] != 20.0) {
			t.Errorf("readings = %v, want [19 20] in sensor order", r.Readings)
		}
	}
}

// TestStaleSensor covers F2.AC3 and B1: a sensor whose last valid reading
// is older than stale_after no longer counts; exactly stale_after is fresh.
func TestStaleSensor(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20), Sensors: []config.Sensor{shelly(1)}}},
	}))
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	observe(t, e, shelly(1), 19.0, t0)

	stale := e.Evaluate(t0.Add(45 * time.Minute)) // exactly stale_after: fresh
	if temp := tempOf(t, stale, "living"); temp == nil || *temp != 19.0 {
		t.Errorf("at stale_after temperature = %v, want 19", temp)
	}
	expired := e.Evaluate(t0.Add(45*time.Minute + time.Nanosecond))
	if temp := tempOf(t, expired, "living"); temp != nil {
		t.Errorf("just past stale_after temperature = %v, want nil", *temp)
	}
	if z := expired.Zones[0]; z.HasTemperature || z.Desired {
		t.Errorf("zone after all sensors stale: %+v, want no temperature and off", z)
	}
}

// TestFreshness checks the age rule directly, including a wall-clock time
// without monotonic readings and a negative age after a clock jump back.
func TestFreshness(t *testing.T) {
	at := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	staleAfter := 45 * time.Minute
	if !fresh(at, at.Add(45*time.Minute), staleAfter) {
		t.Error("age equal to stale_after should be fresh")
	}
	if fresh(at, at.Add(45*time.Minute+1), staleAfter) {
		t.Error("age past stale_after should be stale")
	}
	if !fresh(at, at.Add(-time.Hour), staleAfter) {
		t.Error("negative age (clock jumped back) should be fresh")
	}
	if fresh(time.Time{}, at, staleAfter) {
		t.Error("a sensor that never reported is not fresh")
	}
	// Times from time.Now() carry a monotonic reading; the arithmetic
	// must work the same.
	n := time.Now()
	if !fresh(n, n.Add(time.Minute), staleAfter) {
		t.Error("monotonic age within stale_after should be fresh")
	}
}

// TestDemandHysteresis covers B4: demand starts false, is set at or below
// target − hysteresis, cleared at or above target + hysteresis, and kept
// in between.
func TestDemandHysteresis(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20.0), Sensors: []config.Sensor{shelly(1)}}},
	}))
	s := shelly(1)
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	steps := []struct {
		celsius float64
		want    bool
	}{
		{20.0, false}, // inside the band on a fresh engine: no demand (R4)
		{20.4, false}, // inside the band: previous demand kept
		{19.6, false}, // inside the band: previous demand kept
		{19.5, true},  // at target − hysteresis: demands
		{19.6, true},  // inside the band: previous demand kept
		{20.4, true},  // inside the band: previous demand kept
		{20.5, false}, // at target + hysteresis: stops demanding
	}
	for i, st := range steps {
		observe(t, e, s, st.celsius, t0.Add(time.Duration(i)*time.Minute))
		snap := e.Evaluate(t0.Add(time.Duration(i)*time.Minute + time.Second))
		for _, r := range snap.Rooms {
			if r.ID == "living" && r.Demand != st.want {
				t.Errorf("step %d (%v °C): demand = %v, want %v", i, st.celsius, r.Demand, st.want)
			}
		}
	}
}

// TestZoneDecision covers B5 and F4.AC1–AC5.
func TestZoneDecision(t *testing.T) {
	cfg := baseConfig(
		config.Zone{
			ID: "ground",
			Rooms: []config.Room{
				{ID: "living", Target: fp(20.0), Sensors: []config.Sensor{shelly(1)}},
				{ID: "kitchen", Target: fp(20.0), Sensors: []config.Sensor{shelly(2)}},
				{ID: "hallway"}, // no sensors, no target: never votes
			},
		},
		config.Zone{
			ID: "upstairs",
			Rooms: []config.Room{
				{ID: "bedroom", Target: fp(19.0), Sensors: []config.Sensor{zigbee("bed")}},
			},
		},
		config.Zone{
			ID: "attic",
			Rooms: []config.Room{
				{ID: "storage"}, // no sensors at all
			},
		},
	)
	e := New(cfg)
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	// F4.AC1: target 20, reading 19.4 → desired on.
	observe(t, e, shelly(1), 19.4, t0)
	snap := e.Evaluate(t0)
	if z := snap.Zones[0]; !z.Desired || !z.HasTemperature {
		t.Errorf("F4.AC1: zone ground = %+v, want desired", z)
	}

	// F4.AC2: 20.4 keeps it on, 20.5 turns it off.
	observe(t, e, shelly(1), 20.4, t0.Add(time.Minute))
	if z := e.Evaluate(t0.Add(time.Minute)).Zones[0]; !z.Desired {
		t.Errorf("F4.AC2: zone ground at 20.4 = %+v, want still desired", z)
	}
	observe(t, e, shelly(1), 20.5, t0.Add(2*time.Minute))
	if z := e.Evaluate(t0.Add(2 * time.Minute)).Zones[0]; z.Desired {
		t.Errorf("F4.AC2: zone ground at 20.5 = %+v, want off", z)
	}

	// F4.AC3: one room demands, another has no temperature, a third has no
	// sensors: the relay is on.
	observe(t, e, shelly(1), 19.0, t0.Add(3*time.Minute))
	snap = e.Evaluate(t0.Add(3 * time.Minute))
	if z := snap.Zones[0]; !z.Desired {
		t.Errorf("F4.AC3: zone ground = %+v, want desired", z)
	}
	for _, r := range []string{"kitchen", "hallway"} {
		if temp := tempOf(t, snap, r); temp != nil {
			t.Errorf("room %s temperature = %v, want nil", r, *temp)
		}
	}

	// F4.AC4: every sensor of a zone goes stale → off and degraded.
	now := t0.Add(time.Hour)
	snap = e.Evaluate(now) // kitchen's (never-reported) sensor aside, ground
	// still has living's stale reading by now? living read at t0+3m, which
	// is more than 45m before now, so the whole zone is degraded.
	if z := snap.Zones[0]; z.Desired || z.HasTemperature {
		t.Errorf("F4.AC4: zone ground after everything went stale = %+v, want off and no temperature", z)
	}

	// F4.AC5: a zone whose only room has no sensors never demands.
	if z := snap.Zones[2]; z.Desired || z.HasTemperature {
		t.Errorf("F4.AC5: zone attic (sensorless room) = %+v, want off", z)
	}
}

// TestFahrenheit covers F4.AC6 and B1's conversion: with unit F and the
// default hysteresis 1.0, °C readings are converted as they arrive and
// decide in °F.
func TestFahrenheit(t *testing.T) {
	cfg := baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(68.0), Sensors: []config.Sensor{shelly(1)}}},
	})
	cfg.Unit = config.F
	cfg.Control.Hysteresis = 1.0 // the F default per SPEC section 4
	e := New(cfg)
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	steps := []struct {
		celsius float64
		want    bool
	}{
		{19.4, true},  // 66.92 °F ≤ 67: demands
		{20.5, true},  // 68.9 °F, inside the band: keeps previous demand
		{20.6, false}, // 69.08 °F ≥ 69: stops demanding
	}
	for i, st := range steps {
		at := t0.Add(time.Duration(i) * time.Minute)
		observe(t, e, shelly(1), st.celsius, at)
		snap := e.Evaluate(at)
		if r := snap.Rooms[0]; r.Demand != st.want {
			t.Errorf("%v °C: demand = %v, want %v", st.celsius, r.Demand, st.want)
		}
		if snap.Unit != config.F {
			t.Errorf("snapshot unit = %q, want F", snap.Unit)
		}
	}
	// 19.4 °C is reported as 66.92 °F, not 19.4.
	observe(t, e, shelly(1), 19.4, t0.Add(time.Hour))
	snap := e.Evaluate(t0.Add(time.Hour))
	if got := snap.Rooms[0].Readings[0]; math.Abs(got-66.92) > 1e-9 {
		t.Errorf("reading = %v, want 66.92 °F", got)
	}
}

// TestViewDoesNotChangeDemand: View reports the current picture and the
// demand the last Evaluate stored; it never decides demand itself.
func TestViewDoesNotChangeDemand(t *testing.T) {
	e := New(baseConfig(config.Zone{
		ID:    "ground",
		Rooms: []config.Room{{ID: "living", Target: fp(20.0), Sensors: []config.Sensor{shelly(1)}}},
	}))
	s := shelly(1)
	t0 := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	observe(t, e, s, 19.0, t0)

	// Before any Evaluate the room has no demand, even though it is below
	// the target (R4: inside/outside is only decided by a control cycle).
	if v := e.View(t0); v.Rooms[0].Demand {
		t.Error("View before any Evaluate reported demand")
	}
	if v := e.View(t0); v.Rooms[0].Demand {
		t.Error("repeated View changed state")
	}
	if z := e.View(t0).Zones[0]; z.Desired {
		t.Error("View before any Evaluate desired heat")
	}

	e.Evaluate(t0) // decides: 19.0 ≤ 19.5 → demand
	if v := e.View(t0); !v.Rooms[0].Demand || !v.Zones[0].Desired {
		t.Error("View should report the demand Evaluate stored")
	}

	// The room warms into the band: View shows the new temperature but the
	// kept demand; Evaluate likewise keeps it.
	observe(t, e, s, 20.0, t0.Add(time.Minute))
	v := e.View(t0.Add(time.Minute))
	if v.Rooms[0].Temperature == nil || *v.Rooms[0].Temperature != 20.0 {
		t.Errorf("View temperature = %v, want 20", v.Rooms[0].Temperature)
	}
	if !v.Rooms[0].Demand {
		t.Error("View should keep the stored demand inside the band")
	}
	if snap := e.Evaluate(t0.Add(time.Minute)); !snap.Rooms[0].Demand {
		t.Error("Evaluate should keep the previous demand inside the band")
	}
}

// TestStartupComplete covers R4: every room with sensors needs a fresh
// temperature; sensorless rooms are ignored.
func TestStartupComplete(t *testing.T) {
	cfg := baseConfig(
		config.Zone{
			ID: "ground",
			Rooms: []config.Room{
				{ID: "living", Target: fp(20), Sensors: []config.Sensor{shelly(1)}},
				{ID: "hallway"}, // sensorless: ignored
			},
		},
		config.Zone{
			ID:    "upstairs",
			Rooms: []config.Room{{ID: "bedroom", Target: fp(19), Sensors: []config.Sensor{zigbee("bed")}}},
		},
	)
	e := New(cfg)
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

	if e.StartupComplete(now) {
		t.Error("ready before any reading")
	}
	observe(t, e, shelly(1), 19.0, now)
	if e.StartupComplete(now) {
		t.Error("ready while the bedroom sensor has not reported")
	}
	observe(t, e, zigbee("bed"), 18.5, now)
	if !e.StartupComplete(now) {
		t.Error("not ready once every sensor room has a temperature")
	}
	// Both readings go stale: readiness is gone again.
	if e.StartupComplete(now.Add(46 * time.Minute)) {
		t.Error("ready with only stale readings")
	}

	// A house without any sensors is ready immediately.
	e2 := New(baseConfig(config.Zone{ID: "ground", Rooms: []config.Room{{ID: "hallway"}}}))
	if !e2.StartupComplete(now) {
		t.Error("an all-sensorless house should be ready immediately")
	}
}

// TestSnapshotOrder checks that rooms and zones keep configuration order
// and the snapshot carries the configured unit.
func TestSnapshotOrder(t *testing.T) {
	e := New(baseConfig(
		config.Zone{ID: "ground", Rooms: []config.Room{
			{ID: "living", Target: fp(21)},
			{ID: "hallway"},
		}},
		config.Zone{ID: "upstairs", Rooms: []config.Room{
			{ID: "bedroom", Target: fp(19)},
			{ID: "bathroom", Target: fp(22)},
		}},
	))
	snap := e.Evaluate(time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC))
	wantRooms := []string{"living", "hallway", "bedroom", "bathroom"}
	if len(snap.Rooms) != len(wantRooms) {
		t.Fatalf("rooms = %v, want %v", snap.Rooms, wantRooms)
	}
	for i, id := range wantRooms {
		if snap.Rooms[i].ID != id {
			t.Errorf("room %d = %q, want %q", i, snap.Rooms[i].ID, id)
		}
	}
	if len(snap.Zones) != 2 || snap.Zones[0].ID != "ground" || snap.Zones[1].ID != "upstairs" {
		t.Errorf("zones = %+v, want ground then upstairs", snap.Zones)
	}
	if snap.Unit != config.C {
		t.Errorf("unit = %q, want C", snap.Unit)
	}
}
