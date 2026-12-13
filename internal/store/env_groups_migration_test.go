package store

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEnvGroupsV7MigrationBackupAndRollback(t *testing.T) {
	for _, failMigration := range []bool{false, true} {
		name := "success"
		if failMigration {
			name = "rollback"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "startship.db")
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Tx(func(tx *Tx) error {
				_, env := saveProjectEnv(t, tx)
				return tx.ReplaceEnvironmentInputs(env.ID, map[string]map[string]string{
					"runtime": {"KEEP_ME": "existing"},
				})
			}); err != nil {
				t.Fatal(err)
			}
			_, err = s.DB.Exec(`DROP TRIGGER environment_group_unlink_on_move;
				DROP TABLE deployment_env_group_values;
				DROP TABLE environment_env_groups;
				DROP TABLE environment_copied_env_values;
				DROP TABLE workspace_env_group_values;
				DROP TABLE workspace_env_groups;
				UPDATE settings SET value='7' WHERE key='schema_version'`)
			if err != nil {
				t.Fatal(err)
			}
			if failMigration {
				if _, err := s.DB.Exec("CREATE TABLE environment_env_groups(bad_column TEXT)"); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.DB.Close(); err != nil {
				t.Fatal(err)
			}
			s, err = Open(path)
			if failMigration {
				if err == nil || !strings.Contains(err.Error(), "apply v8 schema") {
					t.Fatalf("expected migration failure, got %v", err)
				}
				db, err := sql.Open("sqlite", path)
				if err != nil {
					t.Fatal(err)
				}
				defer db.Close()
				assertGroupMigrationState(t, db, "7", false)
			} else {
				if err != nil {
					t.Fatal(err)
				}
				assertGroupMigrationState(t, s.DB, schemaVersion, true)
				s.DB.Close()
				s, err := Open(path)
				if err != nil {
					t.Fatal(err)
				}
				s.DB.Close()
			}
			backups, err := filepath.Glob(path + ".pre-v" + schemaVersion + "-*.bak")
			if err != nil || len(backups) != 1 {
				t.Fatalf("wanted one v7 backup, found %v (%v)", backups, err)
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
			assertGroupMigrationState(t, backup, "7", false)
		})
	}
}

func assertGroupMigrationState(t *testing.T, db *sql.DB, version string, hasGroups bool) {
	t.Helper()
	var actual, value string
	if err := db.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&actual); err != nil || actual != version {
		t.Fatalf("schema version = %q, want %q (%v)", actual, version, err)
	}
	if err := db.QueryRow("SELECT value FROM environment_inputs WHERE environment_id='production' AND name='KEEP_ME'").Scan(&value); err != nil || value != "existing" {
		t.Fatalf("existing env value = %q (%v)", value, err)
	}
	if exists, err := tableExists(db, "workspace_env_groups"); err != nil || exists != hasGroups {
		t.Fatalf("workspace_env_groups table exists = %t, want %t (%v)", exists, hasGroups, err)
	}
}
