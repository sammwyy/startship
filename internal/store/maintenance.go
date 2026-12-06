package store

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
)

const (
	MaxMaintenanceHeadlineLen  = 120
	MaxMaintenanceMessageLen   = 1000
	MaxMaintenanceETALen       = 120
	MaxMaintenanceRetryAfter   = 604800 // 7 days
	MaxMaintenanceBypassCIDRs  = 64
	MaxMaintenanceBypassToken  = 128
	DefaultMaintenanceHeadline = "Scheduled maintenance"
	DefaultMaintenanceMessage  = "We are performing scheduled maintenance and will be back shortly."
)

// MaintenanceConfig holds opt-in per-environment maintenance mode settings
// stored inside environments.config JSON for full backward compatibility with
// existing startship.db databases.
type MaintenanceConfig struct {
	Enabled           bool     `json:"enabled"`
	Headline          string   `json:"headline,omitempty"`
	Message           string   `json:"message,omitempty"`
	RetryAfterSeconds int      `json:"retry_after_seconds,omitempty"`
	ETA               string   `json:"eta,omitempty"`
	BypassCIDRs       []string `json:"bypass_cidrs,omitempty"`
	BypassToken       string   `json:"bypass_token,omitempty"`
	PauseCron         bool     `json:"pause_cron,omitempty"`
	StopContainers    bool     `json:"stop_containers,omitempty"`
	UpdatedAt         int64    `json:"updated_at,omitempty"`
}

// PausesCron reports whether scheduled jobs must be skipped right now.
func (m MaintenanceConfig) PausesCron() bool { return m.Enabled && m.PauseCron }

// StopsContainers reports whether the environment's containers must be stopped right now.
func (m MaintenanceConfig) StopsContainers() bool { return m.Enabled && m.StopContainers }

func hasControlChars(s string, allowNewline bool) bool {
	for _, r := range s {
		if allowNewline && (r == '\n' || r == '\r' || r == '\t') {
			continue
		}
		if r < 32 || r == 127 {
			return true
		}
	}
	return false
}

// Validate normalizes and validates a MaintenanceConfig.
func (m MaintenanceConfig) Validate() (MaintenanceConfig, error) {
	out := MaintenanceConfig{
		Enabled:           m.Enabled,
		Headline:          strings.TrimSpace(m.Headline),
		Message:           strings.TrimSpace(m.Message),
		RetryAfterSeconds: m.RetryAfterSeconds,
		ETA:               strings.TrimSpace(m.ETA),
		BypassToken:       strings.TrimSpace(m.BypassToken),
		PauseCron:         m.PauseCron,
		StopContainers:    m.StopContainers,
		UpdatedAt:         m.UpdatedAt,
	}
	if len(out.Headline) > MaxMaintenanceHeadlineLen || hasControlChars(out.Headline, false) {
		return MaintenanceConfig{}, fmt.Errorf("maintenance headline must be at most %d characters with no control characters", MaxMaintenanceHeadlineLen)
	}
	if len(out.Message) > MaxMaintenanceMessageLen || hasControlChars(out.Message, true) {
		return MaintenanceConfig{}, fmt.Errorf("maintenance message must be at most %d characters", MaxMaintenanceMessageLen)
	}
	if out.RetryAfterSeconds < 0 || out.RetryAfterSeconds > MaxMaintenanceRetryAfter {
		return MaintenanceConfig{}, fmt.Errorf("retry_after_seconds must be between 0 and %d", MaxMaintenanceRetryAfter)
	}
	if len(out.ETA) > MaxMaintenanceETALen || hasControlChars(out.ETA, false) {
		return MaintenanceConfig{}, fmt.Errorf("maintenance ETA must be at most %d characters with no control characters", MaxMaintenanceETALen)
	}
	if len(out.BypassToken) > MaxMaintenanceBypassToken {
		return MaintenanceConfig{}, fmt.Errorf("bypass token must be at most %d characters", MaxMaintenanceBypassToken)
	}
	for _, r := range out.BypassToken {
		if r <= 32 || r >= 127 {
			return MaintenanceConfig{}, fmt.Errorf("bypass token must contain only printable non-whitespace ASCII characters")
		}
	}
	if len(m.BypassCIDRs) > 0 {
		seen := make(map[string]struct{}, len(m.BypassCIDRs))
		out.BypassCIDRs = make([]string, 0, len(m.BypassCIDRs))
		for _, raw := range m.BypassCIDRs {
			entry := strings.TrimSpace(raw)
			if entry == "" {
				continue
			}
			var canonical string
			if strings.Contains(entry, "/") {
				p, err := netip.ParsePrefix(entry)
				if err != nil {
					return MaintenanceConfig{}, fmt.Errorf("invalid bypass CIDR %q", entry)
				}
				canonical = p.Masked().String()
			} else {
				addr, err := netip.ParseAddr(entry)
				if err != nil {
					return MaintenanceConfig{}, fmt.Errorf("invalid bypass IP %q", entry)
				}
				canonical = addr.Unmap().String()
			}
			if _, ok := seen[canonical]; ok {
				continue
			}
			seen[canonical] = struct{}{}
			out.BypassCIDRs = append(out.BypassCIDRs, canonical)
			if len(out.BypassCIDRs) > MaxMaintenanceBypassCIDRs {
				return MaintenanceConfig{}, fmt.Errorf("at most %d bypass IPs or CIDRs are allowed", MaxMaintenanceBypassCIDRs)
			}
		}
	}
	return out, nil
}

// ParseBypassPrefixes parses the normalized IP/CIDR list into netip.Prefix entries.
func (m MaintenanceConfig) ParseBypassPrefixes() []netip.Prefix {
	if len(m.BypassCIDRs) == 0 {
		return nil
	}
	prefixes := make([]netip.Prefix, 0, len(m.BypassCIDRs))
	for _, entry := range m.BypassCIDRs {
		if strings.Contains(entry, "/") {
			if p, err := netip.ParsePrefix(entry); err == nil {
				prefixes = append(prefixes, p.Masked())
			}
		} else if addr, err := netip.ParseAddr(entry); err == nil {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes
}

// MaintenanceConfig reads the maintenance configuration from Environment.Config.
func (e Environment) MaintenanceConfig() MaintenanceConfig {
	if e.Config == "" || e.Config == "{}" {
		return MaintenanceConfig{}
	}
	var envelope struct {
		Maintenance MaintenanceConfig `json:"maintenance"`
	}
	if err := json.Unmarshal([]byte(e.Config), &envelope); err != nil {
		return MaintenanceConfig{}
	}
	return envelope.Maintenance
}

// SetMaintenanceConfig writes the validated maintenance configuration into
// Environment.Config while preserving any other keys in the JSON object.
func (e *Environment) SetMaintenanceConfig(m MaintenanceConfig) error {
	clean, err := m.Validate()
	if err != nil {
		return err
	}
	obj := map[string]json.RawMessage{}
	if e.Config != "" && e.Config != "{}" {
		if err := json.Unmarshal([]byte(e.Config), &obj); err != nil {
			obj = map[string]json.RawMessage{}
		}
	}
	encoded, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	obj["maintenance"] = encoded
	raw, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	e.Config = string(raw)
	return nil
}

// ActiveEnvironments returns all non-archived persistent environments across all projects.
func (s *Store) ActiveEnvironments() ([]Environment, error) {
	rows, err := s.DB.Query("SELECT " + environmentColumns + " FROM environments WHERE kind='persistent' AND state!='archived'")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, readEnvironment)
}
