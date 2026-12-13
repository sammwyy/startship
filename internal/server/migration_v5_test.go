package server

import (
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func seedV0180ServerDB(t *testing.T, path string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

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

	adminID := "u-root"
	now := time.Now().UTC()
	hash, err := bcrypt.GenerateFromPassword([]byte("secret-pass-123"), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}

	mustExec("INSERT INTO users(id,username,password,display_name) VALUES(?,?,?,?)", adminID, "root", string(hash), "Root")
	mustExec("INSERT INTO role_assignments(id,user_id,role_id,scope,scope_id,created,created_by) VALUES('ra-1',?,?,'platform','',?,?)", adminID, platformAdminRole, nowStamp(), adminID)
	mustExec("INSERT INTO settings(key,value) VALUES('setup_completed','2026-11-01T00:00:00Z')")

	insertRec("ws-prod", "workspaces", adminID, "", Record{ID: "ws-prod", Name: "Production", Created: now})
	mustExec("INSERT INTO workspace_domains(id,workspace_id,name,apex,subdomains,created,created_by) VALUES('dom-prod','ws-prod','prod.example.com',1,1,?,?)", nowStamp(), adminID)

	insertRec("proj-web", "projects", adminID, "ws-prod", map[string]any{
		"id":                "proj-web",
		"name":              "web",
		"workspace_id":      "ws-prod",
		"git_url":           "https://github.com/sammwyy/web.git",
		"branch":            "main",
		"auto_deploy":       true,
		"active_deployment": "rel-web-1",
		"github": map[string]any{
			"hook_id":         "hook-1",
			"installation_id": 77,
			"repository_id":   999,
			"repository":      "sammwyy/web",
		},
		"created": now,
	})
	insertRec("app-web", "apps", adminID, "proj-web", Record{
		ID: "app-web", ProjectID: "proj-web", Name: "web", RootDir: ".", BuildType: "dockerfile", Port: 8080, Active: "dep-web-1", Created: now,
	})
	insertRec("rel-web-1", "releases", adminID, "proj-web", Record{
		ID: "rel-web-1", ProjectID: "proj-web", Status: "running", Commit: "deadbeef", Branch: "main", ContainerReleases: []string{"dep-web-1"}, Created: now,
	})
	insertRec("dep-web-1", "deployments", adminID, "app-web", Record{
		ID: "dep-web-1", ProjectID: "proj-web", AppID: "app-web", ReleaseID: "rel-web-1", Status: "running", Container: "startship-app-web-dep-web-1", IP: "172.18.0.10", Port: 8080, Created: now,
	})
	insertRec("route-web", "routes", adminID, "app-web", Record{
		ID: "route-web", ProjectID: "proj-web", AppID: "app-web", Host: "app.prod.example.com", PathPrefix: "/", Port: 8080,
	})
	mustExec(`INSERT INTO recipe_apps(id,workspace_id,body) VALUES('rapp-gitea','ws-prod','{"id":"rapp-gitea","workspace_id":"ws-prod","name":"gitea","domains":[{"id":"rd-1","endpoint":"web","host":"git.prod.example.com"}],"running":true,"status":"running"}')`)
}

func TestServerStartupAndAPIWithMigratedV0180Database(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "startship.db")
	seedV0180ServerDB(t, dbPath)

	openAndVerify := func(expectBackups int) {
		t.Helper()
		s, err := openStore(dbPath)
		if err != nil {
			t.Fatalf("openStore failed: %v", err)
		}
		defer s.DB.Close()

		a := &Server{store: s, data: dir, deployments: newTestDeploymentScheduler()}
		a.initLive()
		h := a.api()
		token := accountLogin(t, h, "root", "secret-pass-123")

		// Restore intents and refresh router state without touching Docker containers.
		if err := a.restoreProjectIntents(); err != nil {
			t.Fatalf("restoreProjectIntents failed: %v", err)
		}
		if err := a.refreshLocked(); err != nil {
			t.Fatalf("refreshLocked failed: %v", err)
		}

		// Verify running container continuity: readyProjectOutputs allows the existing running container.
		active, err := a.readyProjectOutputs()
		if err != nil {
			t.Fatalf("readyProjectOutputs failed: %v", err)
		}
		dep, err := s.Get("dep-web-1")
		if err != nil {
			t.Fatal(err)
		}
		if !active.allows(dep, "proj-web", "") {
			t.Fatalf("running production container deployment is not allowed by readyProjectOutputs: active=%+v dep=%+v", active, dep)
		}

		// Verify existing project route and recipe app route are committed and authorized.
		route, err := s.Get("route-web")
		if err != nil {
			t.Fatal(err)
		}
		if !a.committedEnvironmentRoute(route) {
			t.Fatalf("migrated route is not committed/authorized: %+v", route)
		}
		app, err := getResource[recipeApp](a, "recipe_apps", "rapp-gitea")
		if err != nil {
			t.Fatal(err)
		}
		if !a.committedRecipeRoute(app, "git.prod.example.com") {
			t.Fatalf("migrated recipe app domain is not committed/authorized")
		}

		// API reads: workspaces, projects, environments, domains, nodes.
		wsResp := accountRequest(t, h, "GET", "workspaces", "", token, 200)
		workspaces := decodeBody[[]Record](t, wsResp.Body.Bytes())
		if len(workspaces) != 1 || workspaces[0].ID != "ws-prod" {
			t.Fatalf("workspaces = %+v", workspaces)
		}

		envResp := accountRequest(t, h, "GET", "projects/proj-web/environments", "", token, 200)
		envs := decodeBody[[]map[string]any](t, envResp.Body.Bytes())
		if len(envs) < 1 || envs[0]["name"] != "Production" {
			t.Fatalf("environments = %+v", envs)
		}

		domResp := accountRequest(t, h, "GET", "workspaces/ws-prod/domains", "", token, 200)
		domBody := decodeBody[struct {
			Domains []WorkspaceDomain `json:"domains"`
		}](t, domResp.Body.Bytes())
		if len(domBody.Domains) != 1 || !domBody.Domains[0].Apex || !domBody.Domains[0].Subdomains {
			t.Fatalf("domains = %+v", domBody.Domains)
		}

		nodesResp := accountRequest(t, h, "GET", "system/nodes", "", token, 200)
		nodesBody := decodeBody[struct {
			Nodes []store.Node `json:"nodes"`
		}](t, nodesResp.Body.Bytes())
		if len(nodesBody.Nodes) < 1 || nodesBody.Nodes[0].ID != store.LocalNodeID {
			t.Fatalf("nodes = %+v", nodesBody.Nodes)
		}

		// Verify backup count.
		backups, err := filepath.Glob(filepath.Join(dir, "startship.db.pre-v9-*.bak"))
		if err != nil || len(backups) != expectBackups {
			t.Fatalf("backups = %v, want %d (err=%v)", backups, expectBackups, err)
		}
	}

	// First startup migrates the legacy database and creates one backup.
	openAndVerify(1)

	// Test API writes on the migrated DB (project update, new environment, new route).
	s, err := openStore(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	a := &Server{store: s, data: dir, deployments: newTestDeploymentScheduler()}
	a.initLive()
	h := a.api()
	token := accountLogin(t, h, "root", "secret-pass-123")

	accountRequest(t, h, "PUT", "projects/proj-web", `{"name":"web-renamed","branch":"main"}`, token, 200)
	accountRequest(t, h, "POST", "projects/proj-web/environments", `{"name":"Staging","ref_kind":"branch","source_ref":"staging"}`, token, 200)
	accountRequest(t, h, "POST", "routes", `{"project_id":"proj-web","container_id":"app-web","host":"extra.prod.example.com","path_prefix":"/"}`, token, 200)

	// Migrated production routes stay listed as production routes and remain editable,
	// even when an earlier migration stamped them with the production environment ID.
	if route, err := s.Get("route-web"); err != nil || route.EnvironmentID != "" {
		t.Fatalf("migrated production route carries an environment ID: %+v, err=%v", route, err)
	}
	var prodEnv string
	if err := s.DB.QueryRow("SELECT id FROM environments WHERE project_id='proj-web' AND production=1").Scan(&prodEnv); err != nil {
		t.Fatal(err)
	}
	stamped, err := s.Get("route-web")
	if err != nil {
		t.Fatal(err)
	}
	stamped.EnvironmentID = prodEnv
	if err := s.Save(stamped); err != nil {
		t.Fatal(err)
	}
	accountRequest(t, h, "PATCH", "routes/route-web", `{"port":8081}`, token, 200)
	if route, err := s.Get("route-web"); err != nil || route.EnvironmentID != "" || route.Port != 8081 || !a.committedEnvironmentRoute(route) {
		t.Fatalf("stamped production route not normalized on edit: %+v, err=%v", route, err)
	}
	s.DB.Close()

	// Second startup (idempotent restart): still 1 backup, all reads & continuity preserved.
	openAndVerify(1)
}
