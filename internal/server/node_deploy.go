package server

import (
	"archive/tar"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

func (a *Server) preferredDeploymentNode(intent store.Deployment) (string, error) {
	var id string
	err := a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.GetEnvironment(intent.ProjectID, intent.EnvironmentID)
		if err != nil {
			return err
		}
		p, err := tx.PlacementPolicy(env.WorkspaceID, "environment", env.ID)
		if errors.Is(err, sql.ErrNoRows) {
			p, err = tx.PlacementPolicy(env.WorkspaceID, "workspace", env.WorkspaceID)
		}
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if p.PreferredNodeID != store.LocalNodeID {
			id = p.PreferredNodeID
		}
		return err
	})
	return id, err
}

func (a *Server) buildRemoteProject(job Record, intent store.Deployment, nodeID string) {
	logger := a.newDeploymentLog(job.ID, "", job.GitToken)
	defer logger.Flush()
	if err := a.executeRemoteProject(job, intent, nodeID, logger, a.deploymentTimer(job, logger)); err != nil {
		fmt.Fprintf(logger, "Agent deployment failed: %v\n", err)
		a.logPreviousDeployment(logger, intent.EnvironmentID, job.ID)
		_ = a.failProjectIntent(job, "agent_deployment_failed")
		a.retireRemoteDeployment(job.ID)
		return
	}
	fmt.Fprintln(logger, "Agent deployment healthy; the edge route now serves the agent.")
}

func (a *Server) executeRemoteProject(job Record, intent store.Deployment, nodeID string, logger io.Writer, timer *deploymentStageTimer) error {
	if !a.agents.available() {
		return errors.New("agent transport is disabled")
	}
	if len(job.ComposeConfig) > 0 || job.PreviewID != "" || job.RedeployOf != "" || intent.ArtifactID != nil ||
		job.TestCommand != "" || len(job.EnvironmentBindings) != 0 ||
		job.EnvironmentLimits != (store.EnvironmentLimits{}) {
		return errors.New("this deployment uses features that require the local host")
	}
	groups, err := a.deploymentGroupValues(job)
	if err != nil {
		return err
	}
	var buildArgs map[string]string
	if len(groups.Build) > 0 {
		buildArgs = mergeGroupBuild(groups, job.BuildEnv)
	} else if len(job.BuildEnv) != 0 {
		return errors.New("this deployment uses features that require the local host")
	}
	var hooks []store.HookRun
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		hooks, err = tx.HookRuns(job.ID, true)
		return err
	}); err != nil {
		return err
	}
	if len(hooks) > 0 || len(a.endpointJoins(Endpoint{"project", job.ProjectID})) > 0 ||
		len(a.connectionEnv(Endpoint{"project", job.ProjectID})) > 0 {
		return errors.New("deployment hooks and network connections require the local host")
	}
	for _, v := range listResources[Volume](a, "volumes", "") {
		if v.ProjectID == job.ProjectID {
			return errors.New("project volumes require the local host")
		}
	}
	p := job
	timer.start(stageSource)
	p.ID, p.Kind = job.ProjectID, "projects"
	checkout := filepath.Join(a.data, "builds", job.ID)
	if err := os.MkdirAll(filepath.Dir(checkout), 0700); err != nil {
		return err
	}
	defer os.RemoveAll(checkout)
	if err := a.clone(p, checkout, logger); err != nil {
		return errors.New("source checkout unavailable")
	}
	commit, err := a.sourceRevision(p, checkout)
	if err != nil {
		return err
	}
	plan, err := projectCandidates(checkout, p)
	if err != nil {
		return err
	}
	if len(plan) != 1 || plan[0].BuildType != "dockerfile" {
		return errors.New("agents require a single Dockerfile container")
	}
	selected := plan[0]
	b, d := selected.Pipeline.Build, selected.Pipeline.Deploy
	if b.Dockerfile != "Dockerfile" || externalEngine(selected.Pipeline) || b.Image != "" || len(selected.Pipeline.BuildSteps()) > 0 || len(selected.Pipeline.Test.Commands) > 0 ||
		d.Static || d.Image != "" || d.Command != "" || d.HealthDisabled || d.HealthPath != "" && d.HealthPath != "/" ||
		d.ExpectStatus != 0 || d.HealthTimeout != 0 || d.RestartPolicy != "" || len(d.Cron) != 0 || selected.Port < 1 {
		return errors.New("this Dockerfile pipeline requires the local host")
	}
	root, err := checkoutRoot(checkout, selected.RootDir)
	if err != nil {
		return err
	}
	tarball, err := remoteBuildContext(root)
	if err != nil {
		return err
	}
	values, err := a.ownEnvironmentSecrets(job)
	if err != nil {
		return err
	}
	env := map[string]string{"PORT": fmt.Sprint(selected.Port)}
	maps.Copy(env, declarativeRuntimeEnv(withGroupRuntime(Record{Env: job.Env, Pipeline: selected.Pipeline}, groups)))
	maps.Copy(env, values)
	command := agent.Command{ID: store.RandomID(), Operation: "deploy", DeploymentID: job.ID,
		Generation: intent.Generation, Deadline: time.Now().Add(20 * time.Minute).Unix(), Port: selected.Port,
		NoCache: job.NoCache, SourceDigest: agent.Digest(tarball), Context: tarball, Variables: env, BuildArgs: buildArgs}
	app := Record{ID: store.RandomID(), Kind: "apps", Owner: job.Owner, Parent: job.ProjectID, ProjectID: job.ProjectID,
		Name: job.Name, RootDir: selected.RootDir, Port: selected.Port, Pipeline: selected.Pipeline, BuildType: "dockerfile",
		EnvironmentID: job.EnvironmentID, ReleaseID: job.ID, Created: time.Now().UTC()}
	for _, old := range a.store.List("apps", job.Owner) {
		if old.ProjectID == app.ProjectID && old.EnvironmentID == app.EnvironmentID && filepath.Clean(old.RootDir) == filepath.Clean(app.RootDir) {
			app.ID, app.Created = old.ID, old.Created
			break
		}
	}
	revision := Record{ID: store.RandomID(), Kind: "deployments", Owner: job.Owner, Parent: app.ID, AppID: app.ID,
		ProjectID: job.ProjectID, ReleaseID: job.ID, EnvironmentID: job.EnvironmentID, Status: "starting",
		RootDir: selected.RootDir, BuildType: "dockerfile", Port: selected.Port, Name: app.Name, Commit: commit, Created: time.Now().UTC()}
	revision.Pipeline = selected.Pipeline
	var node store.Node
	var placement store.WorkloadPlacement
	timer.start(stageAgent)
	if err := a.store.Tx(func(tx *store.Tx) error {
		target, err := tx.GetEnvironment(job.ProjectID, intent.EnvironmentID)
		if err != nil {
			return err
		}
		policy, err := tx.PlacementPolicy(target.WorkspaceID, "environment", target.ID)
		if errors.Is(err, sql.ErrNoRows) {
			policy, err = tx.PlacementPolicy(target.WorkspaceID, "workspace", target.WorkspaceID)
		}
		if err != nil || policy.PreferredNodeID != nodeID {
			return errors.New("placement policy changed; deploy again")
		}
		node, err = tx.Node(nodeID)
		if err != nil {
			return err
		}
		if len(buildArgs) > 0 && node.Protocol < agent.BuildArgsProtocol {
			return errors.New("upgrade the selected agent before deploying with workspace build variables")
		}
		allowed, err := tx.NodeAvailableToWorkspace(nodeID, target.WorkspaceID)
		if err != nil {
			return err
		}
		var capabilities struct {
			Docker       bool   `json:"docker"`
			Architecture string `json:"architecture"`
		}
		if !allowed || node.State != "ready" || node.LastSeen < time.Now().Add(-nodeStaleAfter).Unix() ||
			!agent.Compatible(node.Protocol) || json.Unmarshal(node.Capabilities, &capabilities) != nil ||
			!capabilities.Docker || capabilities.Architecture != runtime.GOARCH {
			return errors.New("selected agent is not eligible; no local fallback was attempted")
		}
		if _, err := tx.Get(app.ID); errors.Is(err, sql.ErrNoRows) {
			if err := tx.Save(app); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if err := tx.Save(revision); err != nil {
			return err
		}
		if err := writeOutput(tx, revision, "starting", nil); err != nil {
			return err
		}
		placement = store.WorkloadPlacement{ID: store.RandomID(), WorkspaceID: target.WorkspaceID,
			TargetID: job.ID, NodeID: node.ID, Generation: intent.Generation}
		if err := tx.ReserveDeployment(placement, target); err != nil {
			return err
		}
		command.WorkspaceID = target.WorkspaceID
		if err := enqueueNodeCommand(tx, node, placement, command); err != nil {
			return err
		}
		current, err := tx.Get(job.ID)
		if err != nil {
			return err
		}
		current.Commit, current.ContainerReleases, current.Status = commit, []string{revision.ID}, "starting"
		if err := tx.Save(current); err != nil {
			return err
		}
		return tx.SetDeploymentState(job.ID, []string{"building"}, "starting", "")
	}); err != nil {
		return err
	}
	a.publishActivity("", activityScope{kind: scopePlatform})
	a.agents.payloads.Store(command.ID, command)
	defer a.agents.payloads.Delete(command.ID)
	fmt.Fprintf(logger, "Building and starting on agent %s\n", node.Name)
	result, err := a.awaitNodeDeployment(command)
	if err != nil {
		_ = a.store.Update(revision.ID, func(d *Record) { d.Status = "failed" })
		return err
	}
	output := store.ArtifactOutput{LogicalKey: logicalOutputKey(revision.RootDir), Kind: "container", ImageID: result.ImageID,
		RootDir: revision.RootDir, BuildType: revision.BuildType, Port: revision.Port}
	if err := a.sealProjectArtifact(job, commit, []store.ArtifactOutput{output}); err != nil {
		return err
	}
	timer.stop()
	if err := a.store.Tx(func(tx *store.Tx) error {
		current, err := tx.Node(node.ID)
		if err != nil {
			return err
		}
		allowed, err := tx.NodeAvailableToWorkspace(current.ID, placement.WorkspaceID)
		if err != nil {
			return err
		}
		if !allowed || current.State != "ready" || current.Generation != node.Generation || current.LastSeen < time.Now().Add(-nodeStaleAfter).Unix() {
			return errors.New("agent became ineligible before activation")
		}
		revision.Status, revision.RemoteRuntime = "ready", job.ID
		if err := tx.Save(revision); err != nil {
			return err
		}
		if err := writeOutput(tx, revision, "ready", &output); err != nil {
			return err
		}
		if err := tx.SetPlacementState(placement.ID, "reserved", "assigned"); err != nil {
			return err
		}
		return timer.saveActivation(tx, job, timingOutputProfile("agent/"+node.ID, []store.ArtifactOutput{output}))
	}); err != nil {
		return err
	}
	return a.activateProject(job.ProjectID, job.ID, []Record{app}, []string{revision.ID})
}

func enqueueNodeCommand(tx *store.Tx, node store.Node, p store.WorkloadPlacement, c agent.Command) error {
	c.Context, c.Variables, c.BuildArgs = nil, nil, nil
	payload, err := json.Marshal(c)
	if err != nil {
		return err
	}
	if err := tx.InsertNodeCommand(store.NodeCommand{ID: c.ID, NodeID: node.ID, PlacementID: p.ID,
		Generation: node.Generation, Operation: c.Operation, Payload: string(payload), Deadline: c.Deadline}); err != nil {
		return err
	}
	return writeAudit(tx, sessionIdentity{}, "", "node.command.requested", c.ID, "system", activityScope{kind: scopePlatform},
		map[string]string{"node_id": node.ID, "deployment_id": c.DeploymentID, "operation": c.Operation})
}

var errAgentDeploymentOffline = errors.New("agent disconnected before deployment completed")

func (a *Server) awaitNodeDeployment(c agent.Command) (agent.Result, error) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for time.Now().Unix() < c.Deadline {
		var saved store.NodeCommand
		if err := a.store.Tx(func(tx *store.Tx) error {
			var err error
			saved, err = tx.NodeCommand(c.ID)
			if err != nil {
				return err
			}
			n, err := tx.Node(saved.NodeID)
			if err != nil {
				return err
			}
			if n.State == "revoked" || n.Generation != saved.Generation || n.State == "draining" && saved.State == "queued" {
				return errors.New("agent no longer accepts this deployment")
			}
			if !saved.Result.Valid && (n.State == "offline" || n.LastSeen <= time.Now().Add(-nodeOfflineAfter).Unix()) {
				return errAgentDeploymentOffline
			}
			return nil
		}); err != nil {
			return agent.Result{}, err
		}
		if saved.Result.Valid {
			var result agent.Result
			if err := json.Unmarshal([]byte(saved.Result.String), &result); err != nil {
				return result, err
			}
			if !result.OK {
				return result, fmt.Errorf("agent reported %s", result.Code)
			}
			return result, nil
		}
		<-ticker.C
	}
	return agent.Result{}, errors.New("agent deployment timed out")
}

func (a *Server) retireRemoteDeployment(id string) {
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.DeploymentPlacement(id)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		node, err := tx.Node(p.NodeID)
		if err != nil {
			return err
		}
		if p.State != "fencing" {
			if err := tx.SetPlacementState(p.ID, p.State, "fencing"); err != nil {
				return err
			}
		} else {
			var hasStop bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM node_commands WHERE placement_id=? AND operation='stop' AND deadline_at>unixepoch())`, p.ID).Scan(&hasStop); err != nil || hasStop {
				return err
			}
		}
		if node.State == "revoked" {
			return nil
		}
		if _, err := tx.Exec(`UPDATE node_commands SET state='canceled' WHERE placement_id=? AND operation='deploy' AND state IN ('queued','sent')`, p.ID); err != nil {
			return err
		}
		c := agent.Command{ID: store.RandomID(), Operation: "stop", DeploymentID: id, WorkspaceID: p.WorkspaceID,
			Generation: p.Generation, Deadline: time.Now().Add(20 * time.Minute).Unix()}
		return enqueueNodeCommand(tx, node, p, c)
	})
	if err == nil {
		a.publishActivity("", activityScope{kind: scopePlatform})
	}
}

func (a *Server) reconcileRemoteDeployments() {
	rows, err := a.store.DB.Query(`SELECT p.target_id FROM workload_placements p JOIN nodes n ON n.id=p.node_id
		LEFT JOIN environment_deployments d ON d.id=p.target_id
		WHERE p.target_kind='deployment' AND n.kind='agent' AND n.state IN ('ready','draining')
		AND p.state!='released' AND (p.state='fencing' OR d.id IS NULL OR d.state IN ('failed','superseded','cancelled'))
		AND NOT EXISTS (SELECT 1 FROM node_commands c WHERE c.placement_id=p.id AND c.operation='stop' AND c.deadline_at>unixepoch())
		ORDER BY p.target_id LIMIT 100`)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		a.retireRemoteDeployment(id)
	}
}

type boundedBuildContext struct{ bytes.Buffer }

func (b *boundedBuildContext) Write(p []byte) (int, error) {
	if len(p) > agent.MaxBuildContext-b.Len() {
		return 0, errors.New("agent build context exceeds 32 MiB")
	}
	return b.Buffer.Write(p)
}

func remoteBuildContext(root string) ([]byte, error) {
	var buffer boundedBuildContext
	tw := tar.NewWriter(&buffer)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == root {
			return err
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return errors.New("agent build contexts support regular files and directories only")
		}
		h, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		h.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(h); err != nil || !info.Mode().IsRegular() {
			return err
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		_, err = io.Copy(tw, f)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
