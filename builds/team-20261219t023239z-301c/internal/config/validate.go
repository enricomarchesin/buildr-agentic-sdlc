package config

import (
	"fmt"
	"math"
	"strings"
	"time"
)

// Validate checks every value rule of SPEC.md section 4 against a Config and
// returns all violations found, each naming its full key path and the rule it
// breaks. It is also what Parse runs after decoding, so the rules hold for
// both parsed files and hand-built Configs.
func Validate(c Config) []error {
	v := validator{c: c}
	v.checkUnit()
	v.checkMQTT()
	v.checkControl()
	v.checkZones()
	return v.errs
}

// validator accumulates validation errors. unitOK records whether the unit is
// one of C/F; unit-dependent rules (target ranges) are skipped when it is not,
// because the unit error already explains the problem.
type validator struct {
	c      Config
	errs   []error
	unitOK bool
}

func (v *validator) addf(format string, args ...any) {
	v.errs = append(v.errs, fmt.Errorf(format, args...))
}

func (v *validator) checkUnit() {
	switch v.c.Unit {
	case C, F:
		v.unitOK = true
	case "":
		v.addf("unit: required, must be \"C\" or \"F\"")
	default:
		v.addf("unit: must be \"C\" or \"F\", got %q", string(v.c.Unit))
	}
}

func (v *validator) checkMQTT() {
	if v.c.MQTT.Broker == "" {
		v.addf("mqtt.broker: required, must name the MQTT broker (e.g. \"tcp://192.168.1.10:1883\")")
	}
}

// checkControl checks the duration and hysteresis rules.
func (v *validator) checkControl() {
	durations := []struct {
		key string
		d   time.Duration
	}{
		{"cycle_interval", v.c.Control.CycleInterval},
		{"stale_after", v.c.Control.StaleAfter},
		{"min_switch_interval", v.c.Control.MinSwitchInterval},
		{"relay_lease", v.c.Control.RelayLease},
		{"startup_grace", v.c.Control.StartupGrace},
		{"confirm_timeout", v.c.Control.ConfirmTimeout},
	}
	for _, d := range durations {
		if d.d <= 0 {
			v.addf("control.%s: must be a positive duration, got %s", d.key, d.d)
		}
	}
	if math.IsNaN(v.c.Control.Hysteresis) || math.IsInf(v.c.Control.Hysteresis, 0) {
		v.addf("control.hysteresis: must be a finite number, got %g", v.c.Control.Hysteresis)
	} else if v.c.Control.Hysteresis < 0 {
		v.addf("control.hysteresis: must be at least 0, got %g", v.c.Control.Hysteresis)
	}
	if v.c.Control.RelayLease > 0 && v.c.Control.RelayLease <= v.c.Control.CycleInterval {
		v.addf("control.relay_lease: must be longer than control.cycle_interval (%s), got %s",
			v.c.Control.CycleInterval, v.c.Control.RelayLease)
	}
}

func (v *validator) checkZones() {
	if len(v.c.Zones) == 0 {
		v.addf("zones: required, at least one zone")
		return
	}
	zoneIDs := map[string]string{} // zone id -> first key path
	roomIDs := map[string]string{} // room id -> first key path
	relays := map[Relay]string{}   // relay -> first key path
	sensors := map[Sensor]string{} // sensor -> first key path

	for i, z := range v.c.Zones {
		zp := fmt.Sprintf("zones[%d]", i)
		if z.ID == "" {
			v.addf("%s.id: required, must be a non-empty string", zp)
		} else if first, dup := zoneIDs[z.ID]; dup {
			v.addf("%s.id: duplicate zone id %q, already used at %s", zp, z.ID, first)
		} else {
			zoneIDs[z.ID] = zp + ".id"
		}

		if z.Relay.Device == "" {
			v.addf("%s.relay.device: required, must be the device's MQTT topic prefix", zp)
		}
		if z.Relay.Switch < 0 {
			v.addf("%s.relay.switch: must be 0 or more, got %d", zp, z.Relay.Switch)
		}
		if first, dup := relays[z.Relay]; dup {
			v.addf("%s.relay: relay %q switch %d is already used by %s", zp, z.Relay.Device, z.Relay.Switch, first)
		} else {
			relays[z.Relay] = zp + ".relay"
		}

		if len(z.Rooms) == 0 {
			v.addf("%s.rooms: required, at least one room", zp)
			continue
		}
		for j, room := range z.Rooms {
			rp := fmt.Sprintf("%s.rooms[%d]", zp, j)
			v.checkRoom(rp, room, roomIDs, sensors)
		}
	}
}

func (v *validator) checkRoom(rp string, room Room, roomIDs map[string]string, sensors map[Sensor]string) {
	if room.ID == "" {
		v.addf("%s.id: required, must be a non-empty string", rp)
	} else if first, dup := roomIDs[room.ID]; dup {
		v.addf("%s.id: duplicate room id %q, already used at %s (room ids are unique across the whole house)", rp, room.ID, first)
	} else {
		roomIDs[room.ID] = rp + ".id"
	}

	hasTarget := room.Target != nil
	hasSchedule := room.Schedule != nil
	if hasTarget && hasSchedule {
		v.addf("%s.target: must not be combined with \"schedule\"; a room with sensors has either target or schedule, not both", rp)
	}
	if len(room.Sensors) > 0 && !hasTarget && !hasSchedule {
		v.addf("%s: a room with sensors must set either \"target\" or \"schedule\"", rp)
	}
	if hasTarget {
		v.checkTargetRange(rp+".target", *room.Target)
	}
	if hasSchedule {
		v.checkSchedule(rp+".schedule", *room.Schedule)
	}
	for k, s := range room.Sensors {
		sp := fmt.Sprintf("%s.sensors[%d]", rp, k)
		v.checkSensor(sp, s, sensors)
	}
}

// checkTargetRange validates one target against the configured unit's
// inclusive range.
func (v *validator) checkTargetRange(path string, target float64) {
	if !v.unitOK {
		return
	}
	lo, hi := 7.0, 25.0
	if v.c.Unit == F {
		lo, hi = 45.0, 77.0
	}
	if math.IsNaN(target) || math.IsInf(target, 0) {
		v.addf("%s: must be a finite number, got %g", path, target)
		return
	}
	if target < lo || target > hi {
		v.addf("%s: %g must be between %g and %g inclusive (unit %s)", path, target, lo, hi, v.c.Unit)
	}
}

func (v *validator) checkSchedule(path string, schedule Schedule) {
	if len(schedule) == 0 {
		v.addf("%s: must have at least one entry", path)
		return
	}
	for i, e := range schedule {
		ep := fmt.Sprintf("%s[%d]", path, i)
		if e.Days != nil && len(e.Days) == 0 {
			v.addf("%s.days: must list at least one day, or omit \"days\" for every day", ep)
		}
		if e.From.Hour < 0 || e.From.Hour > 23 || e.From.Minute < 0 || e.From.Minute > 59 {
			v.addf("%s.from: must be \"HH:MM\" 24-hour local time (e.g. \"06:30\"), got %s", ep, formatClock(e.From))
		}
		v.checkTargetRange(ep+".target", e.Target)
		seen := map[Day]bool{}
		for k, d := range e.Days {
			if d > Sunday {
				v.addf("%s.days[%d]: invalid day %d; expected mon, tue, wed, thu, fri, sat or sun", ep, k, d)
				continue
			}
			if seen[d] {
				v.addf("%s.days[%d]: day %q is listed twice", ep, k, dayNames[d])
				continue
			}
			seen[d] = true
		}
	}
	// No two entries may apply at the same time on the same day: that means
	// the same "from" with overlapping day sets.
	for j := range schedule {
		for i := range j {
			if schedule[i].From != schedule[j].From {
				continue
			}
			if days := overlappingDays(schedule[i].Days, schedule[j].Days); len(days) > 0 {
				v.addf("%s[%d]: applies at %s on %s, which schedule[%d] already covers; no two entries may apply at the same time on the same day",
					path, j, formatClock(schedule[j].From), strings.Join(days, ", "), i)
			}
		}
	}
}

func (v *validator) checkSensor(sp string, s Sensor, sensors map[Sensor]string) {
	both := s.Device != "" && s.Zigbee != ""
	neither := s.Device == "" && s.Zigbee == ""
	switch {
	case both:
		v.addf("%s: \"zigbee\" and \"device\" are mutually exclusive; a sensor is either a Shelly channel (device, component) or a Zigbee sensor (zigbee)", sp)
		return
	case neither:
		v.addf("%s: must identify a Shelly channel (device, component) or a Zigbee sensor (zigbee)", sp)
		return
	}
	if s.Device != "" && s.Component < 0 {
		v.addf("%s.component: must be 0 or more, got %d", sp, s.Component)
	}
	if first, dup := sensors[s]; dup {
		v.addf("%s: sensor %s is already listed at %s; a sensor is listed under at most one room", sp, describeSensor(s), first)
		return
	}
	sensors[s] = sp
}

// overlappingDays returns the day names covered by both day sets; a nil set
// means every day.
func overlappingDays(a, b []Day) []string {
	inA := daySet(a)
	inB := daySet(b)
	var out []string
	for d := Monday; d <= Sunday; d++ {
		if inA[d] && inB[d] {
			out = append(out, dayNames[d])
		}
	}
	return out
}

func daySet(days []Day) [7]bool {
	var set [7]bool
	if len(days) == 0 {
		for d := range set {
			set[d] = true
		}
		return set
	}
	for _, d := range days {
		if d <= Sunday {
			set[d] = true
		}
	}
	return set
}

func describeSensor(s Sensor) string {
	if s.Zigbee != "" {
		return fmt.Sprintf("zigbee %q", s.Zigbee)
	}
	return fmt.Sprintf("device %q component %d", s.Device, s.Component)
}

func formatClock(c Clock) string {
	return fmt.Sprintf("%02d:%02d", c.Hour, c.Minute)
}
