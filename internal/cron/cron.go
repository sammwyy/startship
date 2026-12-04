package cron

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Schedule represents a parsed standard 5-field cron expression
// (minute, hour, day-of-month, month, day-of-week).
type Schedule struct {
	raw     string
	minutes uint64
	hours   uint32
	dom     uint32
	months  uint16
	dow     uint8
	domAny  bool
	dowAny  bool
	fields  [5]string
}

var monthNames = map[string]int{
	"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4,
	"MAY": 5, "JUN": 6, "JUL": 7, "AUG": 8,
	"SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
}

var dowNames = map[string]int{
	"SUN": 0, "MON": 1, "TUE": 2, "WED": 3,
	"THU": 4, "FRI": 5, "SAT": 6,
}

var dowLabels = [7]string{
	"Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday",
}

var aliases = map[string]string{
	"@yearly":   "0 0 1 1 *",
	"@annually": "0 0 1 1 *",
	"@monthly":  "0 0 1 * *",
	"@weekly":   "0 0 * * 0",
	"@daily":    "0 0 * * *",
	"@midnight": "0 0 * * *",
	"@hourly":   "0 * * * *",
}

// Parse validates and parses a standard 5-field cron expression or alias.
func Parse(expr string) (*Schedule, error) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, fmt.Errorf("cron schedule is required")
	}
	canonical := trimmed
	if expanded, ok := aliases[strings.ToLower(trimmed)]; ok {
		canonical = expanded
	}
	parts := strings.Fields(canonical)
	if len(parts) != 5 {
		return nil, fmt.Errorf("cron schedule must have 5 fields (minute hour day-of-month month day-of-week)")
	}
	minutes, _, err := parseField(parts[0], 0, 59, nil)
	if err != nil {
		return nil, fmt.Errorf("minute field: %w", err)
	}
	hours, _, err := parseField(parts[1], 0, 23, nil)
	if err != nil {
		return nil, fmt.Errorf("hour field: %w", err)
	}
	dom, domAny, err := parseField(parts[2], 1, 31, nil)
	if err != nil {
		return nil, fmt.Errorf("day-of-month field: %w", err)
	}
	months, _, err := parseField(parts[3], 1, 12, monthNames)
	if err != nil {
		return nil, fmt.Errorf("month field: %w", err)
	}
	dow, dowAny, err := parseField(parts[4], 0, 7, dowNames)
	if err != nil {
		return nil, fmt.Errorf("day-of-week field: %w", err)
	}
	// Normalize 7 (Sunday) to 0.
	if dow&(1<<7) != 0 {
		dow |= 1 << 0
		dow &^= 1 << 7
	}
	return &Schedule{
		raw:     trimmed,
		minutes: minutes,
		hours:   uint32(hours),
		dom:     uint32(dom),
		months:  uint16(months),
		dow:     uint8(dow),
		domAny:  domAny,
		dowAny:  dowAny,
		fields:  [5]string{parts[0], parts[1], parts[2], parts[3], parts[4]},
	}, nil
}

func parseField(field string, minVal, maxVal int, names map[string]int) (uint64, bool, error) {
	if field == "*" {
		return rangeBits(minVal, maxVal, 1), true, nil
	}
	var mask uint64
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return 0, false, fmt.Errorf("empty list element")
		}
		step := 1
		rangePart := part
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 || pieces[0] == "" || pieces[1] == "" {
				return 0, false, fmt.Errorf("invalid step %q", part)
			}
			s, err := strconv.Atoi(pieces[1])
			if err != nil || s <= 0 {
				return 0, false, fmt.Errorf("invalid step %q", part)
			}
			rangePart = pieces[0]
			step = s
		}
		var start, end int
		switch {
		case rangePart == "*":
			start, end = minVal, maxVal
		case strings.Contains(rangePart, "-"):
			bounds := strings.Split(rangePart, "-")
			if len(bounds) != 2 {
				return 0, false, fmt.Errorf("invalid range %q", rangePart)
			}
			var err error
			start, err = parseAtom(bounds[0], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			end, err = parseAtom(bounds[1], minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			if start > end {
				return 0, false, fmt.Errorf("range start %d exceeds end %d", start, end)
			}
		default:
			v, err := parseAtom(rangePart, minVal, maxVal, names)
			if err != nil {
				return 0, false, err
			}
			start = v
			if strings.Contains(part, "/") {
				end = maxVal
			} else {
				end = v
			}
		}
		mask |= rangeBits(start, end, step)
	}
	if mask == 0 {
		return 0, false, fmt.Errorf("no matching values")
	}
	return mask, false, nil
}

func parseAtom(s string, minVal, maxVal int, names map[string]int) (int, error) {
	if names != nil {
		if v, ok := names[strings.ToUpper(s)]; ok {
			return v, nil
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", s)
	}
	if v < minVal || v > maxVal {
		return 0, fmt.Errorf("value %d out of range [%d, %d]", v, minVal, maxVal)
	}
	return v, nil
}

func rangeBits(start, end, step int) uint64 {
	var mask uint64
	for i := start; i <= end; i += step {
		mask |= 1 << uint(i)
	}
	return mask
}

// Matches reports whether t (at minute precision) matches the schedule.
func (s *Schedule) Matches(t time.Time) bool {
	if s.months&(1<<uint(t.Month())) == 0 {
		return false
	}
	if !s.dayMatches(t) {
		return false
	}
	if s.hours&(1<<uint(t.Hour())) == 0 {
		return false
	}
	return s.minutes&(1<<uint(t.Minute())) != 0
}

func (s *Schedule) dayMatches(t time.Time) bool {
	domMatch := s.dom&(1<<uint(t.Day())) != 0
	dowMatch := s.dow&(1<<uint(t.Weekday())) != 0
	if s.domAny && s.dowAny {
		return true
	}
	if s.domAny {
		return dowMatch
	}
	if s.dowAny {
		return domMatch
	}
	// Standard Vixie cron: if both DOM and DOW are restricted, match if either matches.
	return domMatch || dowMatch
}

// Next returns the next activation time strictly after from, in from's location.
// Returns the zero time if no match exists within 5 years (e.g. Feb 31).
func (s *Schedule) Next(from time.Time) time.Time {
	t := from.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(5, 0, 0)
	for !t.After(limit) {
		if s.months&(1<<uint(t.Month())) == 0 {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, t.Location())
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, t.Location())
			continue
		}
		if s.hours&(1<<uint(t.Hour())) == 0 {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, t.Location())
			continue
		}
		if s.minutes&(1<<uint(t.Minute())) == 0 {
			t = t.Add(time.Minute)
			continue
		}
		return t
	}
	return time.Time{}
}

// Describe returns a concise human-readable description of the cron schedule.
func (s *Schedule) Describe() string {
	min, hour, dom, mon, dow := s.fields[0], s.fields[1], s.fields[2], s.fields[3], s.fields[4]
	if min == "*" && hour == "*" && dom == "*" && mon == "*" && dow == "*" {
		return "Every minute"
	}
	if strings.HasPrefix(min, "*/") && hour == "*" && dom == "*" && mon == "*" && dow == "*" {
		if n, err := strconv.Atoi(min[2:]); err == nil && n > 0 {
			if n == 1 {
				return "Every minute"
			}
			return fmt.Sprintf("Every %d minutes", n)
		}
	}
	if dom == "*" && mon == "*" && dow == "*" {
		if m, err := strconv.Atoi(min); err == nil {
			if hour == "*" {
				if m == 0 {
					return "Every hour"
				}
				return fmt.Sprintf("Every hour at :%02d", m)
			}
			if strings.HasPrefix(hour, "*/") {
				if n, err := strconv.Atoi(hour[2:]); err == nil && n > 0 {
					if m == 0 {
						return fmt.Sprintf("Every %d hours", n)
					}
					return fmt.Sprintf("Every %d hours at :%02d", n, m)
				}
			}
			if h, err := strconv.Atoi(hour); err == nil {
				return fmt.Sprintf("Daily at %02d:%02d", h, m)
			}
		}
	}
	if dom == "*" && mon == "*" && dow != "*" {
		if m, err1 := strconv.Atoi(min); err1 == nil {
			if h, err2 := strconv.Atoi(hour); err2 == nil {
				if dow == "1-5" || strings.EqualFold(dow, "MON-FRI") {
					return fmt.Sprintf("Weekdays at %02d:%02d", h, m)
				}
				if d, err := parseAtom(dow, 0, 7, dowNames); err == nil {
					return fmt.Sprintf("Every %s at %02d:%02d", dowLabels[d%7], h, m)
				}
			}
		}
	}
	if dom != "*" && mon == "*" && dow == "*" {
		if m, err1 := strconv.Atoi(min); err1 == nil {
			if h, err2 := strconv.Atoi(hour); err2 == nil {
				if d, err3 := strconv.Atoi(dom); err3 == nil {
					return fmt.Sprintf("Monthly on day %d at %02d:%02d", d, h, m)
				}
			}
		}
	}
	return s.raw
}
