package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/sammwyy/startship/internal/pipeline"
	_ "modernc.org/sqlite"
	"net/url"
	"path/filepath"
	"sync"
	"time"
)

type GitHubSource struct {
	IntegrationID string `json:"integration_id"`
	RepositoryID  int64  `json:"repository_id"`
	Repository    string `json:"repository"`
}

type WebhookFilters struct {
	Branches     []string  `json:"branches,omitempty"`
	IncludePaths []string  `json:"include_paths,omitempty"`
	ExcludePaths []string  `json:"exclude_paths,omitempty"`
	SkipMarkers  *[]string `json:"skip_markers,omitempty"`
}

type ProjectIcon struct {
	Type     string `json:"type"`
	Symbol   string `json:"symbol,omitempty"`
	Source   string `json:"source,omitempty"`
	Revision string `json:"revision"`
}

type Record struct {
	BuildBot            *BuildBotConfig      `json:"build_bot,omitempty"`
	BuildResult         *BuildBotResult      `json:"build_result,omitempty"`
	Previews            bool                 `json:"previews"`
	PreviewNamespace    string               `json:"preview_namespace,omitempty"`
	PreviewID           string               `json:"preview_id,omitempty"`
	EnvironmentID       string               `json:"environment_id,omitempty"`
	BuildEnv            map[string]string    `json:"build_env,omitempty"`
	EnvironmentLimits   EnvironmentLimits    `json:"environment_limits,omitempty"`
	ComposeConfig       json.RawMessage      `json:"compose_config,omitempty"`
	EnvironmentTarget   string               `json:"environment_target,omitempty"`
	EnvironmentSecrets  map[string]string    `json:"environment_secrets,omitempty"`
	EnvironmentBindings []EnvironmentBinding `json:"environment_bindings,omitempty"`
	HostSlug            string               `json:"host_slug,omitempty"`
	Addresses           []string             `json:"addresses,omitempty"`
	ID                  string               `json:"id"`
	Kind                string               `json:"-"`
	Owner               string               `json:"-"`
	Parent              string               `json:"-"`
	Name                string               `json:"name,omitempty"`
	WorkspaceID         string               `json:"workspace_id,omitempty"`
	ProjectID           string               `json:"project_id,omitempty"`
	ProjectIcon         *ProjectIcon         `json:"project_icon,omitempty"`
	AppID               string               `json:"app_id,omitempty"`
	ContainerID         string               `json:"container_id,omitempty"`
	ReleaseID           string               `json:"release_id,omitempty"`
	ContainerReleases   []string             `json:"container_releases,omitempty"`
	GitURL              string               `json:"git_url,omitempty"`
	GitToken            string               `json:"git_token,omitempty"`
	GitHub              *GitHubSource        `json:"github,omitempty"`
	SourceArchiveID     string               `json:"source_archive_id,omitempty"`
	SourceArchive       string               `json:"source_archive,omitempty"`
	WebhookFilters      *WebhookFilters      `json:"webhook_filters,omitempty"`
	Branch              string               `json:"branch,omitempty"`
	RootDir             string               `json:"root_dir,omitempty"`
	BuildType           string               `json:"build_type,omitempty"`
	Pipeline            *pipeline.Pipeline   `json:"pipeline,omitempty"`
	Port                int                  `json:"port,omitempty"`
	Env                 map[string]string    `json:"env,omitempty"`
	TestCommand         string               `json:"test_command,omitempty"`
	AutoDeploy          bool                 `json:"auto_deploy"`
	WebhookSecret       string               `json:"webhook_secret,omitempty"`
	Active              string               `json:"active_deployment,omitempty"`
	SleepAfter          int                  `json:"sleep_after,omitempty"`
	Sleeping            bool                 `json:"sleeping,omitempty"`
	MaintenanceStopped  bool                 `json:"maintenance_stopped,omitempty"`
	UptimeMonitoring    bool                 `json:"uptime_monitoring,omitempty"`
	UptimeSince         int64                `json:"uptime_since,omitempty"`
	ResourcesUpdated    *time.Time           `json:"resources_updated,omitempty"`
	Host                string               `json:"host,omitempty"`
	PathPrefix          string               `json:"path_prefix,omitempty"`
	StripPrefix         bool                 `json:"strip_prefix"`
	CertificateID       string               `json:"certificate_id,omitempty"`
	ForceHTTPS          bool                 `json:"force_https"`
	Status              string               `json:"status,omitempty"`
	Commit              string               `json:"commit,omitempty"`
	Log                 string               `json:"log,omitempty"`
	LogStart            int                  `json:"log_start,omitempty"`
	Image               string               `json:"image,omitempty"`
	Container           string               `json:"container,omitempty"`
	RemoteRuntime       string               `json:"remote_runtime,omitempty"`
	Network             string               `json:"network,omitempty"`
	NoCache             bool                 `json:"no_cache,omitempty"`
	RedeployOf          string               `json:"redeploy_of,omitempty"`
	IP                  string               `json:"ip,omitempty"`
	StaticDir           string               `json:"static_dir,omitempty"`
	Created             time.Time            `json:"created,omitempty"`
	Finished            *time.Time           `json:"finished,omitempty"`
}
type Store struct {
	DB       *sql.DB
	OnChange func(Record, bool)
	sync.Mutex
}

func RandomID() string {
	b := make([]byte, 24)
	if _, e := rand.Read(b); e != nil {
		panic(e)
	}
	return hex.EncodeToString(b)
}
func Open(path string) (*Store, error) {
	dsn := url.URL{Scheme: "file"}
	var dbPath string
	if path == ":memory:" {
		dsn.Opaque = path
	} else {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return nil, err
		}
		dbPath = absolute
		dsn.Path = filepath.ToSlash(absolute)
	}
	dsn.RawQuery = url.Values{"_pragma": {"foreign_keys(1)", "busy_timeout(5000)", "journal_mode(WAL)"}}.Encode()
	db, e := sql.Open("sqlite", dsn.String())
	if e != nil {
		return nil, e
	}
	db.SetMaxOpenConns(1)
	var foreignKeys int
	if e = db.QueryRow("PRAGMA foreign_keys").Scan(&foreignKeys); e != nil || foreignKeys != 1 {
		db.Close()
		if e != nil {
			return nil, fmt.Errorf("verify SQLite foreign keys: %w", e)
		}
		return nil, fmt.Errorf("SQLite foreign keys are not enabled")
	}
	if e = initializeSchema(db, dbPath); e != nil {
		db.Close()
		return nil, e
	}
	return &Store{DB: db}, nil
}

func initializeSchema(db *sql.DB, dbPath string) error {
	var hasRecordsTable, hasSettingsTable bool
	if err := db.QueryRow(`SELECT
		EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='records'),
		EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='settings')`).Scan(&hasRecordsTable, &hasSettingsTable); err != nil {
		return err
	}
	var version string
	if hasSettingsTable {
		err := db.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&version)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
	}

	if version == schemaVersion {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		if err := repairRouteState(tx); err != nil {
			return fmt.Errorf("repair routes: %w", err)
		}
		return tx.Commit()
	}

	hasRecords := false
	if hasRecordsTable {
		var err error
		hasRecords, err = tableHasRows(db, "records")
		if err != nil {
			return err
		}
	}
	legacyDomains, err := hasColumn(db, "workspace_domains", "apex")
	if err != nil {
		return err
	}
	legacyGitHub, err := hasColumn(db, "github_deliveries", "hook_id")
	if err != nil {
		return err
	}
	needsMigration := version != "" || hasRecords || legacyDomains || legacyGitHub

	if !needsMigration {
		tx, err := db.Begin()
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.Exec(schema); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO settings(key,value) VALUES ('schema_version',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", schemaVersion); err != nil {
			return err
		}
		return tx.Commit()
	}

	if !isMigratableSchemaVersion(version) {
		return fmt.Errorf("incompatible Startship database schema (found %q, expected %q); start with a fresh data directory", version, schemaVersion)
	}
	if hasRecordsTable {
		validRecords, err := hasAllColumns(db, "records", "id", "kind", "owner", "parent", "body")
		if err != nil {
			return err
		}
		if !validRecords {
			return fmt.Errorf("incompatible Startship database schema (found %q, expected %q); start with a fresh data directory", version, schemaVersion)
		}
	}

	var backupPath string
	if dbPath != "" {
		backupPath, err = backupDatabase(db, dbPath)
		if err != nil {
			return err
		}
	}

	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if version != "5" && version != "6" && version != "7" && version != "8" {
		if err := migrateToV5(tx); err != nil {
			return fmt.Errorf("migrate Startship database schema from %q to %q: %w", version, schemaVersion, err)
		}
	}
	if version != "6" && version != "7" && version != "8" {
		if err := migrateToV6(tx); err != nil {
			return fmt.Errorf("migrate Startship database schema from %q to %q: %w", version, schemaVersion, err)
		}
	}
	if version != "7" && version != "8" {
		if err := migrateToV7(tx); err != nil {
			return fmt.Errorf("migrate Startship database schema from %q to %q: %w", version, schemaVersion, err)
		}
	}
	if version != "8" {
		if err := migrateToV8(tx); err != nil {
			return fmt.Errorf("migrate Startship database schema from %q to %q: %w", version, schemaVersion, err)
		}
	}
	if err := migrateToV9(tx); err != nil {
		return fmt.Errorf("migrate Startship database schema from %q to %q: %w", version, schemaVersion, err)
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	logMigration(version, backupPath)
	return nil
}
func (s *Store) Save(r Record) error {
	var e error
	if r.Kind == "projects" {
		var tx *sql.Tx
		if tx, e = s.DB.Begin(); e != nil {
			return e
		}
		if e = saveRecord(tx, r); e == nil {
			e = tx.Commit()
		} else {
			tx.Rollback()
		}
	} else {
		e = saveRecord(s.DB, r)
	}
	if e == nil {
		s.Notify(r)
	}
	return e
}
func (s *Store) Notify(records ...Record) {
	if s.OnChange != nil {
		for _, r := range records {
			s.OnChange(r, false)
		}
	}
}
func (s *Store) Delete(r Record) error {
	_, err := s.DB.Exec("DELETE FROM records WHERE id=?", r.ID)
	if err == nil && s.OnChange != nil {
		s.OnChange(r, true)
	}
	return err
}
func (s *Store) Get(id string) (Record, error) {
	return readRecord(s.DB.QueryRow(getRecordSQL, id))
}

const getRecordSQL = "SELECT kind,owner,parent,body FROM records WHERE id=?"
const listRecordsSQL = "SELECT kind,owner,parent,body FROM records WHERE kind=? AND (?='' OR owner=?) ORDER BY rowid"

func saveRecord(db interface {
	Exec(string, ...any) (sql.Result, error)
}, r Record) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if r.Kind == "projects" {
		if _, err = db.Exec("DELETE FROM project_sources WHERE project_id=?", r.ID); err != nil {
			return err
		}
	}
	if _, err = db.Exec("INSERT INTO records VALUES(?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body, parent=excluded.parent", r.ID, r.Kind, r.Owner, r.Parent, string(b)); err != nil || r.Kind != "projects" {
		return err
	}
	return SaveProjectSource(db, r)
}

// SaveProjectSource materializes the project's single source variant so that
// foreign keys bind GitHub sources to an integration of the same workspace.
func SaveProjectSource(db interface {
	Exec(string, ...any) (sql.Result, error)
}, r Record) error {
	const insert = "INSERT INTO project_sources(project_id,workspace_id,kind,integration_id,repository_id,repository_name,git_url,archive_id,default_ref) VALUES(?,?,?,?,?,?,?,?,?)"
	var err error
	switch {
	case r.GitHub != nil:
		_, err = db.Exec(insert, r.ID, r.Parent, "github", r.GitHub.IntegrationID, r.GitHub.RepositoryID, r.GitHub.Repository, nil, nil, r.Branch)
	case r.SourceArchiveID != "":
		_, err = db.Exec(insert, r.ID, r.Parent, "archive", nil, nil, nil, nil, r.SourceArchiveID, nil)
	case r.GitURL != "":
		_, err = db.Exec(insert, r.ID, r.Parent, "git", nil, nil, nil, r.GitURL, nil, r.Branch)
	}
	return err
}

type scanner interface{ Scan(...any) error }

func readRecord(row scanner) (Record, error) {
	var r Record
	var b string
	e := row.Scan(&r.Kind, &r.Owner, &r.Parent, &b)
	if e != nil {
		return r, e
	}
	e = json.Unmarshal([]byte(b), &r)
	return r, e
}
func (s *Store) List(kind, owner string) []Record {
	rows, e := s.DB.Query(listRecordsSQL, kind, owner, owner)
	if e != nil {
		return nil
	}
	defer rows.Close()
	out := []Record{}
	for rows.Next() {
		if r, err := readRecord(rows); err == nil {
			out = append(out, r)
		}
	}
	return out
}
func (s *Store) Update(id string, f func(*Record)) error {
	s.Lock()
	defer s.Unlock()
	r, e := s.Get(id)
	if e != nil {
		return e
	}
	f(&r)
	return s.Save(r)
}
