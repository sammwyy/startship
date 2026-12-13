package store

// Bump when the schema changes incompatibly.
const schemaVersion = "9"

// schema is the complete database layout for schemaVersion. Legacy databases
// (pre-v0.19.0 and schema versions 1..7) are automatically migrated on startup.
const schema = v8Schema + routingRulesSchema

const routingRulesSchema = `
CREATE TABLE IF NOT EXISTS environment_routing_rules (
  environment_id TEXT PRIMARY KEY REFERENCES environments(id) ON DELETE CASCADE,
  rules TEXT NOT NULL CHECK(json_valid(rules) AND json_type(rules)='array')
);
`

const v8Schema = `
CREATE TABLE IF NOT EXISTS records(id TEXT PRIMARY KEY, kind TEXT NOT NULL, owner TEXT NOT NULL, parent TEXT NOT NULL, body TEXT NOT NULL);
CREATE UNIQUE INDEX IF NOT EXISTS record_parent_key ON records(id,parent);
CREATE TABLE IF NOT EXISTS project_favicons (
  project_id TEXT PRIMARY KEY REFERENCES records(id) ON DELETE CASCADE,
  revision TEXT NOT NULL, release_id TEXT NOT NULL, retry_after INTEGER NOT NULL,
  media_type TEXT NOT NULL, image BLOB
);
CREATE INDEX IF NOT EXISTS build_bot_parent ON records(kind,parent) WHERE kind IN ('build_bots','build_bot_runs');
CREATE TABLE IF NOT EXISTS settings(key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS nodes (
  id TEXT PRIMARY KEY, name TEXT COLLATE NOCASE NOT NULL UNIQUE,
  kind TEXT NOT NULL CHECK(kind IN ('local','agent')),
  state TEXT NOT NULL CHECK(state IN ('planned','ready','stale','offline','draining','revoked')),
  generation INTEGER NOT NULL DEFAULT 1, cert_fingerprint TEXT, cert_expires_at INTEGER,
  last_seen_at INTEGER, protocol INTEGER, version TEXT, capabilities TEXT NOT NULL DEFAULT '{}',
  capacity TEXT NOT NULL DEFAULT '{}', labels TEXT NOT NULL DEFAULT '{}'
);
CREATE UNIQUE INDEX IF NOT EXISTS nodes_one_local ON nodes(kind) WHERE kind='local';
CREATE TABLE IF NOT EXISTS node_inventory (
  node_id TEXT PRIMARY KEY REFERENCES nodes(id) ON DELETE CASCADE,
  node_generation INTEGER NOT NULL, observed_at INTEGER NOT NULL,
  entries TEXT NOT NULL, unexpected INTEGER NOT NULL, upgrade_key_id TEXT NOT NULL, services INTEGER NOT NULL, archives INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS node_enrollments (
  token_digest TEXT PRIMARY KEY, node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  created_at INTEGER NOT NULL, expires_at INTEGER NOT NULL, consumed_at INTEGER, created_actor TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS node_workspaces (
  node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE, PRIMARY KEY(node_id,workspace_id)
);
CREATE TABLE IF NOT EXISTS placement_policies (
  workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  target_kind TEXT NOT NULL CHECK(target_kind IN ('workspace','environment','service')),
  target_id TEXT NOT NULL, revision INTEGER NOT NULL, selector TEXT NOT NULL,
  requirements TEXT NOT NULL, preferred_node_id TEXT REFERENCES nodes(id),
  PRIMARY KEY(workspace_id,target_kind,target_id)
);
CREATE TABLE IF NOT EXISTS workload_placements (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  target_kind TEXT NOT NULL CHECK(target_kind IN ('deployment','build','service','volume')),
  target_id TEXT NOT NULL, node_id TEXT NOT NULL REFERENCES nodes(id), generation INTEGER NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('reserved','assigned','fencing','released')),
  reservation TEXT NOT NULL DEFAULT '{}', last_observed_at INTEGER, UNIQUE(target_kind,target_id,generation)
);
CREATE UNIQUE INDEX IF NOT EXISTS placement_held ON workload_placements(target_kind,target_id) WHERE state!='released';
CREATE INDEX IF NOT EXISTS placement_by_node ON workload_placements(node_id,state);
CREATE TABLE IF NOT EXISTS node_commands (
  id TEXT PRIMARY KEY, node_id TEXT NOT NULL REFERENCES nodes(id),
  placement_id TEXT REFERENCES workload_placements(id) ON DELETE SET NULL, node_generation INTEGER NOT NULL,
  operation TEXT NOT NULL, payload TEXT NOT NULL, result TEXT, state TEXT NOT NULL,
  created_at INTEGER NOT NULL, deadline_at INTEGER NOT NULL, observed_at INTEGER
);
CREATE INDEX IF NOT EXISTS node_commands_delivery ON node_commands(node_id,state,deadline_at);
CREATE TABLE IF NOT EXISTS users(id TEXT PRIMARY KEY, username TEXT UNIQUE NOT NULL, password TEXT NOT NULL, must_change_password INTEGER NOT NULL DEFAULT 0, display_name TEXT NOT NULL DEFAULT '', email TEXT NOT NULL DEFAULT '');
CREATE TABLE IF NOT EXISTS secret_versions (
  id TEXT PRIMARY KEY, workspace_id TEXT REFERENCES records(id) ON DELETE RESTRICT,
  purpose TEXT NOT NULL, key_id TEXT NOT NULL, nonce BLOB NOT NULL,
  ciphertext BLOB NOT NULL, created_at INTEGER NOT NULL, revoked_at INTEGER
);
CREATE TABLE IF NOT EXISTS github_app_registration (
  id INTEGER PRIMARY KEY CHECK(id=1), app_id INTEGER NOT NULL UNIQUE,
  client_id TEXT NOT NULL, slug TEXT NOT NULL, private_key_id TEXT NOT NULL REFERENCES secret_versions(id),
  webhook_secret_id TEXT NOT NULL REFERENCES secret_versions(id),
  client_secret_id TEXT REFERENCES secret_versions(id), updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS github_app_manifest_attempts (
  state_digest TEXT PRIMARY KEY, session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
  workspace_id TEXT REFERENCES records(id) ON DELETE CASCADE, expires_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS github_integrations (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id),
  registration_id INTEGER NOT NULL REFERENCES github_app_registration(id), installation_id INTEGER NOT NULL,
  account_id INTEGER NOT NULL, account_login TEXT NOT NULL, account_type TEXT NOT NULL,
  status TEXT NOT NULL CHECK(status IN ('active','suspended','revoked','permissions','disconnected')),
  metadata TEXT NOT NULL DEFAULT '{}', verified_at INTEGER, connected_at INTEGER NOT NULL,
  connected_by TEXT REFERENCES users(id) ON DELETE SET NULL, connected_actor TEXT NOT NULL,
  UNIQUE(registration_id,installation_id), UNIQUE(id,workspace_id)
);
CREATE INDEX IF NOT EXISTS github_integrations_workspace ON github_integrations(workspace_id,status);
CREATE TABLE IF NOT EXISTS github_connect_attempts (
  state_digest TEXT PRIMARY KEY, id TEXT NOT NULL UNIQUE,
  workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  actor_id TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  phase TEXT NOT NULL, verified_installation_id INTEGER, verifier_id TEXT REFERENCES secret_versions(id),
  integration_id TEXT, error TEXT NOT NULL DEFAULT '', expires_at INTEGER NOT NULL, consumed_at INTEGER,
  FOREIGN KEY(integration_id,workspace_id) REFERENCES github_integrations(id,workspace_id)
);
CREATE TABLE IF NOT EXISTS github_repositories (
  integration_id TEXT NOT NULL REFERENCES github_integrations(id) ON DELETE CASCADE,
  repository_id INTEGER NOT NULL, full_name TEXT NOT NULL, default_branch TEXT NOT NULL,
  private INTEGER NOT NULL DEFAULT 0 CHECK(private IN (0,1)),
  available INTEGER NOT NULL CHECK(available IN (0,1)), verified_at INTEGER,
  PRIMARY KEY(integration_id,repository_id)
);
CREATE TABLE IF NOT EXISTS project_sources (
  project_id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL,
  kind TEXT NOT NULL CHECK(kind IN ('github','git','archive')),
  integration_id TEXT, repository_id INTEGER, repository_name TEXT, git_url TEXT,
  git_secret_id TEXT REFERENCES secret_versions(id), archive_id TEXT,
  webhook_secret_id TEXT REFERENCES secret_versions(id), default_ref TEXT, filters TEXT NOT NULL DEFAULT '{}',
  FOREIGN KEY(project_id,workspace_id) REFERENCES records(id,parent) ON DELETE CASCADE,
  FOREIGN KEY(integration_id,workspace_id) REFERENCES github_integrations(id,workspace_id),
  FOREIGN KEY(integration_id,repository_id) REFERENCES github_repositories(integration_id,repository_id),
  CHECK((kind='github' AND integration_id IS NOT NULL AND repository_id IS NOT NULL AND repository_name IS NOT NULL AND git_url IS NULL AND archive_id IS NULL AND git_secret_id IS NULL)
     OR (kind='git' AND git_url IS NOT NULL AND integration_id IS NULL AND repository_id IS NULL AND archive_id IS NULL)
     OR (kind='archive' AND archive_id IS NOT NULL AND integration_id IS NULL AND repository_id IS NULL AND git_url IS NULL AND git_secret_id IS NULL))
);
CREATE INDEX IF NOT EXISTS project_github_repo ON project_sources(integration_id,repository_id) WHERE kind='github';
CREATE TABLE IF NOT EXISTS github_deliveries (
  delivery_id TEXT PRIMARY KEY, installation_id INTEGER NOT NULL, repository_id INTEGER,
  event TEXT NOT NULL, payload TEXT NOT NULL, received_at INTEGER NOT NULL,
  state TEXT NOT NULL CHECK(state IN ('queued','processing','processed','failed')),
  attempts INTEGER NOT NULL DEFAULT 0, retry_at INTEGER, lease_until INTEGER, error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS github_delivery_pending ON github_deliveries(state,retry_at);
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
CREATE TABLE IF NOT EXISTS workspace_domains(
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  name TEXT NOT NULL UNIQUE,
  verified INTEGER NOT NULL DEFAULT 0,
  verification_token TEXT NOT NULL DEFAULT '',
  verified_at TEXT NOT NULL DEFAULT '',
  created TEXT NOT NULL, created_by TEXT NOT NULL, UNIQUE(id,workspace_id)
);
CREATE TABLE IF NOT EXISTS domain_policies(
  domain_id TEXT NOT NULL REFERENCES workspace_domains(id) ON DELETE CASCADE,
  coverage TEXT NOT NULL CHECK(coverage IN ('apex','descendants')),
  policy TEXT NOT NULL CHECK(policy IN ('all','selected','restricted')),
  PRIMARY KEY(domain_id,coverage)
);
CREATE TABLE IF NOT EXISTS domain_grants(
  id TEXT PRIMARY KEY, domain_id TEXT NOT NULL, coverage TEXT NOT NULL,
  workspace_id TEXT NOT NULL, project_id TEXT NOT NULL, environment_id TEXT,
  pattern_kind TEXT NOT NULL CHECK(pattern_kind IN ('zone','host','wildcard','namespace')),
  pattern TEXT NOT NULL DEFAULT '',
  FOREIGN KEY(domain_id,workspace_id) REFERENCES workspace_domains(id,workspace_id) ON DELETE CASCADE,
  FOREIGN KEY(domain_id,coverage) REFERENCES domain_policies(domain_id,coverage) ON DELETE CASCADE,
  FOREIGN KEY(project_id,workspace_id) REFERENCES records(id,parent) ON DELETE CASCADE,
  FOREIGN KEY(environment_id,project_id) REFERENCES environments(id,project_id) ON DELETE CASCADE,
  CHECK((pattern_kind='zone')=(pattern=''))
);
CREATE UNIQUE INDEX IF NOT EXISTS domain_grant_key ON domain_grants(domain_id,coverage,project_id,coalesce(environment_id,''),pattern_kind,pattern);
CREATE INDEX IF NOT EXISTS domain_grant_project ON domain_grants(project_id,workspace_id);
CREATE TABLE IF NOT EXISTS host_claims(
  host TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id),
  target_kind TEXT NOT NULL CHECK(target_kind IN ('environment','recipe_app')),
  target_id TEXT NOT NULL, created_at INTEGER NOT NULL,
  admin_bypass INTEGER NOT NULL DEFAULT 0 CHECK(admin_bypass IN (0,1)),
  UNIQUE(host,target_id)
);
CREATE INDEX IF NOT EXISTS host_claim_target ON host_claims(target_id);
CREATE TABLE IF NOT EXISTS environment_routes(
  id TEXT PRIMARY KEY, source_route_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  host TEXT NOT NULL, path_prefix TEXT NOT NULL,
  FOREIGN KEY(host,environment_id) REFERENCES host_claims(host,target_id), UNIQUE(host,path_prefix)
);
CREATE TRIGGER IF NOT EXISTS environment_route_release AFTER DELETE ON environment_routes BEGIN
  DELETE FROM host_claims WHERE host=OLD.host AND target_kind='environment' AND target_id=OLD.environment_id
    AND NOT EXISTS (SELECT 1 FROM environment_routes WHERE host=OLD.host);
END;
CREATE TABLE IF NOT EXISTS certificates(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL, private_key TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS acme_accounts(directory TEXT PRIMARY KEY, private_key TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS services(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS recipe_apps(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TRIGGER IF NOT EXISTS recipe_app_release AFTER DELETE ON recipe_apps BEGIN
  DELETE FROM host_claims WHERE target_kind='recipe_app' AND target_id=OLD.id;
END;
CREATE TABLE IF NOT EXISTS connections(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS networks(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS volumes(id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, body TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS backup_destinations (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id), name TEXT COLLATE NOCASE NOT NULL,
  kind TEXT NOT NULL CHECK(kind IN ('local','s3','sftp')), config TEXT NOT NULL,
  credential_id TEXT REFERENCES secret_versions(id), enabled INTEGER NOT NULL DEFAULT 1,
  verified_at INTEGER, last_error TEXT NOT NULL DEFAULT '', created_at INTEGER NOT NULL,
  UNIQUE(workspace_id,name), UNIQUE(id,workspace_id)
);
CREATE TABLE IF NOT EXISTS backup_targets (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id), environment_id TEXT,
  kind TEXT NOT NULL CHECK(kind IN ('managed_service','volume')), resource_id TEXT NOT NULL,
  adapter TEXT NOT NULL, config TEXT NOT NULL DEFAULT '{}',
  FOREIGN KEY(environment_id,workspace_id) REFERENCES environments(id,workspace_id), UNIQUE(id,workspace_id)
);
CREATE UNIQUE INDEX IF NOT EXISTS backup_target_scope ON backup_targets(workspace_id,kind,resource_id,coalesce(environment_id,''));
CREATE TABLE IF NOT EXISTS backup_policies (
  id TEXT PRIMARY KEY, target_id TEXT NOT NULL, workspace_id TEXT NOT NULL, destination_id TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1, schedule TEXT, next_due INTEGER, keep_count INTEGER NOT NULL CHECK(keep_count>0),
  keep_days INTEGER NOT NULL CHECK(keep_days>0), before_deploy TEXT NOT NULL DEFAULT 'off'
    CHECK(before_deploy IN ('off','advisory','required')),
  consistency TEXT NOT NULL CHECK(consistency IN ('paused','stopped')),
  verify_mode TEXT NOT NULL CHECK(verify_mode IN ('size','full')), settings TEXT NOT NULL DEFAULT '{}',
  FOREIGN KEY(target_id,workspace_id) REFERENCES backup_targets(id,workspace_id) ON DELETE CASCADE,
  FOREIGN KEY(destination_id,workspace_id) REFERENCES backup_destinations(id,workspace_id), UNIQUE(target_id)
);
CREATE INDEX IF NOT EXISTS backup_policy_due ON backup_policies(enabled,next_due);
CREATE TABLE IF NOT EXISTS backup_runs (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, destination_id TEXT NOT NULL, target_id TEXT, policy_id TEXT,
  target_snapshot TEXT NOT NULL, deployment_id TEXT, trigger TEXT NOT NULL CHECK(trigger IN ('manual','schedule','deploy','import')),
  idempotency_key TEXT UNIQUE,
  state TEXT NOT NULL CHECK(state IN ('queued','capturing','uploading','verifying','completed','failed','deleting')),
  object_key TEXT, staging_key TEXT, upload_id TEXT, manifest TEXT, digest TEXT,
  size_bytes INTEGER, pinned INTEGER NOT NULL DEFAULT 0, created_at INTEGER NOT NULL,
  verified_at INTEGER, finished_at INTEGER, attempt INTEGER NOT NULL DEFAULT 0,
  retry_at INTEGER, lease_until INTEGER, error_code TEXT, error TEXT NOT NULL DEFAULT '', actor TEXT NOT NULL DEFAULT '',
  FOREIGN KEY(destination_id,workspace_id) REFERENCES backup_destinations(id,workspace_id),
  UNIQUE(id,workspace_id), UNIQUE(destination_id,object_key)
);
CREATE INDEX IF NOT EXISTS backup_runs_catalog ON backup_runs(workspace_id,created_at DESC,id);
CREATE INDEX IF NOT EXISTS backup_runs_queue ON backup_runs(state,retry_at);
CREATE INDEX IF NOT EXISTS backup_runs_target ON backup_runs(target_id,created_at DESC);
CREATE TABLE IF NOT EXISTS restore_runs (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL, backup_id TEXT NOT NULL,
  target_id TEXT, target_snapshot TEXT NOT NULL, scratch_volume_id TEXT, old_volume_id TEXT,
  state TEXT NOT NULL CHECK(state IN ('queued','verifying','restoring','validating','switching','completed','failed','unknown')),
  attempt INTEGER NOT NULL DEFAULT 0, actor TEXT NOT NULL, error_code TEXT, error TEXT NOT NULL DEFAULT '',
  created_at INTEGER NOT NULL, finished_at INTEGER, lease_until INTEGER, confirmed_at INTEGER,
  FOREIGN KEY(backup_id,workspace_id) REFERENCES backup_runs(id,workspace_id),
  FOREIGN KEY(target_id,workspace_id) REFERENCES backup_targets(id,workspace_id)
);
CREATE INDEX IF NOT EXISTS restore_runs_catalog ON restore_runs(workspace_id,created_at DESC,id);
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
CREATE TABLE IF NOT EXISTS workspace_env_groups (
  id TEXT PRIMARY KEY, workspace_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  name TEXT COLLATE NOCASE NOT NULL, UNIQUE(workspace_id,name), UNIQUE(id,workspace_id)
);
CREATE TABLE IF NOT EXISTS workspace_env_group_values (
  group_id TEXT NOT NULL REFERENCES workspace_env_groups(id) ON DELETE CASCADE,
  name TEXT NOT NULL, ciphertext BLOB NOT NULL, PRIMARY KEY(group_id,name)
);
CREATE TABLE IF NOT EXISTS environment_copied_env_values (
  environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  scope TEXT NOT NULL CHECK(scope IN ('build','runtime')), name TEXT NOT NULL,
  ciphertext BLOB NOT NULL, PRIMARY KEY(environment_id,scope,name)
);
CREATE TABLE IF NOT EXISTS environment_env_groups (
  environment_id TEXT NOT NULL, group_id TEXT NOT NULL, workspace_id TEXT NOT NULL,
  position INTEGER NOT NULL, PRIMARY KEY(environment_id,group_id), UNIQUE(environment_id,position),
  FOREIGN KEY(environment_id,workspace_id) REFERENCES environments(id,workspace_id) ON DELETE CASCADE,
  FOREIGN KEY(group_id,workspace_id) REFERENCES workspace_env_groups(id,workspace_id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS environment_env_group_affects ON environment_env_groups(group_id);
CREATE TRIGGER IF NOT EXISTS environment_group_unlink_on_move BEFORE UPDATE OF workspace_id ON environments
WHEN OLD.workspace_id != NEW.workspace_id BEGIN
  DELETE FROM environment_env_groups WHERE environment_id=OLD.id;
  DELETE FROM environment_copied_env_values WHERE environment_id=OLD.id;
END;
CREATE TABLE IF NOT EXISTS deployment_protection (
  project_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  environment_id TEXT REFERENCES environments(id) ON DELETE CASCADE,
  config TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS deployment_protection_scope ON deployment_protection(project_id,COALESCE(environment_id,''));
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
CREATE TABLE IF NOT EXISTS deployment_env_group_values (
  deployment_id TEXT PRIMARY KEY REFERENCES environment_deployments(id) ON DELETE CASCADE,
  workspace_id TEXT NOT NULL, ciphertext BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS active_environment_deployments (
  environment_id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL,
  FOREIGN KEY(deployment_id,environment_id) REFERENCES environment_deployments(id,environment_id)
);
CREATE TABLE IF NOT EXISTS environment_canaries (
  environment_id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL,
  policy TEXT NOT NULL,
  FOREIGN KEY(deployment_id,environment_id) REFERENCES environment_deployments(id,environment_id) ON DELETE CASCADE
);
CREATE TABLE IF NOT EXISTS deployment_outputs (
  id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL REFERENCES environment_deployments(id) ON DELETE CASCADE,
  logical_key TEXT NOT NULL, replica INTEGER NOT NULL DEFAULT 0, kind TEXT NOT NULL CHECK(kind IN ('container','static')),
  runtime_id TEXT, image_digest TEXT, health TEXT NOT NULL, endpoints TEXT NOT NULL DEFAULT '[]',
  UNIQUE(deployment_id,logical_key,replica)
);
CREATE TABLE IF NOT EXISTS deployment_hook_specs (
  id TEXT PRIMARY KEY, environment_id TEXT NOT NULL REFERENCES environments(id) ON DELETE CASCADE,
  phase TEXT NOT NULL CHECK(phase IN ('pre_deploy','release','post_deploy')), ordinal INTEGER NOT NULL,
  spec TEXT NOT NULL, UNIQUE(environment_id,phase,ordinal)
);
CREATE TABLE IF NOT EXISTS deployment_hook_runs (
  id TEXT PRIMARY KEY, deployment_id TEXT NOT NULL REFERENCES environment_deployments(id) ON DELETE CASCADE,
  logical_key TEXT NOT NULL, attempt INTEGER NOT NULL CHECK(attempt>0),
  state TEXT NOT NULL CHECK(state IN ('queued','running','succeeded','failed','timed_out','unknown','abandoned')),
  spec TEXT NOT NULL, exit_code INTEGER, error_code TEXT NOT NULL DEFAULT '',
  logs TEXT NOT NULL DEFAULT '', started_at INTEGER, ended_at INTEGER, decision TEXT NOT NULL DEFAULT '',
  fenced INTEGER NOT NULL DEFAULT 0,
  UNIQUE(deployment_id,logical_key,attempt)
);
CREATE TABLE IF NOT EXISTS execution_locks (
  resource_kind TEXT NOT NULL CHECK(resource_kind IN ('environment','service','volume')),
  resource_id TEXT NOT NULL, operation_id TEXT NOT NULL, fencing_generation INTEGER NOT NULL,
  acquired_at INTEGER NOT NULL, lease_until INTEGER NOT NULL, PRIMARY KEY(resource_kind,resource_id)
);
CREATE TABLE IF NOT EXISTS observability_policies (
  scope_kind TEXT NOT NULL CHECK(scope_kind IN ('platform','workspace')),
  scope_id TEXT NOT NULL, settings TEXT NOT NULL, version INTEGER NOT NULL,
  export_secret_id TEXT REFERENCES secret_versions(id), PRIMARY KEY(scope_kind,scope_id)
);
CREATE TABLE IF NOT EXISTS metric_series (
  id INTEGER PRIMARY KEY, scope_kind TEXT NOT NULL CHECK(scope_kind IN ('environment','service','node')),
  scope_id TEXT NOT NULL, workspace_id TEXT REFERENCES records(id) ON DELETE CASCADE,
  metric TEXT NOT NULL, labels_key TEXT NOT NULL, labels TEXT NOT NULL, last_at INTEGER NOT NULL,
  UNIQUE(scope_kind,scope_id,metric,labels_key), CHECK((scope_kind='node')=(workspace_id IS NULL))
);
CREATE TABLE IF NOT EXISTS metric_rollups (
  series_id INTEGER NOT NULL REFERENCES metric_series(id) ON DELETE CASCADE,
  resolution_s INTEGER NOT NULL CHECK(resolution_s IN (60,3600)), start_at INTEGER NOT NULL,
  n INTEGER NOT NULL, sum REAL NOT NULL, min REAL, max REAL, histogram BLOB,
  partial INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(series_id,resolution_s,start_at)
);
CREATE INDEX IF NOT EXISTS metric_expiry ON metric_rollups(resolution_s,start_at,series_id);
CREATE TABLE IF NOT EXISTS metric_watermarks (
  producer_id TEXT NOT NULL, generation INTEGER NOT NULL, sequence INTEGER NOT NULL,
  updated_at INTEGER NOT NULL, PRIMARY KEY(producer_id,generation)
);
CREATE TABLE IF NOT EXISTS metric_rollup_progress (
  series_id INTEGER NOT NULL REFERENCES metric_series(id) ON DELETE CASCADE,
  resolution_s INTEGER NOT NULL, complete_before INTEGER NOT NULL, PRIMARY KEY(series_id,resolution_s)
);
CREATE TABLE IF NOT EXISTS log_streams (
  id TEXT PRIMARY KEY, workspace_id TEXT REFERENCES records(id) ON DELETE CASCADE,
  environment_id TEXT REFERENCES environments(id) ON DELETE CASCADE,
  deployment_id TEXT REFERENCES environment_deployments(id) ON DELETE CASCADE,
  hook_run_id TEXT REFERENCES deployment_hook_runs(id), service_id TEXT,
  node_id TEXT, source TEXT NOT NULL, logical_key TEXT, created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS log_stream_target ON log_streams(environment_id,deployment_id,created_at DESC);
CREATE TABLE IF NOT EXISTS log_chunks (
  stream_id TEXT NOT NULL REFERENCES log_streams(id) ON DELETE CASCADE,
  sequence INTEGER NOT NULL, first_at_ms INTEGER NOT NULL, last_at_ms INTEGER NOT NULL,
  byte_count INTEGER NOT NULL, payload BLOB NOT NULL, truncated INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(stream_id,sequence)
);
CREATE INDEX IF NOT EXISTS log_expiry ON log_chunks(last_at_ms,stream_id);
CREATE TABLE IF NOT EXISTS container_oom_events (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  project_id TEXT NOT NULL REFERENCES records(id) ON DELETE CASCADE,
  environment_id TEXT, app_id TEXT NOT NULL, deployment_id TEXT, container TEXT NOT NULL,
  exit_code INTEGER NOT NULL, memory_limit_bytes INTEGER NOT NULL DEFAULT 0,
  finished_at TEXT NOT NULL, detected_at INTEGER NOT NULL,
  UNIQUE(container,finished_at)
);
CREATE INDEX IF NOT EXISTS container_oom_project ON container_oom_events(project_id,detected_at DESC);
CREATE TRIGGER IF NOT EXISTS container_oom_prune AFTER INSERT ON container_oom_events BEGIN
    DELETE FROM container_oom_events WHERE project_id=NEW.project_id AND id < (
        SELECT id FROM container_oom_events WHERE project_id=NEW.project_id ORDER BY id DESC LIMIT 1 OFFSET 199
    );
END;
CREATE TRIGGER IF NOT EXISTS observability_workspace_delete AFTER DELETE ON records WHEN OLD.kind='workspaces'
BEGIN
  DELETE FROM observability_policies WHERE scope_kind='workspace' AND scope_id=OLD.id;
END;
`
