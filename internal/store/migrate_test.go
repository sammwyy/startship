package store

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// v0180Schema is the exact database schema shipped in Startship v0.18.0 (schema_version="").
const v0180Schema = `
CREATE TABLE IF NOT EXISTS records(id TEXT PRIMARY KEY, kind TEXT NOT NULL, owner TEXT NOT NULL, parent TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS users(id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, password TEXT NOT NULL, must_change_password INTEGER NOT NULL DEFAULT 0, display_name TEXT NOT NULL DEFAULT '', email TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS github_apps(user_id TEXT PRIMARY KEY, hook_id TEXT NOT NULL UNIQUE, app_id INTEGER NOT NULL UNIQUE, slug TEXT NOT NULL, private_key TEXT NOT NULL, webhook_secret TEXT NOT NULL, client_id TEXT NOT NULL, client_secret TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS github_setup(state TEXT PRIMARY KEY, user_id TEXT NOT NULL UNIQUE, hook_id TEXT NOT NULL, base_url TEXT NOT NULL, organization TEXT NOT NULL, expires INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS github_installations(hook_id TEXT NOT NULL, installation_id INTEGER NOT NULL, account TEXT NOT NULL, PRIMARY KEY(hook_id,installation_id));
CREATE TABLE IF NOT EXISTS github_deliveries(hook_id TEXT NOT NULL, delivery TEXT NOT NULL, received INTEGER NOT NULL, PRIMARY KEY(hook_id,delivery));
CREATE TRIGGER IF NOT EXISTS github_app_cleanup AFTER DELETE ON github_apps BEGIN DELETE FROM github_installations WHERE hook_id=OLD.hook_id; DELETE FROM github_deliveries WHERE hook_id=OLD.hook_id; END;
CREATE TRIGGER IF NOT EXISTS github_user_cleanup AFTER DELETE ON users BEGIN DELETE FROM github_apps WHERE user_id=OLD.id; DELETE FROM github_setup WHERE user_id=OLD.id; END;
CREATE TABLE IF NOT EXISTS sessions(id TEXT PRIMARY KEY, user_id TEXT NOT NULL, expires INTEGER NOT NULL, refresh_digest TEXT, logged_at INTEGER NOT NULL DEFAULT 0, last_activity_at INTEGER NOT NULL DEFAULT 0, ip TEXT NOT NULL DEFAULT '', user_agent TEXT NOT NULL DEFAULT '');
CREATE UNIQUE INDEX IF NOT EXISTS session_refresh ON sessions(refresh_digest);
CREATE INDEX IF NOT EXISTS sessions_user ON sessions(user_id,expires);
CREATE TABLE IF NOT EXISTS session_access(digest TEXT PRIMARY KEY, session_id TEXT NOT NULL, expires INTEGER NOT NULL);
CREATE INDEX IF NOT EXISTS session_access_session ON session_access(session_id);
CREATE INDEX IF NOT EXISTS session_access_expiry ON session_access(expires);
CREATE TRIGGER IF NOT EXISTS session_access_cleanup AFTER DELETE ON sessions BEGIN DELETE FROM session_access WHERE session_id=OLD.id; END;
CREATE TABLE IF NOT EXISTS access_tokens(id TEXT PRIMARY KEY, user_id TEXT NOT NULL, name TEXT NOT NULL, digest TEXT NOT NULL UNIQUE, prefix TEXT NOT NULL, all_workspaces INTEGER NOT NULL DEFAULT 0, workspaces TEXT NOT NULL DEFAULT '[]', access TEXT NOT NULL DEFAULT 'operate', api INTEGER NOT NULL DEFAULT 1, mcp INTEGER NOT NULL DEFAULT 1, created INTEGER NOT NULL, expires INTEGER NOT NULL DEFAULT 0, last_used_at INTEGER NOT NULL DEFAULT 0, last_used_ip TEXT NOT NULL DEFAULT '', last_user_agent TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS access_tokens_user ON access_tokens(user_id,created DESC);
CREATE TRIGGER IF NOT EXISTS access_tokens_owner AFTER DELETE ON users BEGIN DELETE FROM access_tokens WHERE user_id=OLD.id; END;
CREATE TABLE IF NOT EXISTS roles(id TEXT PRIMARY KEY, name TEXT NOT NULL, color TEXT NOT NULL, icon TEXT NOT NULL, permissions TEXT NOT NULL, created TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS role_assignments(id TEXT PRIMARY KEY, user_id TEXT NOT NULL, role_id TEXT NOT NULL, scope TEXT NOT NULL, scope_id TEXT NOT NULL, created TEXT NOT NULL, created_by TEXT NOT NULL, UNIQUE(user_id, role_id, scope, scope_id));
CREATE TABLE IF NOT EXISTS permission_overrides(scope TEXT NOT NULL, scope_id TEXT NOT NULL, subject_type TEXT NOT NULL, subject_id TEXT NOT NULL, allow TEXT NOT NULL, deny TEXT NOT NULL, updated TEXT NOT NULL, updated_by TEXT NOT NULL, PRIMARY KEY(scope, scope_id, subject_type, subject_id));
CREATE TABLE IF NOT EXISTS audit_log(id INTEGER PRIMARY KEY AUTOINCREMENT, at TEXT NOT NULL, actor_id TEXT NOT NULL, actor TEXT NOT NULL, action TEXT NOT NULL, target TEXT NOT NULL, scope TEXT NOT NULL, scope_id TEXT NOT NULL, detail TEXT NOT NULL, workspace_id TEXT NOT NULL DEFAULT '', session_id TEXT NOT NULL DEFAULT '', source TEXT NOT NULL DEFAULT '', token_id TEXT NOT NULL DEFAULT '', token_name TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS audit_activity_actor ON audit_log(actor_id,id DESC);
CREATE INDEX IF NOT EXISTS audit_activity_workspace ON audit_log(workspace_id,id DESC);
CREATE INDEX IF NOT EXISTS audit_activity_scope ON audit_log(scope,scope_id,id DESC);
CREATE TABLE IF NOT EXISTS workspace_domains(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, name TEXT NOT NULL UNIQUE, apex INTEGER NOT NULL, subdomains INTEGER NOT NULL, created TEXT NOT NULL, created_by TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS certificates(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL, private_key TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS acme_accounts(directory TEXT PRIMARY KEY, private_key TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS services(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS recipe_apps(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS connections(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS networks(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS volumes(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS backups(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS firewall_policies(workspace_id TEXT PRIMARY KEY, body TEXT NOT NULL, updated TEXT NOT NULL, updated_by TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS firewall_lists(id TEXT NOT NULL, workspace_id TEXT NOT NULL, body TEXT NOT NULL, PRIMARY KEY(workspace_id,id));
CREATE TABLE IF NOT EXISTS network_rules(id TEXT PRIMARY KEY, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS uptime_checks(project_id TEXT NOT NULL, at INTEGER NOT NULL, ok INTEGER NOT NULL, latency_ms REAL NOT NULL, error TEXT NOT NULL, PRIMARY KEY(project_id, at));
CREATE INDEX IF NOT EXISTS uptime_checks_at ON uptime_checks(at);
CREATE TABLE IF NOT EXISTS uptime_incidents(project_id TEXT NOT NULL, started INTEGER NOT NULL, ended INTEGER, cause TEXT NOT NULL, PRIMARY KEY(project_id, started));
CREATE UNIQUE INDEX IF NOT EXISTS uptime_one_open_incident ON uptime_incidents(project_id) WHERE ended IS NULL;
CREATE TABLE IF NOT EXISTS status_pages(workspace_id TEXT PRIMARY KEY, slug TEXT COLLATE NOCASE UNIQUE, enabled INTEGER NOT NULL, title TEXT NOT NULL, projects TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS notification_channels(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, name TEXT NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('discord','slack','webhook')), url TEXT NOT NULL, events TEXT NOT NULL, enabled INTEGER NOT NULL, created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS notification_channels_workspace ON notification_channels(workspace_id);
CREATE TABLE IF NOT EXISTS notification_deliveries(id INTEGER PRIMARY KEY, channel_id TEXT NOT NULL, workspace_id TEXT NOT NULL, event TEXT NOT NULL, status TEXT NOT NULL CHECK(status IN ('ok','failed')), http_status INTEGER NOT NULL, error TEXT NOT NULL, created_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS notification_deliveries_workspace ON notification_deliveries(workspace_id,id DESC);
`

func seedV0180Database(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec("PRAGMA journal_mode=WAL;" + v0180Schema); err != nil {
		t.Fatal(err)
	}

	mustExec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.Exec(q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	insertRec := func(id, kind, owner, parent string, body any) {
		t.Helper()
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		mustExec("INSERT INTO records(id,kind,owner,parent,body) VALUES(?,?,?,?,?)", id, kind, owner, parent, string(b))
	}

	created := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	finished := created.Add(2 * time.Minute)

	mustExec("INSERT INTO users(id,username,password,display_name,email) VALUES('u-admin','admin','hash','Admin','admin@example.com')")
	mustExec("INSERT INTO users(id,username,password) VALUES('u-temp','temp','hash')")
	mustExec("INSERT INTO settings(key,value) VALUES('setup_complete','1')")
	mustExec("INSERT INTO github_apps(user_id,hook_id,app_id,slug,private_key,webhook_secret,client_id,client_secret) VALUES('u-admin','hook-1',42,'startship-app','pem','sec','cid','csec')")
	mustExec("INSERT INTO github_installations(hook_id,installation_id,account) VALUES('hook-1',99,'sammwyy')")
	mustExec("INSERT INTO github_deliveries(hook_id,delivery,received) VALUES('hook-1','deliv-1',1700000000)")

	insertRec("ws-1", "workspaces", "u-admin", "", Record{ID: "ws-1", Name: "Prod", Created: created})
	mustExec("INSERT INTO workspace_domains(id,workspace_id,name,apex,subdomains,created,created_by) VALUES('dom-1','ws-1','example.com',1,1,'2026-11-01T12:00:00Z','u-admin')")
	mustExec("INSERT INTO workspace_domains(id,workspace_id,name,apex,subdomains,created,created_by) VALUES('dom-2','ws-1','apexonly.io',1,0,'2026-11-01T12:00:00Z','u-admin')")
	// Orphaned domain whose workspace no longer exists should be skipped cleanly.
	mustExec("INSERT INTO workspace_domains(id,workspace_id,name,apex,subdomains,created,created_by) VALUES('dom-orphan','ws-missing','orphan.example.com',1,1,'2026-11-01T12:00:00Z','u-admin')")

	// Project 1: legacy v0.18.0 GitHub source (hook_id/installation_id, no integration_id) + running container + old superseded + interrupted build.
	insertRec("proj-1", "projects", "u-admin", "ws-1", map[string]any{
		"id":                "proj-1",
		"name":              "api",
		"workspace_id":      "ws-1",
		"git_url":           "https://github.com/sammwyy/api.git",
		"branch":            "main",
		"auto_deploy":       true,
		"active_deployment": "rel-1-cur",
		"github": map[string]any{
			"hook_id":         "hook-1",
			"installation_id": 99,
			"repository_id":   12345,
			"repository":      "sammwyy/api",
		},
		"created": created,
	})
	insertRec("app-1", "apps", "u-admin", "proj-1", Record{
		ID: "app-1", ProjectID: "proj-1", Name: "api", RootDir: ".", BuildType: "dockerfile", Port: 3000, Active: "dep-1-cur", Created: created,
	})
	insertRec("rel-1-old", "releases", "u-admin", "proj-1", Record{
		ID: "rel-1-old", ProjectID: "proj-1", Status: "running", Commit: "aaa111", Branch: "main", ContainerReleases: []string{"dep-1-old"}, Created: created, Finished: &finished,
	})
	insertRec("dep-1-old", "deployments", "u-admin", "app-1", Record{
		ID: "dep-1-old", ProjectID: "proj-1", AppID: "app-1", ReleaseID: "rel-1-old", Status: "stopped", Container: "startship-app-1-old", Port: 3000, Created: created,
	})
	insertRec("rel-1-cur", "releases", "u-admin", "proj-1", Record{
		ID: "rel-1-cur", ProjectID: "proj-1", Status: "running", Commit: "bbb222", Branch: "main", ContainerReleases: []string{"dep-1-cur"}, Created: created.Add(time.Hour), Finished: &finished,
	})
	insertRec("dep-1-cur", "deployments", "u-admin", "app-1", Record{
		ID: "dep-1-cur", ProjectID: "proj-1", AppID: "app-1", ReleaseID: "rel-1-cur", Status: "running", Container: "startship-app-1-cur", IP: "172.18.0.5", Port: 3000, Image: "startship/api:bbb222", Created: created.Add(time.Hour),
	})
	insertRec("rel-1-wip", "releases", "u-admin", "proj-1", Record{
		ID: "rel-1-wip", ProjectID: "proj-1", Status: "building", Commit: "ccc333", Branch: "main", Created: created.Add(2 * time.Hour),
	})

	// Routes for proj-1: two path prefixes sharing one host, plus one missing ProjectID.
	insertRec("route-1a", "routes", "u-admin", "app-1", Record{
		ID: "route-1a", ProjectID: "proj-1", AppID: "app-1", Host: "api.example.com", PathPrefix: "/v1", Port: 3000,
	})
	insertRec("route-1b", "routes", "u-admin", "app-1", Record{
		ID: "route-1b", AppID: "app-1", Host: "api.example.com", PathPrefix: "/v2", Port: 3000,
	})

	// Project 2: archive source + static deployment + preview branch.
	insertRec("proj-2", "projects", "u-admin", "ws-1", Record{
		ID: "proj-2", Name: "docs", WorkspaceID: "ws-1", SourceArchiveID: "arch-1", Active: "rel-2-cur", Previews: true, Created: created,
	})
	insertRec("app-2", "apps", "u-admin", "proj-2", Record{
		ID: "app-2", ProjectID: "proj-2", Name: "docs", RootDir: "site", BuildType: "static", Active: "dep-2-cur", Created: created,
	})
	insertRec("rel-2-cur", "releases", "u-admin", "proj-2", Record{
		ID: "rel-2-cur", ProjectID: "proj-2", Status: "running", ContainerReleases: []string{"dep-2-cur"}, Created: created, Finished: &finished,
	})
	insertRec("dep-2-cur", "deployments", "u-admin", "app-2", Record{
		ID: "dep-2-cur", ProjectID: "proj-2", AppID: "app-2", ReleaseID: "rel-2-cur", Status: "running", StaticDir: "/var/lib/startship/static/dep-2-cur", Created: created,
	})
	insertRec("route-2", "routes", "u-admin", "app-2", Record{
		ID: "route-2", ProjectID: "proj-2", AppID: "app-2", Host: "apexonly.io", PathPrefix: "/",
	})
	insertRec("prev-1", "previews", "u-admin", "proj-2", Record{
		ID: "prev-1", ProjectID: "proj-2", Name: "docs:feat", Branch: "feat", HostSlug: "feat", Active: "rel-prev-1", Status: "running", Created: created,
	})
	insertRec("rel-prev-1", "releases", "u-admin", "proj-2", Record{
		ID: "rel-prev-1", ProjectID: "proj-2", PreviewID: "prev-1", Status: "running", Branch: "feat", ContainerReleases: []string{"dep-prev-1"}, Created: created,
	})
	insertRec("dep-prev-1", "deployments", "u-admin", "app-2", Record{
		ID: "dep-prev-1", ProjectID: "proj-2", AppID: "app-2", PreviewID: "prev-1", ReleaseID: "rel-prev-1", Status: "running", StaticDir: "/var/lib/startship/static/dep-prev-1", Created: created,
	})

	// Recipe app with a custom domain, plus legacy backups/services rows to verify preservation.
	mustExec(`INSERT INTO recipe_apps(id,workspace_id,body) VALUES('rapp-1','ws-1','{"id":"rapp-1","workspace_id":"ws-1","name":"gitea","domains":[{"id":"rd-1","endpoint":"web","host":"git.example.com"}]}')`)
	mustExec(`INSERT INTO services(id,workspace_id,body) VALUES('svc-1','ws-1','{"id":"svc-1","name":"postgres"}')`)
	mustExec(`INSERT INTO backups(id,workspace_id,body) VALUES('bak-legacy-1','ws-1','{"id":"bak-legacy-1"}')`)
}

func assertForeignKeysValid(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var table, parent string
		var rowid, fkid sql.NullInt64
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			t.Fatal(err)
		}
		t.Fatalf("foreign key violation: table=%s rowid=%v parent=%s fkid=%v", table, rowid, parent, fkid)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestOpenMigratesV0180DatabaseToV5WithBackupAndIdempotency(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.db")
	seedV0180Database(t, path)

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open migrated v0.18.0 db failed: %v", err)
	}

	// Verify timestamped backup was created with 0600 permissions and holds pre-migration schema.
	backups, err := filepath.Glob(filepath.Join(dir, "startship.db.pre-v"+schemaVersion+"-*.bak"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 pre-migration backup, got %v (err=%v)", backups, err)
	}
	info, err := os.Stat(backups[0])
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0600 {
		t.Fatalf("backup permissions = %o, want 0600", perm)
	}
	bakDB, err := sql.Open("sqlite", backups[0])
	if err != nil {
		t.Fatal(err)
	}
	hasApex, err := hasColumn(bakDB, "workspace_domains", "apex")
	bakDB.Close()
	if err != nil || !hasApex {
		t.Fatalf("backup does not contain pre-migration workspace_domains schema: hasApex=%v err=%v", hasApex, err)
	}

	// Verify schema_version is now 5 and all foreign keys are valid.
	var version string
	if err := s.DB.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("schema_version = %q, want %q (err=%v)", version, schemaVersion, err)
	}
	assertForeignKeysValid(t, s.DB)

	// Verify record_parent_key index exists.
	var hasIdx bool
	if err := s.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='index' AND name='record_parent_key')").Scan(&hasIdx); err != nil || !hasIdx {
		t.Fatalf("missing record_parent_key index: %v, %v", hasIdx, err)
	}

	// Verify local node exists.
	var nodeKind, nodeState string
	if err := s.DB.QueryRow("SELECT kind, state FROM nodes WHERE id='local'").Scan(&nodeKind, &nodeState); err != nil || nodeKind != "local" || nodeState != "ready" {
		t.Fatalf("local node = (%q, %q), err=%v", nodeKind, nodeState, err)
	}

	// Verify legacy github tables/triggers were dropped and new github_deliveries has v5 columns.
	hasState, err := hasColumn(s.DB, "github_deliveries", "state")
	if err != nil || !hasState {
		t.Fatalf("github_deliveries not upgraded to v5: hasState=%v err=%v", hasState, err)
	}
	// Deleting a user must not fail due to stale github_user_cleanup trigger.
	if _, err := s.DB.Exec("DELETE FROM users WHERE id='u-temp'"); err != nil {
		t.Fatalf("delete user failed after migration: %v", err)
	}

	// Verify workspace_domains and domain_policies migration.
	var domCount int
	if err := s.DB.QueryRow("SELECT count(*) FROM workspace_domains").Scan(&domCount); err != nil || domCount != 2 {
		t.Fatalf("workspace_domains count = %d, want 2 (err=%v)", domCount, err)
	}
	var apexPolicy, descPolicy string
	if err := s.DB.QueryRow("SELECT policy FROM domain_policies WHERE domain_id='dom-1' AND coverage='apex'").Scan(&apexPolicy); err != nil || apexPolicy != "all" {
		t.Fatalf("dom-1 apex policy = %q, err=%v", apexPolicy, err)
	}
	if err := s.DB.QueryRow("SELECT policy FROM domain_policies WHERE domain_id='dom-1' AND coverage='descendants'").Scan(&descPolicy); err != nil || descPolicy != "all" {
		t.Fatalf("dom-1 descendants policy = %q, err=%v", descPolicy, err)
	}
	var dom2DescExists bool
	if err := s.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM domain_policies WHERE domain_id='dom-2' AND coverage='descendants')").Scan(&dom2DescExists); err != nil || dom2DescExists {
		t.Fatalf("dom-2 should not have descendants policy: %v, %v", dom2DescExists, err)
	}

	// Verify Production environments, deploy strategies, and project_sources backfilled.
	var prodEnv1 string
	if err := s.DB.QueryRow("SELECT id FROM environments WHERE project_id='proj-1' AND production=1 AND name='Production'").Scan(&prodEnv1); err != nil {
		t.Fatalf("proj-1 production environment missing: %v", err)
	}
	var prodEnv2 string
	if err := s.DB.QueryRow("SELECT id FROM environments WHERE project_id='proj-2' AND production=1 AND name='Production'").Scan(&prodEnv2); err != nil {
		t.Fatalf("proj-2 production environment missing: %v", err)
	}
	var prevKind string
	if err := s.DB.QueryRow("SELECT kind FROM environments WHERE id='prev-1' AND project_id='proj-2'").Scan(&prevKind); err != nil || prevKind != "preview" {
		t.Fatalf("prev-1 preview environment missing: %q, %v", prevKind, err)
	}

	var src1Kind, src2Kind string
	if err := s.DB.QueryRow("SELECT kind FROM project_sources WHERE project_id='proj-1'").Scan(&src1Kind); err != nil || src1Kind != "git" {
		t.Fatalf("proj-1 project_sources kind = %q, want git (err=%v)", src1Kind, err)
	}
	if err := s.DB.QueryRow("SELECT kind FROM project_sources WHERE project_id='proj-2'").Scan(&src2Kind); err != nil || src2Kind != "archive" {
		t.Fatalf("proj-2 project_sources kind = %q, want archive (err=%v)", src2Kind, err)
	}

	// Saving migrated project 1 must succeed (legacy GitHub struct cleared, git URL preserved).
	p1, err := s.Get("proj-1")
	if err != nil {
		t.Fatal(err)
	}
	if p1.GitHub != nil || p1.GitURL != "https://github.com/sammwyy/api.git" {
		t.Fatalf("proj-1 source not normalized: github=%+v git_url=%q", p1.GitHub, p1.GitURL)
	}
	if err := s.Save(p1); err != nil {
		t.Fatalf("saving migrated project failed: %v", err)
	}

	// Verify environment_deployments, active_environment_deployments, and deployment_outputs.
	var stateOld, stateCur, stateWip string
	if err := s.DB.QueryRow("SELECT state FROM environment_deployments WHERE id='rel-1-old'").Scan(&stateOld); err != nil || stateOld != "superseded" {
		t.Fatalf("rel-1-old state = %q, want superseded (err=%v)", stateOld, err)
	}
	if err := s.DB.QueryRow("SELECT state FROM environment_deployments WHERE id='rel-1-cur'").Scan(&stateCur); err != nil || stateCur != "running" {
		t.Fatalf("rel-1-cur state = %q, want running (err=%v)", stateCur, err)
	}
	if err := s.DB.QueryRow("SELECT state FROM environment_deployments WHERE id='rel-1-wip'").Scan(&stateWip); err != nil || stateWip != "failed" {
		t.Fatalf("rel-1-wip state = %q, want failed (err=%v)", stateWip, err)
	}
	var activeDep1 string
	if err := s.DB.QueryRow("SELECT deployment_id FROM active_environment_deployments WHERE environment_id=?", prodEnv1).Scan(&activeDep1); err != nil || activeDep1 != "rel-1-cur" {
		t.Fatalf("active deployment for proj-1 = %q, want rel-1-cur (err=%v)", activeDep1, err)
	}
	var outRuntime, outHealth, outKind string
	if err := s.DB.QueryRow("SELECT kind, runtime_id, health FROM deployment_outputs WHERE id='dep-1-cur' AND deployment_id='rel-1-cur'").Scan(&outKind, &outRuntime, &outHealth); err != nil || outKind != "container" || outRuntime != "startship-app-1-cur" || outHealth != "ready" {
		t.Fatalf("dep-1-cur output = (%q, %q, %q), err=%v", outKind, outRuntime, outHealth, err)
	}
	if err := s.DB.QueryRow("SELECT kind, runtime_id, health FROM deployment_outputs WHERE id='dep-2-cur' AND deployment_id='rel-2-cur'").Scan(&outKind, &outRuntime, &outHealth); err != nil || outKind != "static" || outRuntime != "/var/lib/startship/static/dep-2-cur" || outHealth != "ready" {
		t.Fatalf("dep-2-cur output = (%q, %q, %q), err=%v", outKind, outRuntime, outHealth, err)
	}

	// Verify host_claims and environment_routes for project routes and recipe_apps.
	var claimKind, claimTarget string
	if err := s.DB.QueryRow("SELECT target_kind, target_id FROM host_claims WHERE host='api.example.com'").Scan(&claimKind, &claimTarget); err != nil || claimKind != "environment" || claimTarget != prodEnv1 {
		t.Fatalf("host_claim api.example.com = (%q, %q), want (environment, %s) err=%v", claimKind, claimTarget, prodEnv1, err)
	}
	var routeCount int
	if err := s.DB.QueryRow("SELECT count(*) FROM environment_routes WHERE host='api.example.com' AND environment_id=?", prodEnv1).Scan(&routeCount); err != nil || routeCount != 2 {
		t.Fatalf("environment_routes count for api.example.com = %d, want 2 (err=%v)", routeCount, err)
	}
	r1b, err := s.Get("route-1b")
	if err != nil || r1b.ProjectID != "proj-1" || r1b.EnvironmentID != "" {
		t.Fatalf("route-1b not backfilled: %+v, err=%v", r1b, err)
	}
	if err := s.DB.QueryRow("SELECT target_kind, target_id FROM host_claims WHERE host='git.example.com'").Scan(&claimKind, &claimTarget); err != nil || claimKind != "recipe_app" || claimTarget != "rapp-1" {
		t.Fatalf("host_claim git.example.com = (%q, %q), want (recipe_app, rapp-1) err=%v", claimKind, claimTarget, err)
	}

	// Verify legacy services and backups rows were preserved intact.
	var svcCount, legacyBakCount int
	if err := s.DB.QueryRow("SELECT count(*) FROM services WHERE id='svc-1'").Scan(&svcCount); err != nil || svcCount != 1 {
		t.Fatalf("services row lost: %d, %v", svcCount, err)
	}
	if err := s.DB.QueryRow("SELECT count(*) FROM backups WHERE id='bak-legacy-1'").Scan(&legacyBakCount); err != nil || legacyBakCount != 1 {
		t.Fatalf("legacy backups row lost: %d, %v", legacyBakCount, err)
	}

	// Simulate state written by the earlier v5 backfill: a production route stamped with the
	// production environment ID and a hostname claim left without routes.
	r1a, err := s.Get("route-1a")
	if err != nil {
		t.Fatal(err)
	}
	r1a.EnvironmentID = prodEnv1
	stale, err := json.Marshal(r1a)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE records SET body=? WHERE id='route-1a'", string(stale)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at) VALUES('orphan.example.com','ws-1','environment',?,1)", prodEnv1); err != nil {
		t.Fatal(err)
	}

	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}

	// Idempotent restart: reopening must not fail, must not create another backup, and must keep prodEnv1 stable.
	s2, err := Open(path)
	if err != nil {
		t.Fatalf("second Open after migration failed: %v", err)
	}
	defer s2.DB.Close()

	backupsAfter, err := filepath.Glob(filepath.Join(dir, "startship.db.pre-v"+schemaVersion+"-*.bak"))
	if err != nil || len(backupsAfter) != 1 {
		t.Fatalf("expected still 1 backup after idempotent restart, got %v (err=%v)", backupsAfter, err)
	}
	var prodEnv1After string
	if err := s2.DB.QueryRow("SELECT id FROM environments WHERE project_id='proj-1' AND production=1").Scan(&prodEnv1After); err != nil || prodEnv1After != prodEnv1 {
		t.Fatalf("prodEnv1 changed across restart: %q != %q (err=%v)", prodEnv1After, prodEnv1, err)
	}
	if r1a, err := s2.Get("route-1a"); err != nil || r1a.EnvironmentID != "" || r1a.ProjectID != "proj-1" {
		t.Fatalf("route-1a production environment not repaired: %+v, err=%v", r1a, err)
	}
	var orphanClaims, liveClaims int
	if err := s2.DB.QueryRow("SELECT count(*) FROM host_claims WHERE host='orphan.example.com'").Scan(&orphanClaims); err != nil || orphanClaims != 0 {
		t.Fatalf("orphan host claim kept: %d, err=%v", orphanClaims, err)
	}
	if err := s2.DB.QueryRow("SELECT count(*) FROM host_claims WHERE host IN ('api.example.com','git.example.com')").Scan(&liveClaims); err != nil || liveClaims != 2 {
		t.Fatalf("live host claims lost: %d, err=%v", liveClaims, err)
	}
	assertForeignKeysValid(t, s2.DB)
}

func TestOpenMigratesIntermediateVersions1To4(t *testing.T) {
	for _, fromVer := range []string{"1", "2", "3", "4"} {
		t.Run("v"+fromVer, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "startship.db")

			// Start with a valid v5 schema, then downgrade schema_version to fromVer to test intermediate upgrade path.
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Save(Record{ID: "ws-1", Kind: "workspaces", Owner: "u-1", Name: "WS"}); err != nil {
				t.Fatal(err)
			}
			if err := s.Save(Record{ID: "p-1", Kind: "projects", Owner: "u-1", Parent: "ws-1", Name: "P", GitURL: "https://example.com/repo.git"}); err != nil {
				t.Fatal(err)
			}
			if _, err := s.DB.Exec("UPDATE settings SET value=? WHERE key='schema_version'", fromVer); err != nil {
				t.Fatal(err)
			}
			if fromVer == "4" {
				// Simulate v4 lacking nodes tables.
				for _, tbl := range []string{"node_commands", "workload_placements", "placement_policies", "node_workspaces", "node_enrollments", "node_inventory", "nodes"} {
					if _, err := s.DB.Exec("DROP TABLE IF EXISTS " + tbl); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := s.DB.Close(); err != nil {
				t.Fatal(err)
			}

			migrated, err := Open(path)
			if err != nil {
				t.Fatalf("Open migrating from v%s failed: %v", fromVer, err)
			}
			defer migrated.DB.Close()

			var ver string
			if err := migrated.DB.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&ver); err != nil || ver != schemaVersion {
				t.Fatalf("schema_version = %q, want %q (err=%v)", ver, schemaVersion, err)
			}
			var localExists bool
			if err := migrated.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM nodes WHERE id='local')").Scan(&localExists); err != nil || !localExists {
				t.Fatalf("local node missing after v%s migration", fromVer)
			}
			var envExists bool
			if err := migrated.DB.QueryRow("SELECT EXISTS (SELECT 1 FROM environments WHERE project_id='p-1' AND production=1)").Scan(&envExists); err != nil || !envExists {
				t.Fatalf("production environment missing after v%s migration", fromVer)
			}
			backups, err := filepath.Glob(filepath.Join(dir, "startship.db.pre-v"+schemaVersion+"-*.bak"))
			if err != nil || len(backups) != 1 {
				t.Fatalf("expected 1 backup for v%s migration, got %v (err=%v)", fromVer, backups, err)
			}
			assertForeignKeysValid(t, migrated.DB)
		})
	}
}

func TestOpenMigratesV6HostClaimWithoutAdminBypass(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startship.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.DB.Exec(`
		ALTER TABLE host_claims DROP COLUMN admin_bypass;
		UPDATE settings SET value='6' WHERE key='schema_version';
		INSERT INTO records(id,kind,owner,parent,body) VALUES('ws','workspaces','','','{}');
		INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at)
			VALUES('app.example','ws','recipe_app','app',1);
	`)
	s.DB.Close()
	if err != nil {
		t.Fatal(err)
	}

	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	var bypass bool
	if err := s.DB.QueryRow("SELECT admin_bypass FROM host_claims WHERE host='app.example'").Scan(&bypass); err != nil || bypass {
		t.Fatalf("legacy claim admin_bypass = %t (err=%v)", bypass, err)
	}
}

func TestOpenRejectsFutureSchemaVersionWithoutBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec("UPDATE settings SET value='999' WHERE key='schema_version'"); err != nil {
		t.Fatal(err)
	}
	s.DB.Close()

	if s2, err := Open(path); err == nil || !strings.Contains(err.Error(), `found "999"`) {
		if s2 != nil {
			s2.DB.Close()
		}
		t.Fatalf("expected future schema rejection, got %v", err)
	}
	backups, _ := filepath.Glob(filepath.Join(dir, "startship.db.pre-v"+schemaVersion+"-*.bak"))
	if len(backups) != 0 {
		t.Fatalf("should not create backup when rejecting future schema, got %v", backups)
	}
}

func TestOpenAddsFaviconCacheToExistingV5(t *testing.T) {
	path := filepath.Join(t.TempDir(), "startship.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.DB.Exec(`DROP TABLE project_favicons;
		INSERT INTO records(id,kind,owner,parent,body) VALUES('existing','projects','user','workspace','{"id":"existing","name":"Existing project"}')`); err != nil {
		t.Fatal(err)
	}
	if err := s.DB.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.DB.Close()
	p, err := s.Get("existing")
	if err != nil || p.Name != "Existing project" || p.ProjectIcon != nil {
		t.Fatalf("existing project should be unchanged: %+v (%v)", p, err)
	}
	if _, err := s.DB.Exec("INSERT INTO project_favicons VALUES('existing','rev','rel',0,'image/png',X'FF')"); err != nil {
		t.Fatal(err)
	}
}

func TestOpenMigratesV5WorkspaceDomainsToV6(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	v5Setup := `
		CREATE TABLE settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
		INSERT INTO settings(key,value) VALUES('schema_version','5');
		CREATE TABLE records(id TEXT PRIMARY KEY, kind TEXT NOT NULL, owner TEXT NOT NULL, parent TEXT NOT NULL, body TEXT NOT NULL);
		INSERT INTO records(id,kind,owner,parent,body) VALUES('ws-1','workspaces','u-1','','{"id":"ws-1","name":"Prod"}');
		CREATE TABLE workspace_domains(
			id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
			name TEXT NOT NULL UNIQUE, created TEXT NOT NULL, created_by TEXT NOT NULL, UNIQUE(id,workspace_id)
		);
		INSERT INTO workspace_domains(id,workspace_id,name,created,created_by)
			VALUES('dom-1','ws-1','example.com','2026-01-01T00:00:00Z','u-1');
	`
	if _, err := db.Exec(v5Setup); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open v5 db failed: %v", err)
	}
	defer s.DB.Close()

	var version string
	if err := s.DB.QueryRow("SELECT value FROM settings WHERE key='schema_version'").Scan(&version); err != nil || version != schemaVersion {
		t.Fatalf("schema_version = %q, want %q (err=%v)", version, schemaVersion, err)
	}
	var verified int
	var token, verifiedAt string
	if err := s.DB.QueryRow("SELECT verified, verification_token, verified_at FROM workspace_domains WHERE id='dom-1'").Scan(&verified, &token, &verifiedAt); err != nil {
		t.Fatalf("read migrated domain: %v", err)
	}
	if verified != 0 || len(token) < 16 || verifiedAt != "" {
		t.Fatalf("unexpected migrated domain verification columns: verified=%d token=%q verifiedAt=%q", verified, token, verifiedAt)
	}
	backups, err := filepath.Glob(filepath.Join(dir, "startship.db.pre-v"+schemaVersion+"-*.bak"))
	if err != nil || len(backups) != 1 {
		t.Fatalf("expected 1 pre-v%s backup, got %v (err=%v)", schemaVersion, backups, err)
	}
	assertForeignKeysValid(t, s.DB)
}
