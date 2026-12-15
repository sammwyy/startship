package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/sammwyy/startship/internal/pipeline"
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
	DeploymentTimings       []DeploymentStageTiming `json:"deployment_timings,omitempty"`
	DeploymentTimingProfile string                  `json:"deployment_timing_profile,omitempty"`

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

// Open connects to the PostgreSQL database described by dsn (a postgres://
// URL or key=value connection string) and creates or verifies its schema.
// A non-empty passwordFile supplies the password so it stays out of the
// environment and process arguments.
func Open(dsn, passwordFile string) (*Store, error) {
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database URL: %w", err)
	}
	if passwordFile != "" {
		b, err := os.ReadFile(passwordFile)
		if err != nil {
			return nil, fmt.Errorf("read database password: %w", err)
		}
		cfg.Password = strings.TrimRight(string(b), "\r\n")
	}
	db := sql.OpenDB(pgConnector{stdlib.GetConnector(*cfg)})
	db.SetMaxOpenConns(1)
	db.SetConnMaxIdleTime(5 * time.Minute)
	if err = initializeSchema(db); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{DB: db}, nil
}

// schemaLock serializes schema initialization between daemons sharing a database.
const schemaLock = 0x5374617274736870

func initializeSchema(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return fmt.Errorf("connect to PostgreSQL: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("SET LOCAL client_min_messages=warning"); err != nil {
		return err
	}
	if _, err := tx.Exec("SELECT pg_advisory_xact_lock(?)", int64(schemaLock)); err != nil {
		return err
	}
	var hasSettings bool
	if err := tx.QueryRow("SELECT to_regclass('settings') IS NOT NULL").Scan(&hasSettings); err != nil {
		return err
	}
	if hasSettings {
		var version string
		err := tx.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&version)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if version != "" && version != schemaVersion {
			return fmt.Errorf("incompatible Startship database schema (found %q, expected %q); use an empty database", version, schemaVersion)
		}
	}
	if _, err := tx.Exec(schema); err != nil {
		return fmt.Errorf("create Startship database schema: %w", err)
	}
	if err := seed(tx); err != nil {
		return fmt.Errorf("seed Startship database: %w", err)
	}
	return tx.Commit()
}

// seed inserts the rows every installation starts with.
func seed(tx *sql.Tx) error {
	if _, err := tx.Exec("INSERT INTO settings(key,value) VALUES ('schema_version',?) ON CONFLICT(key) DO NOTHING", schemaVersion); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO nodes(id,name,kind,state) VALUES('local','Local host','local','ready') ON CONFLICT DO NOTHING`)
	return err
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
const listRecordsSQL = "SELECT kind,owner,parent,body FROM records WHERE kind=? AND (?='' OR owner=?) ORDER BY seq"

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
