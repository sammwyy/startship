package store

// Bump when the schema changes incompatibly.
const schemaVersion = "1"

// schema is the complete database layout. Startship has no released installs
// to carry forward, so tables are created in their final shape.
const schema = `
CREATE TABLE IF NOT EXISTS records(id TEXT PRIMARY KEY, kind TEXT NOT NULL, owner TEXT NOT NULL, parent TEXT NOT NULL, body TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS record_parent_key ON records(id,parent);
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
CREATE TRIGGER IF NOT EXISTS notification_channel_delete AFTER DELETE ON notification_channels BEGIN
    DELETE FROM notification_deliveries WHERE channel_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS notification_workspace_delete AFTER DELETE ON records WHEN OLD.kind='workspaces' BEGIN
    DELETE FROM notification_channels WHERE workspace_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS notification_delivery_prune AFTER INSERT ON notification_deliveries BEGIN
    DELETE FROM notification_deliveries WHERE workspace_id=NEW.workspace_id AND id < (
        SELECT id FROM notification_deliveries WHERE workspace_id=NEW.workspace_id ORDER BY id DESC LIMIT 1 OFFSET 49
    );
END;
CREATE TRIGGER IF NOT EXISTS status_workspace_delete AFTER DELETE ON records WHEN OLD.kind='workspaces' BEGIN
    DELETE FROM status_pages WHERE workspace_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS status_project_delete AFTER DELETE ON records WHEN OLD.kind='projects' BEGIN
    UPDATE status_pages SET
        projects=(SELECT json_group_array(value) FROM json_each(projects) WHERE value<>OLD.id),
        enabled=enabled AND EXISTS (SELECT 1 FROM json_each(projects) WHERE value<>OLD.id)
    WHERE workspace_id=json_extract(OLD.body,'$.workspace_id')
        AND EXISTS (SELECT 1 FROM json_each(projects) WHERE value=OLD.id);
END;
CREATE TABLE IF NOT EXISTS cron_jobs(id TEXT PRIMARY KEY, project_id TEXT NOT NULL, name TEXT NOT NULL, schedule TEXT NOT NULL, command TEXT NOT NULL, container_id TEXT NOT NULL DEFAULT '', timezone TEXT NOT NULL DEFAULT 'UTC', timeout_seconds INTEGER NOT NULL DEFAULT 300, enabled INTEGER NOT NULL DEFAULT 1, created_at TEXT NOT NULL, updated_at TEXT NOT NULL);
CREATE INDEX IF NOT EXISTS cron_jobs_project ON cron_jobs(project_id);
CREATE TABLE IF NOT EXISTS cron_runs(id TEXT PRIMARY KEY, job_id TEXT NOT NULL, project_id TEXT NOT NULL, trigger TEXT NOT NULL CHECK(trigger IN ('schedule','manual')), status TEXT NOT NULL CHECK(status IN ('running','succeeded','failed','timed_out')), exit_code INTEGER, started_at TEXT NOT NULL, finished_at TEXT, duration_ms INTEGER NOT NULL DEFAULT 0, image TEXT NOT NULL DEFAULT '', command TEXT NOT NULL DEFAULT '', error TEXT NOT NULL DEFAULT '', log TEXT NOT NULL DEFAULT '');
CREATE INDEX IF NOT EXISTS cron_runs_job ON cron_runs(job_id,started_at DESC);
CREATE INDEX IF NOT EXISTS cron_runs_project ON cron_runs(project_id,started_at DESC);
CREATE TRIGGER IF NOT EXISTS cron_job_delete AFTER DELETE ON cron_jobs BEGIN
    DELETE FROM cron_runs WHERE job_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS cron_project_delete AFTER DELETE ON records WHEN OLD.kind='projects' BEGIN
    DELETE FROM cron_jobs WHERE project_id=OLD.id;
END;
CREATE TRIGGER IF NOT EXISTS cron_runs_prune AFTER INSERT ON cron_runs BEGIN
    DELETE FROM cron_runs WHERE job_id=NEW.job_id AND rowid < (
        SELECT rowid FROM cron_runs WHERE job_id=NEW.job_id ORDER BY rowid DESC LIMIT 1 OFFSET 49
    );
END;
CREATE TABLE IF NOT EXISTS project_deploy_strategies (
  project_id TEXT PRIMARY KEY REFERENCES records(id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK(kind IN ('standard','compose')),
  config TEXT NOT NULL, version INTEGER NOT NULL DEFAULT 1
);
CREATE TABLE IF NOT EXISTS environments (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  name TEXT COLLATE NOCASE NOT NULL, kind TEXT NOT NULL CHECK(kind IN ('persistent','preview')),
  production INTEGER NOT NULL DEFAULT 0 CHECK(production IN (0,1)),
  ref_kind TEXT NOT NULL CHECK(ref_kind IN ('default','branch','tag','revision','archive')),
  source_ref TEXT, auto_deploy INTEGER NOT NULL DEFAULT 0, config TEXT NOT NULL DEFAULT '{}',
  limits TEXT NOT NULL DEFAULT '{}', version INTEGER NOT NULL DEFAULT 1, state TEXT NOT NULL
    CHECK(state IN ('enabled','disabled','deleting','archived')),
  created_at INTEGER NOT NULL, expires_at INTEGER,
  FOREIGN KEY(project_id,workspace_id) REFERENCES records(id,parent) ON UPDATE CASCADE,
  UNIQUE(id,project_id), UNIQUE(id,workspace_id),
  CHECK(production=0 OR kind='persistent'), CHECK(kind!='preview' OR expires_at IS NOT NULL)
);
CREATE UNIQUE INDEX IF NOT EXISTS environment_name ON environments(project_id,name) WHERE state!='archived';
CREATE UNIQUE INDEX IF NOT EXISTS environment_production ON environments(project_id) WHERE production=1 AND state!='archived';
CREATE TABLE IF NOT EXISTS environment_denies (
  environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  subject_type TEXT NOT NULL CHECK(subject_type IN ('role','user')),
  subject_id TEXT NOT NULL, permission TEXT NOT NULL,
  PRIMARY KEY(environment_id,subject_type,subject_id,permission)
);
CREATE TABLE IF NOT EXISTS environment_inputs (
  environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  name TEXT NOT NULL, phase TEXT NOT NULL CHECK(phase IN ('build','runtime')),
  value TEXT NOT NULL, PRIMARY KEY(environment_id,phase,name)
);
CREATE TABLE IF NOT EXISTS environment_secret_versions (
  id TEXT PRIMARY KEY, environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  name TEXT NOT NULL, version INTEGER NOT NULL, ciphertext BLOB NOT NULL, revoked INTEGER NOT NULL DEFAULT 0,
  UNIQUE(environment_id,name,version)
);
CREATE TABLE IF NOT EXISTS environment_service_bindings (
  id TEXT PRIMARY KEY, environment_id TEXT NOT NULL, workspace_id TEXT NOT NULL, service_id TEXT NOT NULL REFERENCES services(id) ON DELETE CASCADE,
  alias TEXT NOT NULL, FOREIGN KEY(environment_id,workspace_id) REFERENCES environments(id,workspace_id) ON DELETE CASCADE,
  UNIQUE(environment_id,alias)
);
CREATE TABLE IF NOT EXISTS build_artifacts (
  id TEXT PRIMARY KEY, project_id TEXT NOT NULL REFERENCES records(id),
  strategy TEXT NOT NULL CHECK(strategy IN ('standard','compose')), source_revision TEXT NOT NULL,
  platform TEXT NOT NULL, build_hash TEXT NOT NULL, manifest TEXT NOT NULL, created_at INTEGER NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('available','expired','missing')),
  UNIQUE(id,project_id)
);
CREATE TABLE IF NOT EXISTS environment_deployments (
  id TEXT PRIMARY KEY, environment_id TEXT NOT NULL, project_id TEXT NOT NULL,
  artifact_id TEXT, parent_id TEXT, dispatch_key TEXT UNIQUE,
  state TEXT NOT NULL CHECK(state IN ('queued','building','testing','pre_deploy','release','starting','activating','running','superseded','failed','unknown','cancelled')),
  phase TEXT, snapshot TEXT NOT NULL, target_config_version INTEGER NOT NULL,
  actor TEXT NOT NULL, trigger TEXT NOT NULL, error_code TEXT,
  created_at INTEGER NOT NULL, finished_at INTEGER, lease_until INTEGER, generation INTEGER NOT NULL,
  FOREIGN KEY(environment_id,project_id) REFERENCES environments(id,project_id),
  FOREIGN KEY(artifact_id,project_id) REFERENCES build_artifacts(id,project_id),
  FOREIGN KEY(parent_id,project_id) REFERENCES environment_deployments(id,project_id),
  UNIQUE(id,project_id), UNIQUE(id,environment_id), UNIQUE(environment_id,generation)
);
CREATE INDEX IF NOT EXISTS deployment_target_history ON environment_deployments(environment_id,created_at DESC,id);
CREATE UNIQUE INDEX IF NOT EXISTS deployment_target_busy ON environment_deployments(environment_id)
  WHERE state IN ('building','testing','pre_deploy','release','starting','activating','unknown');
CREATE TABLE IF NOT EXISTS active_environment_deployments (
  environment_id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL,
  FOREIGN KEY(deployment_id,environment_id) REFERENCES environment_deployments(id,environment_id)
);
CREATE TABLE IF NOT EXISTS deployment_outputs (
  id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL REFERENCES environment_deployments(id) ON DELETE CASCADE,
  logical_key TEXT NOT NULL, replica INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL CHECK(kind IN ('container','static')),
  runtime_id TEXT, image_digest TEXT, health TEXT NOT NULL, endpoints TEXT NOT NULL DEFAULT '[]',
  UNIQUE(deployment_id,logical_key,replica)
);
CREATE TABLE IF NOT EXISTS execution_locks (
  resource_kind TEXT NOT NULL CHECK(resource_kind IN ('environment','service','volume')),
  resource_id TEXT NOT NULL, operation_id TEXT NOT NULL, fencing_generation INTEGER NOT NULL,
  acquired_at INTEGER NOT NULL, lease_until INTEGER NOT NULL, PRIMARY KEY(resource_kind,resource_id)
);
`
