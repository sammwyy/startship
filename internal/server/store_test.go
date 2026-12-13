package server

import (
	"sync"
	"testing"

	"github.com/sammwyy/startship/internal/store"
)

var testDatabaseURLs sync.Map

// testDatabase creates an empty PostgreSQL database that is dropped when the test ends.
func testDatabase(t testing.TB) string {
	t.Helper()
	dsn, drop, err := store.CreateTestDatabase()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	return dsn
}

func openStore(dsn string) (*Store, error) {
	s, err := store.Open(dsn, "")
	if err == nil {
		testDatabaseURLs.Store(s, dsn)
	}
	return s, err
}

// storeDatabaseURL returns the database URL a test store was opened with.
func storeDatabaseURL(t testing.TB, s *Store) string {
	t.Helper()
	dsn, ok := testDatabaseURLs.Load(s)
	if !ok {
		t.Fatal("store was not opened by openStore")
	}
	return dsn.(string)
}

// failAuditTrigger returns SQL that makes audit inserts for matching actions fail.
func failAuditTrigger(action string) string {
	return `CREATE FUNCTION fail_audit() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN RAISE EXCEPTION 'audit unavailable'; END $$;
CREATE TRIGGER fail_audit BEFORE INSERT ON audit_log FOR EACH ROW
WHEN (NEW.action LIKE '` + action + `') EXECUTE FUNCTION fail_audit();`
}
