package server

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sammwyy/startship/internal/config"
)

func TestApplySetupPolicies(t *testing.T) {
	a := testServer(t)
	cfg := filepath.Join(t.TempDir(), "startship.toml")
	if err := a.applySetupPolicies(cfg); err != nil {
		t.Fatalf("no file: %v", err)
	}
	path := config.SetupPoliciesPath(cfg)
	body := []byte(`{"git_source":{"allow_local":true},"domains":{"admin_bypass":true,"restrict_project_domains":false}}`)
	if err := os.WriteFile(path, body, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := a.applySetupPolicies(cfg); err != nil {
		t.Fatal(err)
	}
	p := a.platformPolicies()
	if !p.GitSource.AllowLocal || p.GitSource.AllowPrivateNetwork || !p.Domains.AdminBypass || p.Domains.RestrictProjectDomains || p.Domains.RequireDNSVerification {
		t.Fatalf("policies = %+v", p)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file must be removed after applying: %v", err)
	}
	// An already-applied file that could not be removed must not override later changes.
	p.GitSource.AllowLocal = false
	if err := a.savePlatformPolicies(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := a.applySetupPolicies(cfg); err != nil {
		t.Fatal(err)
	}
	if a.platformPolicies().GitSource.AllowLocal {
		t.Fatal("re-applied a setup file that was already applied")
	}
	if err := os.WriteFile(path, []byte("{"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := a.applySetupPolicies(cfg); err == nil {
		t.Fatal("invalid JSON must fail")
	}
}
