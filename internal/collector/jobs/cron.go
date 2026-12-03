package jobs

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

type cronField struct {
	name     string
	min, max int
	names    []string // names[i] is the name of value min+i; nil if none
}

var cronFields = [6]cronField{
	{name: "second", min: 0, max: 59},
	{name: "minute", min: 0, max: 59},
	{name: "hour", min: 0, max: 23},
	{name: "day of month", min: 1, max: 31},
	{name: "month", min: 1, max: 12, names: []string{"JAN", "FEB", "MAR", "APR", "MAY", "JUN", "JUL", "AUG", "SEP", "OCT", "NOV", "DEC"}},
	{name: "day of week", min: 0, max: 6, names: []string{"SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"}},
}

var cronPredefined = map[string]bool{
	"@yearly": true, "@annually": true, "@monthly": true, "@weekly": true,
	"@daily": true, "@midnight": true, "@hourly": true,
}

// ValidateCron returns an error when expr is not a 6-field cron expression (seconds first), a predefined name, or "@every" with a duration of 1s or more.
func ValidateCron(expr string) error {
	if strings.HasPrefix(expr, "@") {
		if cronPredefined[expr] {
			return nil
		}
		if d, ok := strings.CutPrefix(expr, "@every "); ok {
			dur, err := time.ParseDuration(strings.TrimSpace(d))
			if err != nil {
				return fmt.Errorf("invalid @every duration %q: %w", d, err)
			}
			if dur < time.Second {
				return fmt.Errorf("@every duration %q is shorter than 1s", d)
			}
			return nil
		}
		return fmt.Errorf("unknown schedule %q", expr)
	}
	parts := strings.Split(expr, " ")
	if len(parts) != len(cronFields) {
		return fmt.Errorf("cron expression needs %d space-separated fields, got %d", len(cronFields), len(parts))
	}
	for i, p := range parts {
		if err := validateCronField(cronFields[i], p); err != nil {
			return err
		}
	}
	return nil
}

func validateCronField(f cronField, s string) error {
	if s == "" {
		return fmt.Errorf("%s field is empty", f.name)
	}
	for item := range strings.SplitSeq(s, ",") {
		if err := validateCronItem(f, item); err != nil {
			return fmt.Errorf("%s field %q: %w", f.name, s, err)
		}
	}
	return nil
}

func validateCronItem(f cronField, item string) error {
	rng, step, hasStep := strings.Cut(item, "/")
	if hasStep {
		n, err := strconv.Atoi(step)
		if err != nil || n < 1 {
			return fmt.Errorf("invalid step %q", step)
		}
	}
	if rng == "*" || rng == "?" {
		return nil
	}
	lo, hi, isRange := strings.Cut(rng, "-")
	a, err := cronValue(f, lo)
	if err != nil {
		return err
	}
	if !isRange {
		return nil
	}
	b, err := cronValue(f, hi)
	if err != nil {
		return err
	}
	if a > b {
		return fmt.Errorf("range %q is reversed", rng)
	}
	return nil
}

func cronValue(f cronField, s string) (int, error) {
	for i, n := range f.names {
		if strings.EqualFold(s, n) {
			return f.min + i, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", s)
	}
	if v < f.min || v > f.max {
		return 0, fmt.Errorf("value %d is outside %d-%d", v, f.min, f.max)
	}
	return v, nil
}
