package store

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
)

func TestAddProtectionToExistingV5Database(t *testing.T) {
	file := filepath.Join(t.TempDir(), "startship.db")
	legacy, err := sql.Open("sqlite", file)
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(schema, "CREATE TABLE IF NOT EXISTS deployment_protection")
	end := strings.Index(schema, "CREATE TABLE IF NOT EXISTS environment_denies")
	if _, err := legacy.Exec(schema[:start] + schema[end:]); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`INSERT INTO settings(key,value) VALUES('schema_version','5');
		INSERT INTO records(id,kind,owner,parent,body) VALUES
		('workspace','workspaces','owner','','{"name":"Team"}'),('project','projects','owner','workspace','{"name":"Site"}');
		INSERT INTO environments(id,project_id,workspace_id,name,kind,ref_kind,state,created_at)
		VALUES('stage','project','workspace','Staging','persistent','default','enabled',42);`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}
	db, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer db.DB.Close()
	var name string
	if err := db.DB.QueryRow("SELECT name FROM environments WHERE id='stage'").Scan(&name); err != nil || name != "Staging" {
		t.Fatalf("existing environment not preserved: %q, %v", name, err)
	}
	cfg, err := ReadProtection(db.DB, "project", "stage")
	if err != nil || cfg.Mode != "off" {
		t.Fatalf("existing protection default: %+v, %v", cfg, err)
	}
	if err := db.Tx(func(tx *Tx) error {
		if err := tx.SetProtection("project", "", Protection{Mode: "login"}); err != nil {
			return err
		}
		if err := tx.SetProtection("project", "stage", Protection{Mode: "password"}); err != nil {
			return err
		}
		return tx.SetProtection("project", "stage", Protection{Mode: "off", Version: "replaced"})
	}); err != nil {
		t.Fatal(err)
	}
	cfg, err = ReadProtection(db.DB, "project", "stage")
	if err != nil || cfg.Mode != "off" || cfg.Version != "replaced" {
		t.Fatalf("updated environment policy: %+v, %v", cfg, err)
	}
	cfg, err = ReadProtection(db.DB, "project", "")
	if err != nil || cfg.Mode != "login" {
		t.Fatalf("separate preview policy: %+v, %v", cfg, err)
	}
}
