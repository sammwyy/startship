package cron

import (
	"testing"
	"time"
)

func TestParseAndNext(t *testing.T) {
	base := time.Date(2026, 6, 15, 10, 30, 45, 0, time.UTC) // Monday

	cases := []struct {
		expr string
		want time.Time
		desc string
	}{
		{"* * * * *", time.Date(2026, 6, 15, 10, 31, 0, 0, time.UTC), "Every minute"},
		{"*/5 * * * *", time.Date(2026, 6, 15, 10, 35, 0, 0, time.UTC), "Every 5 minutes"},
		{"0 * * * *", time.Date(2026, 6, 15, 11, 0, 0, 0, time.UTC), "Every hour"},
		{"15 * * * *", time.Date(2026, 6, 15, 11, 15, 0, 0, time.UTC), "Every hour at :15"},
		{"0 */6 * * *", time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC), "Every 6 hours"},
		{"30 3 * * *", time.Date(2026, 6, 16, 3, 30, 0, 0, time.UTC), "Daily at 03:30"},
		{"0 9 * * 1-5", time.Date(2026, 6, 16, 9, 0, 0, 0, time.UTC), "Weekdays at 09:00"},
		{"0 9 * * SUN", time.Date(2026, 6, 21, 9, 0, 0, 0, time.UTC), "Every Sunday at 09:00"},
		{"0 9 * * 7", time.Date(2026, 6, 21, 9, 0, 0, 0, time.UTC), "Every Sunday at 09:00"},
		{"0 0 1 * *", time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), "Monthly on day 1 at 00:00"},
		{"@daily", time.Date(2026, 6, 16, 0, 0, 0, 0, time.UTC), "Daily at 00:00"},
		{"@hourly", time.Date(2026, 6, 15, 11, 0, 0, 0, time.UTC), "Every hour"},
		{"@weekly", time.Date(2026, 6, 21, 0, 0, 0, 0, time.UTC), "Every Sunday at 00:00"},
		{"@monthly", time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), "Monthly on day 1 at 00:00"},
		{"@yearly", time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), "@yearly"},
	}

	for _, tc := range cases {
		sched, err := Parse(tc.expr)
		if err != nil {
			t.Fatalf("Parse(%q): unexpected error: %v", tc.expr, err)
		}
		got := sched.Next(base)
		if !got.Equal(tc.want) {
			t.Errorf("Next(%q) = %v, want %v", tc.expr, got, tc.want)
		}
		if !sched.Matches(got) {
			t.Errorf("Matches(%q, %v) = false, want true", tc.expr, got)
		}
		if desc := sched.Describe(); desc != tc.desc {
			t.Errorf("Describe(%q) = %q, want %q", tc.expr, desc, tc.desc)
		}
	}
}

func TestParseDOMOrDOW(t *testing.T) {
	// Standard Vixie cron: if both DOM and DOW are restricted, either matches.
	sched, err := Parse("0 0 20 * MON")
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	// June 15, 2026 is Monday; next after 00:00 is Sat June 20, then Mon June 22.
	t1 := sched.Next(time.Date(2026, 6, 15, 0, 0, 0, 0, time.UTC))
	want1 := time.Date(2026, 6, 20, 0, 0, 0, 0, time.UTC)
	if !t1.Equal(want1) {
		t.Fatalf("first next = %v, want %v", t1, want1)
	}
	t2 := sched.Next(t1)
	want2 := time.Date(2026, 6, 22, 0, 0, 0, 0, time.UTC)
	if !t2.Equal(want2) {
		t.Fatalf("second next = %v, want %v", t2, want2)
	}
}

func TestParseErrors(t *testing.T) {
	bad := []string{
		"",
		"* * *",
		"* * * * * *",
		"60 * * * *",
		"* 24 * * *",
		"* * 0 * *",
		"* * 32 * *",
		"* * * 13 *",
		"* * * * 8",
		"*/0 * * * *",
		"5-2 * * * *",
		"foo * * * *",
		"1,,2 * * * *",
	}
	for _, expr := range bad {
		if _, err := Parse(expr); err == nil {
			t.Errorf("Parse(%q): expected error, got nil", expr)
		}
	}
}
