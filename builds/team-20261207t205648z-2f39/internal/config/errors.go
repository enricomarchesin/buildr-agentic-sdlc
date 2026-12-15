package config

import "strings"

// FieldError is one configuration problem. Key is the path of the offending
// key in the configuration file, such as "control.hysteresis" or
// "zones[0].rooms[1].target".
type FieldError struct {
	Key string
	Msg string
}

// Errors holds every configuration problem found at once.
type Errors []FieldError

// Error joins the problems, one "key: msg" per line.
func (e Errors) Error() string {
	lines := make([]string, len(e))
	for i, fe := range e {
		if fe.Key == "" {
			lines[i] = fe.Msg
			continue
		}
		lines[i] = fe.Key + ": " + fe.Msg
	}
	return strings.Join(lines, "\n")
}
