package store

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestMaintenanceConfigValidationAndPersistence(t *testing.T) {
	env := Environment{Config: `{"custom_flag":true}`}
	if got := env.MaintenanceConfig(); got.Enabled {
		t.Fatalf("expected disabled default, got %+v", got)
	}
	cfg := MaintenanceConfig{
		Enabled:           true,
		Headline:          "  Upgrading database  ",
		Message:           "Back in 10 minutes.\nThanks for your patience.",
		RetryAfterSeconds: 600,
		ETA:               "10 minutes",
		BypassCIDRs:       []string{" 10.0.0.5/24 ", "192.168.1.10", "192.168.1.10", "2001:db8::1"},
		BypassToken:       "  secret-token-123  ",
	}
	if err := env.SetMaintenanceConfig(cfg); err != nil {
		t.Fatal(err)
	}
	// Verify unrelated keys in environments.config are preserved.
	var raw map[string]any
	if err := json.Unmarshal([]byte(env.Config), &raw); err != nil {
		t.Fatal(err)
	}
	if raw["custom_flag"] != true {
		t.Fatalf("lost unrelated config key: %v", raw)
	}
	got := env.MaintenanceConfig()
	if !got.Enabled || got.Headline != "Upgrading database" || got.RetryAfterSeconds != 600 || got.BypassToken != "secret-token-123" {
		t.Fatalf("unexpected round-trip: %+v", got)
	}
	wantCIDRs := []string{"10.0.0.0/24", "192.168.1.10", "2001:db8::1"}
	if strings.Join(got.BypassCIDRs, ",") != strings.Join(wantCIDRs, ",") {
		t.Fatalf("bypass cidrs = %v, want %v", got.BypassCIDRs, wantCIDRs)
	}
	if len(got.ParseBypassPrefixes()) != 3 {
		t.Fatalf("expected 3 parsed prefixes, got %d", len(got.ParseBypassPrefixes()))
	}

	// Reject invalid inputs.
	for _, bad := range []MaintenanceConfig{
		{Headline: strings.Repeat("a", MaxMaintenanceHeadlineLen+1)},
		{Headline: "bad\nline"},
		{Message: "bad\x00null"},
		{RetryAfterSeconds: -1},
		{RetryAfterSeconds: MaxMaintenanceRetryAfter + 1},
		{BypassCIDRs: []string{"not-an-ip"}},
		{BypassCIDRs: []string{"10.0.0.0/99"}},
		{BypassToken: "has space"},
	} {
		if _, err := bad.Validate(); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}
}
