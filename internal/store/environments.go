package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/pipeline"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

var (
	ErrConflict     = errors.New("conflicting deployment or environment state")
	ErrInvalidScope = errors.New("invalid project or workspace scope")
)

type Environment struct {
	ID, ProjectID, WorkspaceID, Name, Kind string
	Production, AutoDeploy                 bool
	RefKind                                string
	SourceRef                              *string
	Config, Limits                         string
	Version                                int64
	State                                  string
	CreatedAt                              int64
	ExpiresAt                              *int64
}

type BuildArtifact struct {
	ID, ProjectID, Strategy, SourceRevision, Platform, BuildHash, State string
	Manifest                                                            ArtifactManifest
	CreatedAt                                                           int64
}

type ArtifactManifest struct {
	Version             int              `json:"version"`
	Outputs             []ArtifactOutput `json:"outputs"`
	ComposeConfigDigest string           `json:"compose_config_digest,omitempty"`
}

type ArtifactOutput struct {
	LogicalKey   string `json:"logical_key"`
	Kind         string `json:"kind"`
	ImageID      string `json:"image_id,omitempty"`
	ImageDigest  string `json:"image_digest,omitempty"`
	StaticDigest string `json:"static_digest,omitempty"`
	RootDir      string `json:"root_dir"`
	BuildType    string `json:"build_type"`
	Port         int    `json:"port,omitempty"`
}

type DeploymentSnapshot struct {
	RebuildIfIncompatible bool               `json:"rebuild_if_incompatible,omitempty"`
	SourceRevision        string             `json:"source_revision,omitempty"`
	SourceRef             string             `json:"source_ref,omitempty"`
	SourceArchiveID       string             `json:"source_archive_id,omitempty"`
	ArchiveDigest         string             `json:"archive_digest,omitempty"`
	Strategy              string             `json:"strategy,omitempty"`
	RootDir               string             `json:"root_dir,omitempty"`
	BuildType             string             `json:"build_type,omitempty"`
	Port                  int                `json:"port,omitempty"`
	Pipeline              *pipeline.Pipeline `json:"pipeline,omitempty"`
	TestCommand           string             `json:"test_command,omitempty"`
	NoCache               bool               `json:"no_cache,omitempty"`
	EnvHashes             map[string]string  `json:"env_hashes,omitempty"`
	BuildEnvHashes        map[string]string  `json:"build_env_hashes,omitempty"`
	Limits                EnvironmentLimits  `json:"limits,omitempty"`
}

type Deployment struct {
	ID, EnvironmentID, ProjectID string
	ArtifactID, ParentID         *string
	DispatchKey                  *string
	State                        string
	Phase                        *string
	Snapshot                     DeploymentSnapshot
	TargetConfigVersion          int64
	Actor, Trigger               string
	ErrorCode                    *string
	CreatedAt                    int64
	FinishedAt, LeaseUntil       *int64
	Generation                   int64
}

type DeploymentOutput struct {
	ID, DeploymentID, LogicalKey string
	Replica                      int
	Kind                         string
	RuntimeID, ImageDigest       *string
	Health                       string
	Endpoints                    []OutputEndpoint
}

type OutputEndpoint struct {
	IP   string `json:"ip"`
	Port int    `json:"port"`
}

type ExecutionLock struct {
	EnvironmentID, OperationID                string
	FencingGeneration, AcquiredAt, LeaseUntil int64
}

type DeploymentCursor struct {
	CreatedAt int64
	ID        string
}

const environmentColumns = "id,project_id,workspace_id,name,kind,production,ref_kind,source_ref,auto_deploy,config,limits,version,state,created_at,expires_at"
const deploymentColumns = "id,environment_id,project_id,artifact_id,parent_id,dispatch_key,state,phase,snapshot,target_config_version,actor,trigger,error_code,created_at,finished_at,lease_until,generation"
const artifactColumns = "id,project_id,strategy,source_revision,platform,build_hash,manifest,created_at,state"
const outputColumns = "id,deployment_id,logical_key,replica,kind,runtime_id,image_digest,health,endpoints"

func asConflict(err error) error {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) && (sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
		return fmt.Errorf("%w: %w", ErrConflict, err)
	}
	return err
}

func requireChange(result sql.Result, err error) error {
	if err != nil {
		return asConflict(err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrConflict
	}
	return nil
}

func (tx *Tx) CreateEnvironment(e Environment) error {
	return createEnvironment(tx, e)
}

type environmentWriter interface {
	QueryRow(string, ...any) *sql.Row
	Exec(string, ...any) (sql.Result, error)
}

func CreateProductionEnvironment(tx environmentWriter, project Record) error {
	if err := createEnvironment(tx, Environment{
		ID: RandomID(), ProjectID: project.ID, WorkspaceID: project.Parent, Name: "Production",
		Kind: "persistent", Production: true, RefKind: "default", AutoDeploy: project.AutoDeploy, State: "enabled",
	}); err != nil {
		return err
	}
	_, err := tx.Exec("INSERT INTO project_deploy_strategies(project_id,kind,config) VALUES(?,'standard','{}')", project.ID)
	return err
}

func createEnvironment(tx environmentWriter, e Environment) error {
	var kind, parent string
	err := tx.QueryRow("SELECT kind,parent FROM records WHERE id=?", e.ProjectID).Scan(&kind, &parent)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (kind != "projects" || parent != e.WorkspaceID)) {
		return ErrInvalidScope
	}
	if err != nil {
		return err
	}
	if e.Config == "" {
		e.Config = "{}"
	}
	if e.Limits == "" {
		e.Limits = "{}"
	}
	if e.Version == 0 {
		e.Version = 1
	}
	if e.CreatedAt == 0 {
		e.CreatedAt = time.Now().Unix()
	}
	_, err = tx.Exec("INSERT INTO environments("+environmentColumns+") VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
		e.ID, e.ProjectID, e.WorkspaceID, e.Name, e.Kind, e.Production, e.RefKind, e.SourceRef, e.AutoDeploy,
		e.Config, e.Limits, e.Version, e.State, e.CreatedAt, e.ExpiresAt)
	return asConflict(err)
}

func (tx *Tx) PreviewEnvironment(projectID, previewID string) (Environment, error) {
	return readEnvironment(tx.QueryRow("SELECT "+environmentColumns+" FROM environments WHERE project_id=? AND id=? AND kind='preview'", projectID, previewID))
}

func (tx *Tx) DeletePreviewTarget(projectID, previewID string) error {
	if _, err := tx.PreviewEnvironment(projectID, previewID); errors.Is(err, sql.ErrNoRows) {
		return nil
	} else if err != nil {
		return err
	}
	rows, err := tx.Query("SELECT DISTINCT artifact_id FROM environment_deployments WHERE environment_id=? AND artifact_id IS NOT NULL", previewID)
	if err != nil {
		return err
	}
	artifacts, err := scanAll(rows, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	rows.Close()
	if err != nil {
		return err
	}
	for _, q := range []string{
		"DELETE FROM active_environment_deployments WHERE environment_id=?",
		"DELETE FROM environment_deployments WHERE environment_id=?",
		"DELETE FROM execution_locks WHERE resource_kind='environment' AND resource_id=?",
		"DELETE FROM environments WHERE id=?",
	} {
		if _, err := tx.Exec(q, previewID); err != nil {
			return err
		}
	}
	for _, id := range artifacts {
		if _, err := tx.Exec(`DELETE FROM build_artifacts WHERE id=?
			AND NOT EXISTS (SELECT 1 FROM environment_deployments d WHERE d.artifact_id=build_artifacts.id)`, id); err != nil {
			return err
		}
	}
	return nil
}

func readEnvironment(row scanner) (Environment, error) {
	var e Environment
	err := row.Scan(&e.ID, &e.ProjectID, &e.WorkspaceID, &e.Name, &e.Kind, &e.Production, &e.RefKind, &e.SourceRef,
		&e.AutoDeploy, &e.Config, &e.Limits, &e.Version, &e.State, &e.CreatedAt, &e.ExpiresAt)
	return e, err
}

func (tx *Tx) ProductionEnvironment(projectID string) (Environment, error) {
	return readEnvironment(tx.QueryRow("SELECT "+environmentColumns+" FROM environments WHERE project_id=? AND production=1 AND state!='archived'", projectID))
}

func (tx *Tx) GetEnvironment(projectID, environmentID string) (Environment, error) {
	return readEnvironment(tx.QueryRow("SELECT "+environmentColumns+" FROM environments WHERE project_id=? AND id=?", projectID, environmentID))
}

func (tx *Tx) EnvironmentsForProject(projectID string) ([]Environment, error) {
	rows, err := tx.Query("SELECT "+environmentColumns+" FROM environments WHERE project_id=? AND state!='archived' ORDER BY production DESC,name,id", projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, readEnvironment)
}

func (tx *Tx) UpdateEnvironment(e Environment) error {
	return asConflict(requireChange(tx.Exec(`UPDATE environments
		SET name=?,ref_kind=?,source_ref=?,auto_deploy=?,config=?,limits=?,state=?,version=version+1
		WHERE id=? AND project_id=? AND workspace_id=? AND version=? AND kind='persistent' AND state!='archived'`,
		e.Name, e.RefKind, e.SourceRef, e.AutoDeploy, e.Config, e.Limits, e.State, e.ID, e.ProjectID, e.WorkspaceID, e.Version)))
}

type EnvironmentLimits struct {
	MemoryMB  int     `json:"memory_mb,omitempty"`
	CPUs      float64 `json:"cpus,omitempty"`
	PidsLimit int     `json:"pids_limit,omitempty"`
}

type EnvironmentBinding struct {
	ID        string `json:"id"`
	ServiceID string `json:"service_id"`
	Alias     string `json:"alias"`
}

func (tx *Tx) EnvironmentBindings(id string) ([]EnvironmentBinding, error) {
	rows, err := tx.Query("SELECT id,service_id,alias FROM environment_service_bindings WHERE environment_id=? ORDER BY alias", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (EnvironmentBinding, error) {
		var b EnvironmentBinding
		err := row.Scan(&b.ID, &b.ServiceID, &b.Alias)
		return b, err
	})
}

func (tx *Tx) EnvironmentInputs(id string) (map[string]map[string]string, error) {
	rows, err := tx.Query("SELECT phase,name,value FROM environment_inputs WHERE environment_id=?", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]map[string]string{"build": {}, "runtime": {}}
	for rows.Next() {
		var phase, name, value string
		if err := rows.Scan(&phase, &name, &value); err != nil {
			return nil, err
		}
		out[phase][name] = value
	}
	return out, rows.Err()
}

func (tx *Tx) ReplaceEnvironmentInputs(id string, values map[string]map[string]string) error {
	if _, err := tx.Exec("DELETE FROM environment_inputs WHERE environment_id=?", id); err != nil {
		return err
	}
	for phase, inputs := range values {
		for key, value := range inputs {
			if _, err := tx.Exec("INSERT INTO environment_inputs(environment_id,name,phase,value) VALUES(?,?,?,?)", id, key, phase, value); err != nil {
				return err
			}
		}
	}
	return nil
}

func (tx *Tx) DeleteProjectTargets(projectID string) error {
	for _, q := range []string{
		"DELETE FROM deployment_outputs WHERE deployment_id IN (SELECT id FROM environment_deployments WHERE project_id=?)",
		"DELETE FROM active_environment_deployments WHERE environment_id IN (SELECT id FROM environments WHERE project_id=?)",
		"DELETE FROM execution_locks WHERE operation_id IN (SELECT id FROM environment_deployments WHERE project_id=?)",
		"DELETE FROM environment_deployments WHERE project_id=?",
		"DELETE FROM build_artifacts WHERE project_id=?",
		"DELETE FROM execution_locks WHERE resource_kind='environment' AND resource_id IN (SELECT id FROM environments WHERE project_id=?)",
		"DELETE FROM environments WHERE project_id=?",
		"DELETE FROM project_deploy_strategies WHERE project_id=?",
	} {
		if _, err := tx.Exec(q, projectID); err != nil {
			return err
		}
	}
	return nil
}

func (tx *Tx) InsertDeployment(d Deployment) (Deployment, error) {
	snapshot, err := json.Marshal(d.Snapshot)
	if err != nil {
		return Deployment{}, err
	}
	if d.CreatedAt == 0 {
		d.CreatedAt = time.Now().Unix()
	}
	row := tx.QueryRow(`INSERT INTO environment_deployments
		(id,environment_id,project_id,artifact_id,parent_id,dispatch_key,state,snapshot,target_config_version,actor,trigger,created_at,generation)
		VALUES(?,?,?,?,?,?,'queued',?,?,?,?,?,(
			SELECT coalesce(max(generation),0)+1 FROM environment_deployments WHERE environment_id=?
		)) RETURNING `+deploymentColumns,
		d.ID, d.EnvironmentID, d.ProjectID, d.ArtifactID, d.ParentID, d.DispatchKey,
		string(snapshot), d.TargetConfigVersion, d.Actor, d.Trigger, d.CreatedAt, d.EnvironmentID)
	d, err = readDeployment(row)
	return d, asConflict(err)
}

func readDeployment(row scanner) (Deployment, error) {
	var d Deployment
	var snapshot string
	err := row.Scan(&d.ID, &d.EnvironmentID, &d.ProjectID, &d.ArtifactID, &d.ParentID, &d.DispatchKey, &d.State, &d.Phase,
		&snapshot, &d.TargetConfigVersion, &d.Actor, &d.Trigger, &d.ErrorCode, &d.CreatedAt, &d.FinishedAt, &d.LeaseUntil, &d.Generation)
	if err == nil {
		err = json.Unmarshal([]byte(snapshot), &d.Snapshot)
	}
	return d, err
}

func (tx *Tx) GetDeployment(environmentID, deploymentID string) (Deployment, error) {
	return readDeployment(tx.QueryRow("SELECT "+deploymentColumns+" FROM environment_deployments WHERE environment_id=? AND id=?", environmentID, deploymentID))
}

func (tx *Tx) ProjectDeployment(projectID, deploymentID string) (Deployment, error) {
	return readDeployment(tx.QueryRow("SELECT "+deploymentColumns+" FROM environment_deployments WHERE project_id=? AND id=?", projectID, deploymentID))
}

func (tx *Tx) DeploymentByDispatch(key string) (Deployment, error) {
	return readDeployment(tx.QueryRow("SELECT "+deploymentColumns+" FROM environment_deployments WHERE dispatch_key=?", key))
}

func (tx *Tx) SetDeploymentState(id string, from []string, to, errorCode string) error {
	if len(from) == 0 {
		return ErrConflict
	}
	args := []any{to, errorCode, to, time.Now().Unix(), id}
	for _, state := range from {
		args = append(args, state)
	}
	return requireChange(tx.Exec(`UPDATE environment_deployments SET state=?,error_code=nullif(?,''),
		finished_at=CASE WHEN ? IN ('failed','cancelled','superseded') THEN coalesce(finished_at,?) ELSE finished_at END
		WHERE id=? AND state IN (?`+strings.Repeat(",?", len(from)-1)+")", args...))
}

func (tx *Tx) InsertArtifact(a BuildArtifact) error {
	if a.Manifest.Version <= 0 || len(a.Manifest.Outputs) == 0 {
		return errors.New("artifact requires a version and at least one output")
	}
	keys := make(map[string]bool, len(a.Manifest.Outputs))
	for _, o := range a.Manifest.Outputs {
		if o.LogicalKey == "" || keys[o.LogicalKey] {
			return errors.New("artifact output keys must be nonempty and unique")
		}
		keys[o.LogicalKey] = true
		switch o.Kind {
		case "container":
			if o.ImageID == "" && o.ImageDigest == "" {
				return errors.New("container artifact output requires an image ID or digest")
			}
		case "static":
			if o.StaticDigest == "" {
				return errors.New("static artifact output requires a digest")
			}
		default:
			return errors.New("unknown artifact output kind")
		}
	}
	manifest, err := json.Marshal(a.Manifest)
	if err != nil {
		return err
	}
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().Unix()
	}
	if a.State == "" {
		a.State = "available"
	}
	return requireChange(tx.Exec(`INSERT INTO build_artifacts(`+artifactColumns+`)
		SELECT ?,?,?,?,?,?,?,?,? WHERE EXISTS(SELECT 1 FROM records WHERE id=? AND kind='projects')`,
		a.ID, a.ProjectID, a.Strategy, a.SourceRevision, a.Platform, a.BuildHash, string(manifest), a.CreatedAt, a.State, a.ProjectID))
}

func (tx *Tx) GetArtifact(projectID, artifactID string) (BuildArtifact, error) {
	var a BuildArtifact
	var manifest string
	err := tx.QueryRow("SELECT "+artifactColumns+" FROM build_artifacts WHERE project_id=? AND id=?", projectID, artifactID).
		Scan(&a.ID, &a.ProjectID, &a.Strategy, &a.SourceRevision, &a.Platform, &a.BuildHash, &manifest, &a.CreatedAt, &a.State)
	if err == nil {
		err = json.Unmarshal([]byte(manifest), &a.Manifest)
	}
	return a, err
}

func (tx *Tx) LinkArtifact(deploymentID, artifactID string) error {
	return requireChange(tx.Exec(`UPDATE environment_deployments SET artifact_id=?
		WHERE id=? AND (artifact_id IS NULL OR artifact_id=?)
		AND EXISTS (SELECT 1 FROM build_artifacts a WHERE a.id=? AND a.project_id=environment_deployments.project_id AND a.state='available')`,
		artifactID, deploymentID, artifactID, artifactID))
}

func (tx *Tx) UpsertOutput(o DeploymentOutput) error {
	if o.Endpoints == nil {
		o.Endpoints = []OutputEndpoint{}
	}
	endpoints, err := json.Marshal(o.Endpoints)
	if err != nil {
		return err
	}
	return requireChange(tx.Exec(`INSERT INTO deployment_outputs(`+outputColumns+`) VALUES(?,?,?,?,?,?,?,?,?)
		ON CONFLICT(deployment_id,logical_key,replica) DO UPDATE SET
			runtime_id=excluded.runtime_id,image_digest=excluded.image_digest,health=excluded.health,endpoints=excluded.endpoints
		WHERE kind=excluded.kind`,
		o.ID, o.DeploymentID, o.LogicalKey, o.Replica, o.Kind, o.RuntimeID, o.ImageDigest, o.Health, string(endpoints)))
}

func (tx *Tx) DeploymentOutputs(deploymentID string) ([]DeploymentOutput, error) {
	rows, err := tx.Query("SELECT "+outputColumns+" FROM deployment_outputs WHERE deployment_id=? ORDER BY logical_key,replica", deploymentID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, func(row scanner) (DeploymentOutput, error) {
		var o DeploymentOutput
		var endpoints string
		err := row.Scan(&o.ID, &o.DeploymentID, &o.LogicalKey, &o.Replica, &o.Kind, &o.RuntimeID, &o.ImageDigest, &o.Health, &endpoints)
		if err == nil {
			err = json.Unmarshal([]byte(endpoints), &o.Endpoints)
		}
		return o, err
	})
}

func (tx *Tx) Activate(environmentID, deploymentID string) error {
	if err := requireChange(tx.Exec(`UPDATE environment_deployments AS candidate SET state='running',finished_at=?,error_code=NULL
		WHERE id=? AND environment_id=? AND state='activating'
		AND EXISTS (SELECT 1 FROM deployment_outputs WHERE deployment_id=candidate.id)
		AND NOT EXISTS (SELECT 1 FROM deployment_outputs WHERE deployment_id=candidate.id AND health!='ready')
		AND NOT EXISTS (
			SELECT 1 FROM active_environment_deployments a JOIN environment_deployments d ON d.id=a.deployment_id
			WHERE a.environment_id=candidate.environment_id AND d.generation>=candidate.generation
		)`, time.Now().Unix(), deploymentID, environmentID)); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE environment_deployments SET state='superseded'
		WHERE id=(SELECT deployment_id FROM active_environment_deployments WHERE environment_id=?)`, environmentID); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO active_environment_deployments(environment_id,deployment_id) VALUES(?,?)
		ON CONFLICT(environment_id) DO UPDATE SET deployment_id=excluded.deployment_id`, environmentID, deploymentID)
	return err
}

func (tx *Tx) ActiveDeployment(environmentID string) (Deployment, error) {
	return readDeployment(tx.QueryRow("SELECT "+deploymentColumns+` FROM environment_deployments
		WHERE id=(SELECT deployment_id FROM active_environment_deployments WHERE environment_id=?)`, environmentID))
}

func (tx *Tx) ListDeployments(environmentID string, limit int, cursor *DeploymentCursor) ([]Deployment, error) {
	const maxPageSize = 100
	if limit <= 0 || limit > maxPageSize {
		limit = maxPageSize
	}
	query := "SELECT " + deploymentColumns + " FROM environment_deployments WHERE environment_id=?"
	args := []any{environmentID}
	if cursor != nil {
		query += " AND (created_at<? OR (created_at=? AND id>?))"
		args = append(args, cursor.CreatedAt, cursor.CreatedAt, cursor.ID)
	}
	rows, err := tx.Query(query+" ORDER BY created_at DESC,id LIMIT ?", append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanAll(rows, readDeployment)
}

func (tx *Tx) AcquireLock(lock ExecutionLock) error {
	if lock.AcquiredAt == 0 {
		lock.AcquiredAt = time.Now().Unix()
	}
	return requireChange(tx.Exec(`INSERT INTO execution_locks(resource_kind,resource_id,operation_id,fencing_generation,acquired_at,lease_until)
		SELECT 'environment',environment_id,id,generation,?,? FROM environment_deployments WHERE environment_id=? AND id=? AND generation=?`,
		lock.AcquiredAt, lock.LeaseUntil, lock.EnvironmentID, lock.OperationID, lock.FencingGeneration))
}

func (tx *Tx) ReleaseLock(environmentID, operationID string, fencingGeneration int64) error {
	return requireChange(tx.Exec(`DELETE FROM execution_locks WHERE resource_kind='environment'
		AND resource_id=? AND operation_id=? AND fencing_generation=?`, environmentID, operationID, fencingGeneration))
}

func scanAll[T any](rows *sql.Rows, read func(scanner) (T, error)) ([]T, error) {
	out := []T{}
	for rows.Next() {
		value, err := read(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, value)
	}
	return out, rows.Err()
}
