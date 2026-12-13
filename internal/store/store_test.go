package store

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestOpenCreatesSchemaIdempotently(t *testing.T) {
	dsn := testDSN(t)
	for range 2 {
		s, err := Open(dsn, "")
		if err != nil {
			t.Fatal(err)
		}
		var tables int
		if err = s.DB.QueryRow("SELECT count(*) FROM pg_tables WHERE schemaname=current_schema() AND tablename IN ('records','users','sessions','access_tokens','audit_log','network_rules')").Scan(&tables); err != nil || tables != 6 {
			t.Fatal(tables, err)
		}
		var local int
		if err = s.DB.QueryRow("SELECT count(*) FROM nodes WHERE id='local'").Scan(&local); err != nil || local != 1 {
			t.Fatal("local node seed", local, err)
		}
		s.DB.Close()
	}
}

func TestOpenAddsCanaryTableToExistingDatabase(t *testing.T) {
	path := testDSN(t)
	s, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	project := Record{ID: "existing-project", Kind: "projects", Name: "Existing project"}
	if err := s.Save(project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE environment_canaries"); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	if got, err := s.Get(project.ID); err != nil || got.Name != project.Name {
		t.Fatalf("existing project: %+v, %v", got, err)
	}
	var count int
	if err := s.DB.QueryRow("SELECT count(*) FROM environment_canaries").Scan(&count); err != nil || count != 0 {
		t.Fatalf("canary table: count=%d, %v", count, err)
	}
}

func TestOpenAddsOOMEventsToExistingDatabase(t *testing.T) {
	path := testDSN(t)
	s, err := Open(path, "")
	if err != nil {
		t.Fatal(err)
	}
	project := Record{ID: "existing-project", Kind: "projects", Name: "Existing project"}
	if err := s.Save(project); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("DROP TABLE container_oom_events"); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	if s, err = Open(path, ""); err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	event := OOMEvent{ProjectID: project.ID, AppID: "app", Container: "c", ExitCode: 137, FinishedAt: "2026-12-10T05:00:00Z", DetectedAt: 1}
	for i, want := range []bool{true, false} {
		if inserted, err := s.RecordOOMEvent(event); err != nil || inserted != want {
			t.Fatalf("insert %d: %v, %v", i, inserted, err)
		}
	}
	if inserted, err := s.RecordOOMEvent(OOMEvent{ProjectID: "missing", AppID: "app", Container: "c", FinishedAt: "x"}); err != nil || inserted {
		t.Fatalf("event for missing project: %v, %v", inserted, err)
	}
	if events, err := s.OOMEvents(project.ID, 10); err != nil || len(events) != 1 || events[0].EnvironmentID != "" {
		t.Fatalf("events = %+v, %v", events, err)
	}
	if err := s.Delete(project); err != nil {
		t.Fatal(err)
	}
	if events, err := s.OOMEvents(project.ID, 10); err != nil || len(events) != 0 {
		t.Fatalf("events after project delete = %+v, %v", events, err)
	}
}

func TestOpenRejectsIncompatibleSchemaVersion(t *testing.T) {
	dsn := testDSN(t)
	s, err := Open(dsn, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE settings SET value='old' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()
	if s, err := Open(dsn, ""); err == nil || !strings.Contains(err.Error(), "incompatible Startship database schema") {
		if s != nil {
			s.DB.Close()
		}
		t.Fatalf("incompatible database: %v", err)
	}
}

func TestOpenReadsPasswordFile(t *testing.T) {
	file := filepath.Join(t.TempDir(), "password")
	if err := os.WriteFile(file, []byte("wrong-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err := Open(testDSN(t), file); err == nil {
		s.DB.Close()
		t.Fatal("password file was ignored")
	}
}

func TestTxRecordNotificationsAfterCommit(t *testing.T) {
	s := testStore(t)
	old := Record{ID: "old", Kind: "projects", Owner: "owner"}
	added := Record{ID: "new", Kind: "projects", Owner: "owner"}
	if err := s.Save(old); err != nil {
		t.Fatal(err)
	}
	var changes []recordChange
	s.OnChange = func(r Record, deleted bool) {
		_, err := s.Get(r.ID)
		if (!deleted && err != nil) || (deleted && !errors.Is(err, sql.ErrNoRows)) {
			t.Errorf("notification saw uncommitted state: %s deleted=%v err=%v", r.ID, deleted, err)
		}
		changes = append(changes, recordChange{record: r, deleted: deleted})
	}
	update := func(tx *Tx) error {
		if err := tx.Save(added); err != nil {
			return err
		}
		if got, err := tx.Get(added.ID); err != nil || got.ID != added.ID {
			t.Fatalf("transaction Get: %+v, %v", got, err)
		}
		if err := tx.Delete(old); err != nil {
			return err
		}
		if got, err := tx.List("projects", "owner"); err != nil || len(got) != 1 || got[0].ID != added.ID {
			t.Fatalf("transaction List: %+v, %v", got, err)
		}
		if got, err := tx.List("projects", "other"); err != nil || len(got) != 0 {
			t.Fatalf("empty transaction List: %+v, %v", got, err)
		}
		if len(changes) != 0 {
			t.Fatal("notified before commit")
		}
		return nil
	}
	rollback := errors.New("rollback")
	if err := s.Tx(func(tx *Tx) error {
		if err := update(tx); err != nil {
			return err
		}
		return rollback
	}); !errors.Is(err, rollback) || len(changes) != 0 {
		t.Fatalf("rollback: err=%v changes=%v", err, changes)
	}
	if _, err := s.Get(old.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(added.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("rolled-back save: %v", err)
	}
	if err := s.Tx(update); err != nil {
		t.Fatal(err)
	}
	want := []recordChange{{record: added}, {record: old, deleted: true}}
	if !reflect.DeepEqual(changes, want) {
		t.Fatalf("changes = %+v, want %+v", changes, want)
	}
}

func testDSN(t testing.TB) string {
	t.Helper()
	dsn, drop, err := CreateTestDatabase()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	return dsn
}

func testStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(testDSN(t), "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.DB.Close() })
	return s
}
