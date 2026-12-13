package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
)

// TestDatabaseEnv names the PostgreSQL server URL tests create their
// throwaway databases on. The role needs the CREATEDB privilege.
const TestDatabaseEnv = "STARTSHIP_TEST_DATABASE_URL"

const defaultTestDatabaseURL = "postgres://postgres:postgres@127.0.0.1:5432/postgres?sslmode=disable"

var testTemplate struct {
	sync.Once
	name string
	err  error
}

// CreateTestDatabase creates an empty Startship database for tests, cloned
// from a schema template, and returns its URL and a function that drops it.
func CreateTestDatabase() (string, func(), error) {
	server := os.Getenv(TestDatabaseEnv)
	if server == "" {
		server = defaultTestDatabaseURL
	}
	admin, err := openAdmin(server)
	if err != nil {
		return "", nil, err
	}
	defer admin.Close()
	testTemplate.Do(func() { testTemplate.name, testTemplate.err = ensureTestTemplate(admin, server) })
	if testTemplate.err != nil {
		return "", nil, testTemplate.err
	}
	name := "startship_test_" + RandomID()[:16]
	for attempt := 0; ; attempt++ {
		_, err = admin.Exec("CREATE DATABASE " + name + " TEMPLATE " + testTemplate.name)
		var pgErr *pgconn.PgError
		if err == nil || attempt == 50 || !errors.As(err, &pgErr) || pgErr.Code != "55006" {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		return "", nil, fmt.Errorf("create test database: %w", err)
	}
	dsn, err := withDatabase(server, name)
	if err != nil {
		return "", nil, err
	}
	drop := func() {
		if db, err := openAdmin(server); err == nil {
			db.Exec("DROP DATABASE IF EXISTS " + name + " WITH (FORCE)")
			db.Close()
		}
	}
	return dsn, drop, nil
}

func ensureTestTemplate(admin *sql.DB, server string) (string, error) {
	sum := sha256.Sum256([]byte(schemaVersion + schema))
	name := "startship_template_" + hex.EncodeToString(sum[:6])
	conn, err := admin.Conn(context.Background())
	if err != nil {
		return "", err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(context.Background(), "SELECT pg_advisory_lock(?)", int64(schemaLock+1)); err != nil {
		return "", err
	}
	defer conn.ExecContext(context.Background(), "SELECT pg_advisory_unlock(?)", int64(schemaLock+1))
	var exists bool
	if err := conn.QueryRowContext(context.Background(), "SELECT EXISTS(SELECT 1 FROM pg_database WHERE datname=?)", name).Scan(&exists); err != nil {
		return "", err
	}
	if exists {
		return name, nil
	}
	building := name + "_build"
	conn.ExecContext(context.Background(), "DROP DATABASE IF EXISTS "+building+" WITH (FORCE)")
	if _, err := conn.ExecContext(context.Background(), "CREATE DATABASE "+building); err != nil {
		return "", fmt.Errorf("create test template: %w", err)
	}
	dsn, err := withDatabase(server, building)
	if err != nil {
		return "", err
	}
	s, err := Open(dsn, "")
	if err != nil {
		return "", err
	}
	s.DB.Close()
	if _, err := conn.ExecContext(context.Background(), "ALTER DATABASE "+building+" RENAME TO "+name); err != nil {
		return "", err
	}
	return name, nil
}

func openAdmin(server string) (*sql.DB, error) {
	cfg, err := pgx.ParseConfig(server)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", TestDatabaseEnv, err)
	}
	db := sql.OpenDB(pgConnector{stdlib.GetConnector(*cfg)})
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("tests need PostgreSQL (set %s, e.g. docker run -d -p 127.0.0.1:5432:5432 -e POSTGRES_PASSWORD=postgres postgres:17-alpine): %w", TestDatabaseEnv, err)
	}
	return db, nil
}

func withDatabase(server, name string) (string, error) {
	if !strings.Contains(server, "://") {
		return server + " dbname=" + name, nil
	}
	u, err := url.Parse(server)
	if err != nil {
		return "", err
	}
	u.Path = "/" + name
	return u.String(), nil
}
