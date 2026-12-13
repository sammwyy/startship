package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func isMigratableSchemaVersion(version string) bool {
	switch version {
	case "", "1", "2", "3", "4", "5", "6", "7", "8":
		return true
	default:
		return false
	}
}

func backupDatabase(db *sql.DB, dbPath string) (string, error) {
	now := time.Now().UTC()
	base := fmt.Sprintf("%s.pre-v%s-%s", dbPath, schemaVersion, now.Format("20060102-150405"))
	backupPath := base + ".bak"
	for attempt := 0; ; attempt++ {
		if _, err := os.Stat(backupPath); os.IsNotExist(err) {
			break
		}
		backupPath = fmt.Sprintf("%s-%d.bak", base, now.UnixNano()+int64(attempt))
	}
	if _, err := db.Exec("VACUUM INTO ?", backupPath); err != nil {
		return "", fmt.Errorf("create pre-migration database backup %q: %w", backupPath, err)
	}
	if err := os.Chmod(backupPath, 0600); err != nil {
		return "", fmt.Errorf("set permissions on pre-migration database backup %q: %w", backupPath, err)
	}
	return backupPath, nil
}

type sqlQuerier interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

func tableExists(q sqlQuerier, name string) (bool, error) {
	var exists bool
	err := q.QueryRow("SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name=?)", name).Scan(&exists)
	return exists, err
}

func tableColumns(q sqlQuerier, table string) (map[string]bool, error) {
	rows, err := q.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cols := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, colType string
		var notNull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &colType, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols[name] = true
	}
	return cols, rows.Err()
}

func hasColumn(q sqlQuerier, table, column string) (bool, error) {
	exists, err := tableExists(q, table)
	if err != nil || !exists {
		return false, err
	}
	cols, err := tableColumns(q, table)
	if err != nil {
		return false, err
	}
	return cols[column], nil
}

func hasAllColumns(q sqlQuerier, table string, required ...string) (bool, error) {
	exists, err := tableExists(q, table)
	if err != nil || !exists {
		return false, err
	}
	cols, err := tableColumns(q, table)
	if err != nil {
		return false, err
	}
	for _, col := range required {
		if !cols[col] {
			return false, nil
		}
	}
	return true, nil
}

func tableHasRows(q sqlQuerier, table string) (bool, error) {
	exists, err := tableExists(q, table)
	if err != nil || !exists {
		return false, err
	}
	var has bool
	err = q.QueryRow("SELECT EXISTS (SELECT 1 FROM " + table + ")").Scan(&has)
	return has, err
}

func recordExists(q sqlQuerier, id string) (bool, error) {
	if id == "" {
		return false, nil
	}
	var exists bool
	err := q.QueryRow("SELECT EXISTS (SELECT 1 FROM records WHERE id=?)", id).Scan(&exists)
	return exists, err
}

type legacyWorkspaceDomain struct {
	id          string
	workspaceID string
	name        string
	apex        int
	subdomains  int
	created     string
	createdBy   string
}

func readLegacyWorkspaceDomains(tx *sql.Tx) ([]legacyWorkspaceDomain, bool, error) {
	hasApex, err := hasColumn(tx, "workspace_domains", "apex")
	if err != nil || !hasApex {
		return nil, false, err
	}
	rows, err := tx.Query("SELECT id, workspace_id, name, apex, subdomains, created, created_by FROM workspace_domains")
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var domains []legacyWorkspaceDomain
	for rows.Next() {
		var d legacyWorkspaceDomain
		if err := rows.Scan(&d.id, &d.workspaceID, &d.name, &d.apex, &d.subdomains, &d.created, &d.createdBy); err != nil {
			return nil, false, err
		}
		domains = append(domains, d)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if _, err := tx.Exec("DROP TABLE workspace_domains"); err != nil {
		return nil, false, err
	}
	return domains, true, nil
}

func dropLegacyGitHubTables(tx *sql.Tx) error {
	legacyDeliveries, err := hasColumn(tx, "github_deliveries", "hook_id")
	if err != nil {
		return err
	}
	legacyApps, err := tableExists(tx, "github_apps")
	if err != nil {
		return err
	}
	if !legacyDeliveries && !legacyApps {
		return nil
	}
	for _, stmt := range []string{
		"DROP TRIGGER IF EXISTS github_app_cleanup",
		"DROP TRIGGER IF EXISTS github_user_cleanup",
		"DROP TABLE IF EXISTS github_deliveries",
		"DROP TABLE IF EXISTS github_installations",
		"DROP TABLE IF EXISTS github_setup",
		"DROP TABLE IF EXISTS github_apps",
	} {
		if _, err := tx.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func listRecordsInTx(tx *sql.Tx, kind string) ([]Record, error) {
	rows, err := tx.Query("SELECT kind,owner,parent,body FROM records WHERE kind=? ORDER BY rowid", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Record
	for rows.Next() {
		r, err := readRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func migrateToV5(tx *sql.Tx) error {
	if err := dropLegacyGitHubTables(tx); err != nil {
		return fmt.Errorf("drop legacy github tables: %w", err)
	}
	legacyDomains, hadLegacyDomains, err := readLegacyWorkspaceDomains(tx)
	if err != nil {
		return fmt.Errorf("read legacy workspace_domains: %w", err)
	}
	if _, err := tx.Exec(v8Schema); err != nil {
		return fmt.Errorf("apply v5 schema: %w", err)
	}
	if hadLegacyDomains {
		if err := restoreWorkspaceDomains(tx, legacyDomains); err != nil {
			return fmt.Errorf("restore workspace_domains: %w", err)
		}
	}
	if _, err := tx.Exec(`INSERT INTO nodes(id,name,kind,state) VALUES('local','Local host','local','ready') ON CONFLICT(id) DO NOTHING`); err != nil {
		return fmt.Errorf("ensure local node: %w", err)
	}
	now := time.Now().UTC().Unix()
	projects, prodEnvs, err := backfillProjects(tx, now)
	if err != nil {
		return fmt.Errorf("backfill projects: %w", err)
	}
	previews, err := backfillPreviews(tx, projects, now)
	if err != nil {
		return fmt.Errorf("backfill previews: %w", err)
	}
	appsByID, err := backfillDeployments(tx, projects, previews, prodEnvs, now)
	if err != nil {
		return fmt.Errorf("backfill deployments: %w", err)
	}
	if err := backfillRoutesAndClaims(tx, projects, appsByID, prodEnvs, now); err != nil {
		return fmt.Errorf("backfill routes and claims: %w", err)
	}
	if err := repairRouteState(tx); err != nil {
		return fmt.Errorf("repair routes: %w", err)
	}
	return nil
}

func migrateToV8(tx *sql.Tx) error {
	if _, err := tx.Exec(v8Schema); err != nil {
		return fmt.Errorf("apply v8 schema: %w", err)
	}
	return nil
}

func migrateToV9(tx *sql.Tx) error {
	if _, err := tx.Exec(routingRulesSchema); err != nil {
		return fmt.Errorf("apply v9 schema: %w", err)
	}
	if _, err := tx.Exec("INSERT INTO settings(key,value) VALUES ('schema_version',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", schemaVersion); err != nil {
		return fmt.Errorf("record schema_version: %w", err)
	}
	return nil
}

func migrateToV6(tx *sql.Tx) error {
	if _, err := tx.Exec(v8Schema); err != nil {
		return fmt.Errorf("apply v6 schema: %w", err)
	}
	addCols := []struct {
		name string
		ddl  string
	}{
		{"verified", "ALTER TABLE workspace_domains ADD COLUMN verified INTEGER NOT NULL DEFAULT 0"},
		{"verification_token", "ALTER TABLE workspace_domains ADD COLUMN verification_token TEXT NOT NULL DEFAULT ''"},
		{"verified_at", "ALTER TABLE workspace_domains ADD COLUMN verified_at TEXT NOT NULL DEFAULT ''"},
	}
	for _, col := range addCols {
		ok, err := hasColumn(tx, "workspace_domains", col.name)
		if err != nil {
			return fmt.Errorf("inspect workspace_domains.%s: %w", col.name, err)
		}
		if !ok {
			if _, err := tx.Exec(col.ddl); err != nil {
				return fmt.Errorf("add workspace_domains.%s: %w", col.name, err)
			}
		}
	}
	rows, err := tx.Query("SELECT id FROM workspace_domains WHERE verification_token=''")
	if err != nil {
		return fmt.Errorf("scan workspace_domains tokens: %w", err)
	}
	var missingTokenIDs []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return fmt.Errorf("scan workspace_domains id: %w", err)
		}
		missingTokenIDs = append(missingTokenIDs, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range missingTokenIDs {
		if _, err := tx.Exec("UPDATE workspace_domains SET verification_token=? WHERE id=?", RandomID()[:32], id); err != nil {
			return fmt.Errorf("backfill verification_token for %s: %w", id, err)
		}
	}
	return nil
}

func migrateToV7(tx *sql.Tx) error {
	if _, err := tx.Exec(v8Schema); err != nil {
		return fmt.Errorf("apply v7 schema: %w", err)
	}
	ok, err := hasColumn(tx, "host_claims", "admin_bypass")
	if err != nil {
		return fmt.Errorf("inspect host_claims.admin_bypass: %w", err)
	}
	if !ok {
		if _, err := tx.Exec("ALTER TABLE host_claims ADD COLUMN admin_bypass INTEGER NOT NULL DEFAULT 0 CHECK(admin_bypass IN (0,1))"); err != nil {
			return fmt.Errorf("add host_claims.admin_bypass: %w", err)
		}
	}
	if err := repairRouteState(tx); err != nil {
		return fmt.Errorf("repair routes: %w", err)
	}
	return nil
}

func restoreWorkspaceDomains(tx *sql.Tx, domains []legacyWorkspaceDomain) error {
	for _, d := range domains {
		ok, err := recordExists(tx, d.workspaceID)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if _, err := tx.Exec(
			"INSERT INTO workspace_domains(id,workspace_id,name,created,created_by) VALUES(?,?,?,?,?) ON CONFLICT(id) DO NOTHING",
			d.id, d.workspaceID, d.name, d.created, d.createdBy,
		); err != nil {
			return err
		}
		if d.apex != 0 {
			if _, err := tx.Exec("INSERT INTO domain_policies(domain_id,coverage,policy) VALUES(?,'apex','all') ON CONFLICT DO NOTHING", d.id); err != nil {
				return err
			}
		}
		if d.subdomains != 0 {
			if _, err := tx.Exec("INSERT INTO domain_policies(domain_id,coverage,policy) VALUES(?,'descendants','all') ON CONFLICT DO NOTHING", d.id); err != nil {
				return err
			}
		}
	}
	return nil
}

func backfillProjects(tx *sql.Tx, now int64) (map[string]Record, map[string]string, error) {
	list, err := listRecordsInTx(tx, "projects")
	if err != nil {
		return nil, nil, err
	}
	projects := make(map[string]Record, len(list))
	prodEnvs := make(map[string]string, len(list))
	for _, p := range list {
		if p.Parent == "" && p.WorkspaceID != "" {
			p.Parent = p.WorkspaceID
			if _, err := tx.Exec("UPDATE records SET parent=? WHERE id=?", p.Parent, p.ID); err != nil {
				return nil, nil, err
			}
		}
		wsExists, err := recordExists(tx, p.Parent)
		if err != nil {
			return nil, nil, err
		}
		if !wsExists {
			continue
		}
		projects[p.ID] = p

		var envID string
		err = tx.QueryRow("SELECT id FROM environments WHERE project_id=? AND production=1 AND state!='archived'", p.ID).Scan(&envID)
		if err == sql.ErrNoRows {
			createdAt := now
			if !p.Created.IsZero() {
				createdAt = p.Created.Unix()
			}
			envID = RandomID()
			if err := createEnvironment(tx, Environment{
				ID:          envID,
				ProjectID:   p.ID,
				WorkspaceID: p.Parent,
				Name:        "Production",
				Kind:        "persistent",
				Production:  true,
				RefKind:     "default",
				AutoDeploy:  p.AutoDeploy,
				State:       "enabled",
				CreatedAt:   createdAt,
			}); err != nil {
				return nil, nil, err
			}
		} else if err != nil {
			return nil, nil, err
		}
		prodEnvs[p.ID] = envID

		if _, err := tx.Exec("INSERT INTO project_deploy_strategies(project_id,kind,config) VALUES(?,'standard','{}') ON CONFLICT(project_id) DO NOTHING", p.ID); err != nil {
			return nil, nil, err
		}

		if err := backfillProjectSource(tx, p); err != nil {
			return nil, nil, err
		}
	}
	return projects, prodEnvs, nil
}

func backfillProjectSource(tx *sql.Tx, p Record) error {
	var hasSource bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM project_sources WHERE project_id=?)", p.ID).Scan(&hasSource); err != nil || hasSource {
		return err
	}
	updatedBody := false
	if p.GitHub != nil {
		validGitHub := false
		if p.GitHub.IntegrationID != "" {
			var hasInteg, hasRepo bool
			if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM github_integrations WHERE id=? AND workspace_id=?)", p.GitHub.IntegrationID, p.Parent).Scan(&hasInteg); err != nil {
				return err
			}
			if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM github_repositories WHERE integration_id=? AND repository_id=?)", p.GitHub.IntegrationID, p.GitHub.RepositoryID).Scan(&hasRepo); err != nil {
				return err
			}
			validGitHub = hasInteg && hasRepo
		}
		if !validGitHub {
			if p.GitURL == "" && p.GitHub.Repository != "" {
				p.GitURL = "https://github.com/" + p.GitHub.Repository + ".git"
			}
			p.GitHub = nil
			updatedBody = true
		}
	}
	if updatedBody {
		b, err := json.Marshal(p)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE records SET body=? WHERE id=?", string(b), p.ID); err != nil {
			return err
		}
	}
	return SaveProjectSource(tx, p)
}

func backfillPreviews(tx *sql.Tx, projects map[string]Record, now int64) (map[string]Record, error) {
	list, err := listRecordsInTx(tx, "previews")
	if err != nil {
		return nil, err
	}
	previews := make(map[string]Record, len(list))
	for _, preview := range list {
		projectID := preview.ProjectID
		if projectID == "" {
			projectID = preview.Parent
		}
		project, ok := projects[projectID]
		if !ok {
			continue
		}
		previews[preview.ID] = preview
		var exists bool
		if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM environments WHERE id=?)", preview.ID).Scan(&exists); err != nil {
			return nil, err
		}
		if exists {
			continue
		}
		slug := preview.HostSlug
		if slug == "" {
			slug = preview.ID
		}
		name := "preview/" + slug
		var nameUsed bool
		if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM environments WHERE project_id=? AND name=? AND state!='archived')", project.ID, name).Scan(&nameUsed); err != nil {
			return nil, err
		}
		if nameUsed {
			name = "preview/" + preview.ID
		}
		createdAt := now
		if !preview.Created.IsZero() {
			createdAt = preview.Created.Unix()
		}
		expiresAt := createdAt + int64((30 * 24 * time.Hour).Seconds())
		branch := preview.Branch
		var sourceRef *string
		if branch != "" {
			sourceRef = &branch
		}
		if err := createEnvironment(tx, Environment{
			ID:          preview.ID,
			ProjectID:   project.ID,
			WorkspaceID: project.Parent,
			Name:        name,
			Kind:        "preview",
			Production:  false,
			RefKind:     "branch",
			SourceRef:   sourceRef,
			AutoDeploy:  project.AutoDeploy,
			State:       "enabled",
			CreatedAt:   createdAt,
			ExpiresAt:   &expiresAt,
		}); err != nil {
			return nil, err
		}
	}
	return previews, nil
}

func backfillDeployments(tx *sql.Tx, projects, previews map[string]Record, prodEnvs map[string]string, now int64) (map[string]Record, error) {
	apps, err := listRecordsInTx(tx, "apps")
	if err != nil {
		return nil, err
	}
	appsByID := make(map[string]Record, len(apps))
	for _, app := range apps {
		appsByID[app.ID] = app
	}

	deployments, err := listRecordsInTx(tx, "deployments")
	if err != nil {
		return nil, err
	}
	deploymentsByID := make(map[string]Record, len(deployments))
	deploymentsByRelease := map[string][]Record{}
	for _, d := range deployments {
		deploymentsByID[d.ID] = d
		if d.ReleaseID != "" {
			deploymentsByRelease[d.ReleaseID] = append(deploymentsByRelease[d.ReleaseID], d)
		}
	}

	releases, err := listRecordsInTx(tx, "releases")
	if err != nil {
		return nil, err
	}

	// Track next generation per environment.
	nextGen := map[string]int64{}
	envNextGeneration := func(envID string) (int64, error) {
		if g, ok := nextGen[envID]; ok {
			nextGen[envID] = g + 1
			return g + 1, nil
		}
		var maxGen int64
		if err := tx.QueryRow("SELECT COALESCE(MAX(generation),0) FROM environment_deployments WHERE environment_id=?", envID).Scan(&maxGen); err != nil {
			return 0, err
		}
		nextGen[envID] = maxGen + 1
		return maxGen + 1, nil
	}

	for _, rel := range releases {
		projectID := rel.ProjectID
		if projectID == "" {
			projectID = rel.Parent
		}
		project, hasProject := projects[projectID]
		if !hasProject {
			continue
		}
		var envID string
		var activeReleaseID string
		switch {
		case rel.PreviewID != "":
			if preview, ok := previews[rel.PreviewID]; ok {
				envID = preview.ID
				activeReleaseID = preview.Active
			}
		case rel.EnvironmentID != "":
			var exists bool
			if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM environments WHERE id=? AND project_id=?)", rel.EnvironmentID, projectID).Scan(&exists); err != nil {
				return nil, err
			}
			if exists {
				envID = rel.EnvironmentID
			}
		default:
			envID = prodEnvs[projectID]
			activeReleaseID = project.Active
		}
		if envID == "" {
			continue
		}

		var exists bool
		if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM environment_deployments WHERE id=?)", rel.ID).Scan(&exists); err != nil {
			return nil, err
		}
		state := mapLegacyReleaseState(rel.Status, activeReleaseID, rel.ID)
		if !exists {
			gen, err := envNextGeneration(envID)
			if err != nil {
				return nil, err
			}
			createdAt := now
			if !rel.Created.IsZero() {
				createdAt = rel.Created.Unix()
			}
			var finishedAt *int64
			if rel.Finished != nil && !rel.Finished.IsZero() {
				ts := rel.Finished.Unix()
				finishedAt = &ts
			} else if state == "running" || state == "superseded" || state == "failed" || state == "cancelled" {
				ts := createdAt
				finishedAt = &ts
			}
			snapBytes, err := json.Marshal(DeploymentSnapshot{
				SourceRevision:  rel.Commit,
				SourceRef:       rel.Branch,
				SourceArchiveID: rel.SourceArchiveID,
				Strategy:        "standard",
				RootDir:         rel.RootDir,
				BuildType:       rel.BuildType,
				Port:            rel.Port,
			})
			if err != nil {
				return nil, err
			}
			if _, err := tx.Exec(
				`INSERT INTO environment_deployments(id,environment_id,project_id,artifact_id,parent_id,dispatch_key,state,phase,snapshot,target_config_version,actor,trigger,error_code,created_at,finished_at,lease_until,generation)
				 VALUES(?,?,?,NULL,NULL,NULL,?,NULL,?,1,'migration','legacy',NULL,?,?,NULL,?)`,
				rel.ID, envID, projectID, state, string(snapBytes), createdAt, finishedAt, gen,
			); err != nil {
				return nil, err
			}
		}

		if activeReleaseID == rel.ID && state == "running" {
			if _, err := tx.Exec(
				`INSERT INTO active_environment_deployments(environment_id,deployment_id) VALUES(?,?)
				 ON CONFLICT(environment_id) DO NOTHING`,
				envID, rel.ID,
			); err != nil {
				return nil, err
			}
		}

		// Collect all container deployments belonging to this release.
		seen := map[string]bool{}
		var relDeployments []Record
		for _, id := range rel.ContainerReleases {
			if d, ok := deploymentsByID[id]; ok && !seen[id] {
				seen[id] = true
				relDeployments = append(relDeployments, d)
			}
		}
		for _, d := range deploymentsByRelease[rel.ID] {
			if !seen[d.ID] {
				seen[d.ID] = true
				relDeployments = append(relDeployments, d)
			}
		}

		usedKeys := map[string]bool{}
		for _, d := range relDeployments {
			if err := backfillDeploymentOutput(tx, rel.ID, d, appsByID, usedKeys); err != nil {
				return nil, err
			}
		}
	}

	// Fallback: if a project had no project.Active set (or active_environment_deployments is still missing),
	// check whether any production app's Active deployment references a running environment_deployments row.
	for _, app := range apps {
		if app.EnvironmentID != "" || app.PreviewID != "" || app.Active == "" {
			continue
		}
		d, ok := deploymentsByID[app.Active]
		if !ok || d.ReleaseID == "" || d.Status != "running" {
			continue
		}
		projectID := app.ProjectID
		if projectID == "" {
			projectID = app.Parent
		}
		envID := prodEnvs[projectID]
		if envID == "" {
			continue
		}
		var depState string
		if err := tx.QueryRow("SELECT state FROM environment_deployments WHERE id=? AND environment_id=?", d.ReleaseID, envID).Scan(&depState); err != nil {
			continue
		}
		if depState == "running" {
			if _, err := tx.Exec(
				`INSERT INTO active_environment_deployments(environment_id,deployment_id) VALUES(?,?)
				 ON CONFLICT(environment_id) DO NOTHING`,
				envID, d.ReleaseID,
			); err != nil {
				return nil, err
			}
		}
	}

	return appsByID, nil
}

func mapLegacyReleaseState(status, activeReleaseID, releaseID string) string {
	switch status {
	case "running":
		if activeReleaseID != "" && activeReleaseID != releaseID {
			return "superseded"
		}
		return "running"
	case "superseded", "failed", "cancelled", "unknown":
		return status
	case "stopped", "ready":
		return "superseded"
	default:
		// Any in-flight state (queued, building, testing, pre_deploy, release, starting, activating)
		// or empty status is marked failed so it cannot violate deployment_target_busy.
		return "failed"
	}
}

func backfillDeploymentOutput(tx *sql.Tx, releaseID string, d Record, appsByID map[string]Record, usedKeys map[string]bool) error {
	var exists bool
	if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM deployment_outputs WHERE id=?)", d.ID).Scan(&exists); err != nil || exists {
		return err
	}
	appID := d.AppID
	if appID == "" {
		appID = d.Parent
	}
	app := appsByID[appID]

	kind := "container"
	runtimeID := d.Container
	if d.StaticDir != "" {
		kind = "static"
		runtimeID = d.StaticDir
	} else if runtimeID == "" && d.RemoteRuntime != "" {
		runtimeID = d.RemoteRuntime
	}

	rootDir := d.RootDir
	if rootDir == "" {
		rootDir = app.RootDir
	}
	logicalKey := filepath.ToSlash(filepath.Clean(rootDir))
	if usedKeys[logicalKey] {
		if appID != "" && !usedKeys[appID] {
			logicalKey = appID
		} else {
			logicalKey = d.ID
		}
	}
	usedKeys[logicalKey] = true

	health := "stopped"
	switch {
	case d.Status == "running" && runtimeID != "":
		health = "ready"
	case d.Status == "failed":
		health = "failed"
	}

	endpoints := "[]"
	port := d.Port
	if port == 0 {
		port = app.Port
	}
	if d.IP != "" && port > 0 {
		if b, err := json.Marshal([]OutputEndpoint{{IP: d.IP, Port: port}}); err == nil {
			endpoints = string(b)
		}
	}

	var runtimePtr *string
	if runtimeID != "" {
		runtimePtr = &runtimeID
	}
	var imagePtr *string
	if d.Image != "" {
		imagePtr = &d.Image
	}

	_, err := tx.Exec(
		`INSERT INTO deployment_outputs(id,deployment_id,logical_key,replica,kind,runtime_id,image_digest,health,endpoints)
		 VALUES(?,?,?,0,?,?,?,?,?) ON CONFLICT DO NOTHING`,
		d.ID, releaseID, logicalKey, kind, runtimePtr, imagePtr, health, endpoints,
	)
	return err
}

func backfillRoutesAndClaims(tx *sql.Tx, projects, appsByID map[string]Record, prodEnvs map[string]string, now int64) error {
	routes, err := listRecordsInTx(tx, "routes")
	if err != nil {
		return err
	}
	for _, r := range routes {
		host := strings.TrimSpace(r.Host)
		if host == "" {
			continue
		}
		projectID := r.ProjectID
		if projectID == "" {
			if app, ok := appsByID[r.AppID]; ok {
				projectID = app.ProjectID
				if projectID == "" {
					projectID = app.Parent
				}
			}
		}
		project, ok := projects[projectID]
		if !ok {
			continue
		}
		workspaceID := project.Parent
		if workspaceID == "" {
			workspaceID = project.WorkspaceID
		}
		wsExists, err := recordExists(tx, workspaceID)
		if err != nil {
			return err
		}
		if !wsExists {
			continue
		}

		envID := ""
		if r.EnvironmentID != "" {
			var valid bool
			if err := tx.QueryRow("SELECT EXISTS (SELECT 1 FROM environments WHERE id=? AND project_id=?)", r.EnvironmentID, projectID).Scan(&valid); err != nil {
				return err
			}
			if valid {
				envID = r.EnvironmentID
			}
		}
		if envID == "" {
			envID = prodEnvs[projectID]
		}
		if envID == "" {
			continue
		}

		// Production routes carry no environment ID; the dashboard and route API rely on it.
		recordEnv := envID
		if envID == prodEnvs[projectID] {
			recordEnv = ""
		}
		if r.ProjectID != projectID || r.EnvironmentID != recordEnv {
			r.ProjectID = projectID
			r.EnvironmentID = recordEnv
			b, err := json.Marshal(r)
			if err != nil {
				return err
			}
			if _, err := tx.Exec("UPDATE records SET body=? WHERE id=?", string(b), r.ID); err != nil {
				return err
			}
		}

		var claimedKind, claimedTarget string
		err = tx.QueryRow("SELECT target_kind, target_id FROM host_claims WHERE host=?", host).Scan(&claimedKind, &claimedTarget)
		switch {
		case err == sql.ErrNoRows:
			if _, err := tx.Exec(
				"INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at) VALUES(?,?,'environment',?,?)",
				host, workspaceID, envID, now,
			); err != nil {
				return err
			}
		case err != nil:
			return err
		case claimedKind != "environment" || claimedTarget != envID:
			// Host already claimed by another target; skip duplicate legacy route claim.
			continue
		}

		if _, err := tx.Exec(
			`INSERT INTO environment_routes(id,source_route_id,environment_id,host,path_prefix) VALUES(?,?,?,?,?)
			 ON CONFLICT DO NOTHING`,
			r.ID, r.ID, envID, host, r.PathPrefix,
		); err != nil {
			return err
		}
	}

	// Backfill host_claims for existing recipe_apps domains.
	rows, err := tx.Query("SELECT id, workspace_id, body FROM recipe_apps")
	if err != nil {
		return err
	}
	type recipeDomainBody struct {
		Domains []struct {
			Host string `json:"host"`
		} `json:"domains"`
	}
	type recipeRow struct {
		id, workspaceID, body string
	}
	var appRows []recipeRow
	for rows.Next() {
		var row recipeRow
		if err := rows.Scan(&row.id, &row.workspaceID, &row.body); err != nil {
			rows.Close()
			return err
		}
		appRows = append(appRows, row)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()

	for _, row := range appRows {
		wsExists, err := recordExists(tx, row.workspaceID)
		if err != nil {
			return err
		}
		if !wsExists {
			continue
		}
		var parsed recipeDomainBody
		if err := json.Unmarshal([]byte(row.body), &parsed); err != nil {
			continue
		}
		for _, d := range parsed.Domains {
			host := strings.TrimSpace(d.Host)
			if host == "" {
				continue
			}
			if _, err := tx.Exec(
				`INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at) VALUES(?,?,'recipe_app',?,?)
				 ON CONFLICT(host) DO NOTHING`,
				host, row.workspaceID, row.id, now,
			); err != nil {
				return err
			}
		}
	}
	return nil
}

// repairRouteState fixes route state written by earlier v5 migrations: production
// routes stamped with the production environment ID (hidden from the project and
// impossible to edit while still holding their hostname) and hostname claims left
// without any route.
func repairRouteState(tx *sql.Tx) error {
	routes, err := listRecordsInTx(tx, "routes")
	if err != nil {
		return err
	}
	for _, r := range routes {
		if r.EnvironmentID == "" || r.ProjectID == "" {
			continue
		}
		var production bool
		err := tx.QueryRow("SELECT production FROM environments WHERE id=? AND project_id=?", r.EnvironmentID, r.ProjectID).Scan(&production)
		if err == sql.ErrNoRows || err == nil && !production {
			continue
		}
		if err != nil {
			return err
		}
		r.EnvironmentID = ""
		b, err := json.Marshal(r)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE records SET body=? WHERE id=? AND kind='routes'", string(b), r.ID); err != nil {
			return err
		}
	}
	_, err = tx.Exec(`DELETE FROM host_claims WHERE target_kind='environment'
		AND NOT EXISTS (SELECT 1 FROM environment_routes r WHERE r.host=host_claims.host AND r.environment_id=host_claims.target_id)`)
	return err
}

func logMigration(fromVersion, backupPath string) {
	if backupPath != "" {
		log.Printf("migrated Startship database schema from %q to %q (backup saved to %s)", fromVersion, schemaVersion, backupPath)
	} else {
		log.Printf("migrated Startship database schema from %q to %q", fromVersion, schemaVersion)
	}
}
