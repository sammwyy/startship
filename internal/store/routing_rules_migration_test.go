package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRoutingRulesV8MigrationBackupAndRollback(t *testing.T) {
	for _, name := range []string{"success", "rollback"} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "startship.db")
			db, err := sql.Open("sqlite", path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(v8Schema + "INSERT INTO settings VALUES ('schema_version','8')"); err != nil {
				t.Fatal(err)
			}
			var env Environment
			if err := (&Store{DB: db}).Tx(func(tx *Tx) error {
				_, env = saveProjectEnv(t, tx)
				return tx.ReplaceEnvironmentInputs(env.ID, map[string]map[string]string{"runtime": {"KEEP_ME": "existing"}})
			}); err != nil {
				t.Fatal(err)
			}
			if name == "rollback" {
				if _, err := db.Exec(`CREATE TRIGGER reject_version BEFORE UPDATE ON settings
					WHEN NEW.key='schema_version' BEGIN SELECT RAISE(ABORT,'version write blocked'); END`); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if name == "success" {
				if err != nil {
					t.Fatal(err)
				}
				defer s.DB.Close()
				assertRoutingMigrationState(t, s.DB, schemaVersion, true)
				if err := s.Tx(func(tx *Tx) error {
					rules, err := tx.EnvironmentRoutingRules(env.ID)
					if err != nil || rules != "[]" {
						t.Fatalf("unconfigured rules: %s (%v)", rules, err)
					}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			} else {
				if err == nil || !strings.Contains(err.Error(), "version write blocked") {
					t.Fatalf("expected failed schema version write, got %v", err)
				}
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				assertRoutingMigrationState(t, db, "8", false)
			}
			backups, err := filepath.Glob(path + ".pre-v" + schemaVersion + "-*.bak")
			if err != nil || len(backups) != 1 {
				t.Fatalf("wanted one backup: %v (%v)", backups, err)
			}
			info, err := os.Stat(backups[0])
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatalf("backup is not private: %v (%v)", info, err)
			}
			backup, err := sql.Open("sqlite", backups[0])
			if err != nil {
				t.Fatal(err)
			}
			defer backup.Close()
			assertRoutingMigrationState(t, backup, "8", false)
		})
	}
}

func assertRoutingMigrationState(t *testing.T, db *sql.DB, version string, hasRules bool) {
	t.Helper()
	var actual, value string
	if err := db.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&actual); err != nil || actual != version {
		t.Fatalf("schema version = %q, want %q (%v)", actual, version, err)
	}
	if err := db.QueryRow("SELECT value FROM environment_inputs WHERE environment_id='production' AND name='KEEP_ME'").Scan(&value); err != nil || value != "existing" {
		t.Fatalf("existing environment input = %q (%v)", value, err)
	}
	if exists, err := tableExists(db, "environment_routing_rules"); err != nil || exists != hasRules {
		t.Fatalf("routing rules table exists = %t, want %t (%v)", exists, hasRules, err)
	}
}
