package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"strconv"

	"github.com/sammwyy/startship/internal/config"
)

const setupPoliciesAppliedKey = "setup_policies_applied"

// applySetupPolicies applies platform policies that `startship setup` wrote
// before the daemon first started. Each file is applied once (tracked by its
// hash) so a file that cannot be removed never overrides later changes.
func (a *Server) applySetupPolicies(configPath string) error {
	path := config.SetupPoliciesPath(configPath)
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("setup policies %s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	digest := hex.EncodeToString(sum[:])
	var applied string
	_ = a.store.DB.QueryRow("SELECT value FROM settings WHERE key=?", setupPoliciesAppliedKey).Scan(&applied)
	if applied != digest {
		next := a.platformPolicies()
		if err := json.Unmarshal(b, &next); err != nil {
			return fmt.Errorf("setup policies %s: %w", path, err)
		}
		if err := a.savePlatformPolicies(next); err != nil {
			return err
		}
		if _, err := a.store.DB.Exec("INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", setupPoliciesAppliedKey, digest); err != nil {
			return err
		}
		a.audit(context.Background(), "", "system.policies", "platform policies", scopePlatform, "", map[string]string{
			"source":                   "startship setup",
			"git_allow_local":          strconv.FormatBool(next.GitSource.AllowLocal),
			"git_allow_private":        strconv.FormatBool(next.GitSource.AllowPrivateNetwork),
			"require_dns_verification": strconv.FormatBool(next.Domains.RequireDNSVerification),
			"restrict_project_domains": strconv.FormatBool(next.Domains.RestrictProjectDomains),
			"admin_bypass":             strconv.FormatBool(next.Domains.AdminBypass),
		})
		log.Printf("Applied platform policies from %s", path)
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		log.Printf("Could not remove %s: %v", path, err)
	}
	return nil
}
