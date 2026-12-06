package server

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/catalog"
	"github.com/sammwyy/startship/internal/detect"
	"github.com/sammwyy/startship/internal/store"
)

var blueprintKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
var blueprintSecretRef = regexp.MustCompile(`^\$\{secret:([a-zA-Z0-9_.-]{1,255})\}$`)
var errInvalidBlueprint = errors.New("invalid blueprint")
var errBlueprintNotReady = errors.New("blueprint cannot be applied")

func invalidBlueprint(msg string) error { return fmt.Errorf("%w: %s", errInvalidBlueprint, msg) }

type blueprintPlannedProject struct {
	record  Record
	compose *composeStrategy
	envs    []blueprintPlannedEnvironment
}

type blueprintPlannedEnvironment struct {
	env      store.Environment
	inputs   map[string]map[string]string
	secrets  map[string]string
	bindings map[string]string
}

type blueprintPlan struct {
	preview     blueprintPreview
	projects    []blueprintPlannedProject
	volumes     []Volume
	services    []Service
	connections []Connection
}

type blueprintPlanner struct {
	blueprintPlan
	request  blueprintRequest
	perms    map[string]bool
	required map[string]bool
	missing  bool
}

func (p *blueprintPlanner) change(kind, name, action, reason string) {
	p.preview.Changes = append(p.preview.Changes, blueprintChange{kind, name, action, reason})
	if action == "conflict" {
		p.preview.CanApply = false
	}
}

func (p *blueprintPlanner) name(kind, name string, used map[string]bool, valid func(string) bool, dependent bool) (string, bool, error) {
	name = p.request.Prefix + name
	if !valid(name) {
		return "", false, invalidBlueprint("invalid " + kind + " name with the selected prefix")
	}
	if dependent {
		p.change(kind, name, "skip", "dependency will not be created")
		return name, false, nil
	}
	if used[name] {
		switch p.request.Conflict {
		case "skip":
			p.change(kind, name, "skip", "name already in use")
			return name, false, nil
		case "rename":
			base := name
			for n := 2; ; n++ {
				suffix := fmt.Sprintf("-%d", n)
				max := 63
				if kind == "project" {
					max = 255
				}
				name = strings.ToValidUTF8(base[:min(len(base), max-len(suffix))], "") + suffix
				if !used[name] {
					break
				}
			}
			used[name] = true
			p.change(kind, name, "create", "renamed from "+base)
			return name, true, nil
		default:
			p.change(kind, name, "conflict", "name already in use")
			return name, false, nil
		}
	}
	used[name] = true
	p.change(kind, name, "create", "")
	return name, true, nil
}

func (p *blueprintPlanner) secret(ref, sample string, active bool) (string, error) {
	m := blueprintSecretRef.FindStringSubmatch(ref)
	if m == nil {
		return "", invalidBlueprint("expected a secret placeholder")
	}
	if !active {
		return sample, nil
	}
	p.required[m[1]] = true
	value, supplied := p.request.Secrets[m[1]]
	if !supplied {
		p.missing = true
		return sample, nil
	}
	if strings.ContainsRune(value, 0) {
		return "", invalidBlueprint("secret values must not contain NUL characters")
	}
	return value, nil
}

func (p *blueprintPlanner) envMap(values map[string]string, active bool) (map[string]string, error) {
	out := map[string]string{}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		if !environmentInputName.MatchString(key) {
			return nil, invalidBlueprint("invalid environment variable name")
		}
		v, err := p.secret(values[key], "Blueprint1!", active)
		if err != nil {
			return nil, err
		}
		out[key] = v
	}
	return out, nil
}

func (p *blueprintPlanner) environments(project Record, input blueprintProject, active bool) ([]blueprintPlannedEnvironment, error) {
	names := map[string]bool{}
	production := false
	var envs []blueprintPlannedEnvironment
	if len(input.Environments) == 0 {
		input.Environments = []blueprintEnvironment{{Name: "Production", Production: true, AutoDeploy: input.AutoDeploy}}
	}
	for _, in := range input.Environments {
		if in.RefKind == "" {
			in.RefKind = "default"
		}
		if in.State == "" {
			in.State = "enabled"
		}
		e := store.Environment{ID: randomID(), ProjectID: project.ID, WorkspaceID: project.Parent,
			Kind: "persistent", Production: in.Production}
		patch := environmentPatch{Name: &in.Name, RefKind: &in.RefKind, SourceRef: in.SourceRef,
			AutoDeploy: &in.AutoDeploy, State: &in.State, Limits: &in.Limits}
		if err := patch.apply(&e); err != nil {
			return nil, invalidBlueprint(err.Error())
		}
		if names[e.Name] || production && e.Production {
			return nil, invalidBlueprint("duplicate environment name or production environment")
		}
		names[e.Name], production = true, production || e.Production
		if len(input.Environments) > 1 || !e.Production || e.Name != "Production" || e.RefKind != "default" ||
			e.State != "enabled" || e.AutoDeploy != input.AutoDeploy || in.Limits != (store.EnvironmentLimits{}) {
			if !p.perms["environments.manage"] {
				return nil, errBlueprintForbidden
			}
		}
		if (len(in.Build)+len(in.Runtime)+len(in.Bindings) > 0 && !p.perms["project.environment"]) ||
			(len(in.Secrets) > 0 && !p.perms["environment.secrets.manage"]) ||
			(len(in.Bindings) > 0 && !p.perms["services.manage"]) {
			return nil, errBlueprintForbidden
		}
		build, err := p.envMap(in.Build, active)
		if err != nil {
			return nil, err
		}
		runtime, err := p.envMap(in.Runtime, active)
		if err != nil {
			return nil, err
		}
		secrets, err := p.envMap(in.Secrets, active)
		if err != nil {
			return nil, err
		}
		for _, v := range secrets {
			if v == "" {
				return nil, invalidBlueprint("environment secrets cannot be empty")
			}
		}
		for alias := range in.Bindings {
			if !bindingAlias.MatchString(alias) {
				return nil, invalidBlueprint("invalid service binding alias")
			}
		}
		action := "create"
		if !active {
			action = "skip"
		}
		p.change("environment", project.Name+" / "+e.Name, action, "")
		envs = append(envs, blueprintPlannedEnvironment{e, map[string]map[string]string{"build": build, "runtime": runtime}, secrets, maps.Clone(in.Bindings)})
	}
	if !production {
		return nil, invalidBlueprint("each project needs a production environment")
	}
	return envs, nil
}

func (a *Server) planBlueprint(tx *store.Tx, ws Record, uid string, perms map[string]bool, b stackBlueprint, request blueprintRequest) (blueprintPlan, error) {
	p := blueprintPlanner{request: request, perms: perms, required: map[string]bool{}}
	p.preview = blueprintPreview{Changes: []blueprintChange{}, CanApply: true, Notes: b.Notes}
	if (len(b.Projects) > 0 && !perms["projects.create"]) ||
		(len(b.Services)+len(b.Volumes) > 0 && !perms["services.manage"]) ||
		(len(b.Connections) > 0 && !perms["networks.manage"]) {
		return p.blueprintPlan, errBlueprintForbidden
	}
	projects, err := tx.List("projects", ws.Owner)
	if err != nil {
		return p.blueprintPlan, err
	}
	services, err := blueprintResources[Service](tx, "services", "")
	if err != nil {
		return p.blueprintPlan, err
	}
	volumes, err := blueprintResources[Volume](tx, "volumes", ws.ID)
	if err != nil {
		return p.blueprintPlan, err
	}
	projectNames, serviceNames, volumeNames, ports := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[int]bool{}
	for _, v := range projects {
		if projectWorkspace(v) == ws.ID {
			projectNames[v.Name] = true
		}
	}
	for _, v := range services {
		if v.WorkspaceID == ws.ID {
			serviceNames[v.Name] = true
		}
		ports[v.ExternalPort] = true
	}
	for _, v := range volumes {
		volumeNames[v.Name] = true
	}
	apps, err := blueprintResources[recipeApp](tx, "recipe_apps", "")
	if err != nil {
		return p.blueprintPlan, err
	}
	projectIDs, serviceIDs, volumeIDs := map[string]string{}, map[string]string{}, map[string]string{}
	var allProjects []blueprintPlannedProject
	var allVolumes = map[string]blueprintVolume{}
	serviceVolumeOwners := map[string]string{}
	for _, s := range b.Services {
		if s.Volume != "" {
			if serviceVolumeOwners[s.Volume] != "" {
				return p.blueprintPlan, invalidBlueprint("a volume cannot belong to multiple services")
			}
			serviceVolumeOwners[s.Volume] = s.Key
		}
	}
	validProjectName := func(name string) bool {
		return name != "" && len(name) <= 255 && strings.TrimSpace(name) == name && !strings.ContainsAny(name, "\r\n\t\x00")
	}
	now := time.Now().UTC()
	for _, v := range b.Projects {
		if err := blueprintUniqueKey(projectIDs, v.Key); err != nil {
			return p.blueprintPlan, err
		}
		name, create, err := p.name("project", v.Name, projectNames, validProjectName, false)
		if err != nil {
			return p.blueprintPlan, err
		}
		project, err := p.project(v, ws, name, now, create)
		if err != nil {
			return p.blueprintPlan, err
		}
		if create {
			projectIDs[v.Key] = project.record.ID
		}
		allProjects = append(allProjects, project)
	}
	mounts := map[[2]string]bool{}
	for _, v := range b.Volumes {
		if err := blueprintUniqueKey(volumeIDs, v.Key); err != nil {
			return p.blueprintPlan, err
		}
		allVolumes[v.Key] = v
		projectID, found := projectIDs[v.Project]
		if v.Project == "" && v.MountPath != "" || v.Project != "" && (!found || !validMount(v.MountPath)) {
			return p.blueprintPlan, invalidBlueprint("invalid volume project or mount path")
		}
		if v.Project != "" {
			if !perms["project.settings"] {
				return p.blueprintPlan, errBlueprintForbidden
			}
			mount := [2]string{v.Project, v.MountPath}
			if mounts[mount] {
				return p.blueprintPlan, invalidBlueprint("duplicate volume mount path")
			}
			mounts[mount] = true
		}
		name, create, err := p.name("volume", v.Name, volumeNames, serviceName.MatchString, v.Project != "" && projectID == "")
		if err != nil {
			return p.blueprintPlan, err
		}
		if create {
			id := randomID()
			volumeIDs[v.Key] = id
			p.volumes = append(p.volumes, Volume{ID: id, Name: name, WorkspaceID: ws.ID, ProjectID: projectID,
				MountPath: v.MountPath, CreatedBy: uid, Created: now})
		}
	}
	index, _ := a.serviceRegistry()
	for _, v := range b.Services {
		if err := blueprintUniqueKey(serviceIDs, v.Key); err != nil {
			return p.blueprintPlan, err
		}
		e, found := index.Lookup(v.Engine)
		if !found {
			return p.blueprintPlan, invalidBlueprint("unknown service engine")
		}
		volume, hasVolume := allVolumes[v.Volume]
		if v.Volume != "" && (!hasVolume || volume.Project != "" || e.DataPath == "") {
			return p.blueprintPlan, invalidBlueprint("invalid service volume")
		}
		if v.ExternalPort < 0 || v.ExternalPort > 65535 {
			return p.blueprintPlan, invalidBlueprint("invalid service port")
		}
		name, create, err := p.name("service", v.Name, serviceNames, serviceName.MatchString, hasVolume && volumeIDs[v.Volume] == "")
		if err != nil {
			return p.blueprintPlan, err
		}
		port := v.ExternalPort
		if create && port != 0 && (ports[port] || a.daemonPortReserved(port) || slices.ContainsFunc(apps, func(app recipeApp) bool {
			return recipePortUsed(app, port, "tcp")
		})) {
			action := "conflict"
			if request.Conflict == "skip" {
				action = "skip"
			}
			p.preview.Changes[len(p.preview.Changes)-1].Action = action
			p.preview.Changes[len(p.preview.Changes)-1].Reason = "external port already in use"
			p.preview.CanApply = p.preview.CanApply && action != "conflict"
			create = false
			delete(serviceNames, name)
		}
		cfg, err := p.serviceConfig(v, e, create)
		if err != nil {
			return p.blueprintPlan, err
		}
		if !create {
			continue
		}
		ports[port] = true
		id, volumeID := randomID(), volumeIDs[v.Volume]
		serviceIDs[v.Key] = id
		if volumeID == "" && e.DataPath != "" {
			volumeName, ok, err := p.name("volume", v.Name+"-data", volumeNames, serviceName.MatchString, false)
			if err != nil {
				return p.blueprintPlan, err
			}
			if !ok {
				return p.blueprintPlan, invalidBlueprint("provide a distinct name for the service data volume")
			}
			volumeID = randomID()
			p.volumes = append(p.volumes, Volume{ID: volumeID, WorkspaceID: ws.ID, Name: volumeName, Created: now, CreatedBy: uid})
		}
		p.services = append(p.services, Service{ID: id, WorkspaceID: ws.ID, Name: name, Engine: e.ID, Definition: &e,
			Version: v.Version, Config: cfg, ExternalPort: port, VolumeID: volumeID, Status: "stopped",
			Created: now, Updated: now, CreatedBy: uid})
	}
	volumeServices := map[string]string{}
	for _, s := range p.services {
		volumeServices[s.VolumeID] = s.ID
	}
	p.volumes = slices.DeleteFunc(p.volumes, func(v Volume) bool {
		for key, id := range volumeIDs {
			if id == v.ID && serviceVolumeOwners[key] != "" && serviceIDs[serviceVolumeOwners[key]] == "" {
				for i := range p.preview.Changes {
					change := &p.preview.Changes[i]
					if change.Kind == "volume" && change.Name == v.Name && change.Action == "create" {
						change.Action, change.Reason = "skip", "service will not be created"
					}
				}
				return true
			}
		}
		return false
	})
	for i := range p.volumes {
		p.volumes[i].ServiceID = volumeServices[p.volumes[i].ID]
	}
	for _, project := range allProjects {
		for _, env := range project.envs {
			for _, alias := range slices.Sorted(maps.Keys(env.bindings)) {
				id, exists := serviceIDs[env.bindings[alias]]
				if !exists {
					return p.blueprintPlan, invalidBlueprint("binding references an unknown service")
				}
				name := project.record.Name + " / " + env.env.Name + " / " + alias
				if id == "" || project.record.ID == "" {
					delete(env.bindings, alias)
					p.change("binding", name, "skip", "dependency will not be created")
				} else {
					env.bindings[alias] = id
					p.change("binding", name, "create", "")
				}
			}
		}
		if project.record.ID != "" {
			p.projects = append(p.projects, project)
		}
	}
	if err := p.planConnections(b.Connections, ws.ID, uid, now, projectIDs, serviceIDs); err != nil {
		return p.blueprintPlan, err
	}
	p.preview.RequiredSecrets = append([]string{}, slices.Sorted(maps.Keys(p.required))...)
	p.preview.CanApply = p.preview.CanApply && !p.missing
	return p.blueprintPlan, nil
}

func blueprintUniqueKey(index map[string]string, key string) error {
	if _, exists := index[key]; exists || !blueprintKey.MatchString(key) {
		return invalidBlueprint("invalid or duplicate resource key")
	}
	index[key] = ""
	return nil
}

func (p *blueprintPlanner) project(v blueprintProject, ws Record, name string, now time.Time, create bool) (blueprintPlannedProject, error) {
	r := Record{Kind: "projects", Name: name, Owner: ws.Owner, WorkspaceID: ws.ID, Parent: ws.ID, Created: now,
		GitURL: v.GitURL, Branch: v.Branch, RootDir: v.RootDir, BuildType: v.BuildType, Pipeline: v.Pipeline,
		Port: v.Port, TestCommand: v.TestCommand, SleepAfter: v.SleepAfter, Previews: v.Previews, AutoDeploy: v.AutoDeploy}
	project := blueprintPlannedProject{record: r, compose: v.Compose}
	if r.RootDir == "" {
		r.RootDir = "."
	}
	if r.BuildType == "" {
		r.BuildType = "auto"
	}
	if !safeRoot(r.RootDir) || !detect.ValidBuildType(r.BuildType) || r.Port < 0 || r.Port > 65535 ||
		r.SleepAfter < 0 || r.SleepAfter > 10080 || r.BuildType == "custom" && r.Pipeline == nil {
		return project, invalidBlueprint("invalid project configuration")
	}
	if r.Pipeline != nil {
		if err := r.Pipeline.Validate(); err != nil {
			return project, invalidBlueprint("invalid pipeline: " + err.Error())
		}
	}
	if v.Compose != nil && v.Compose.validate() != nil {
		return project, invalidBlueprint("invalid Compose strategy")
	}
	if r.GitURL != "" {
		if detect.ValidateGit(r.GitURL) != nil || blueprintGitURL(r.GitURL) != r.GitURL {
			return project, invalidBlueprint("use a portable Git URL without inline credentials")
		}
		if r.Branch == "" {
			r.Branch = "main"
		}
		r.WebhookSecret = randomID()
	} else if v.GitToken != "" {
		return project, invalidBlueprint("a Git token needs a Git URL")
	}
	if len(v.Env) > 0 && !p.perms["project.environment"] {
		return project, errBlueprintForbidden
	}
	var err error
	if v.GitToken != "" {
		r.GitToken, err = p.secret(v.GitToken, "Blueprint1!", create)
		if err != nil {
			return project, err
		}
	}
	r.Env, err = p.envMap(v.Env, create)
	if err != nil {
		return project, err
	}
	if create {
		r.ID = randomID()
	}
	project.record = r
	project.envs, err = p.environments(r, v, create)
	for _, e := range project.envs {
		if e.env.Production {
			project.record.AutoDeploy = e.env.AutoDeploy
		}
	}
	return project, err
}

func (p *blueprintPlanner) serviceConfig(v blueprintService, engine catalog.Engine, create bool) (map[string]string, error) {
	cfg := maps.Clone(v.Config)
	if cfg == nil {
		cfg = map[string]string{}
	}
	for _, f := range engine.Fields {
		value, exists := cfg[f.Key]
		if !exists {
			continue
		}
		if f.Type == "password" || f.Generate || strings.HasPrefix(value, "${secret:") {
			sample := "Blueprint1!"
			if f.Key == "external_host" {
				sample = "example.test"
			}
			var err error
			cfg[f.Key], err = p.secret(value, sample, create)
			if err != nil {
				return nil, err
			}
		}
	}
	cfg, err := catalog.Validate(engine, v.Version, cfg)
	if err != nil {
		return nil, invalidBlueprint("invalid service configuration: " + err.Error())
	}
	return cfg, nil
}

func (p *blueprintPlanner) planConnections(connections []blueprintConnection, ws, uid string, now time.Time, projects, services map[string]string) error {
	endpoints := map[string]map[string]string{"project": projects, "service": services}
	pairs, aliases := map[[2]blueprintEndpoint]bool{}, map[blueprintEndpoint]map[string]bool{}
	for _, v := range connections {
		from, fromOK := endpoints[v.From.Kind][v.From.Key]
		to, toOK := endpoints[v.To.Kind][v.To.Key]
		if !fromOK || !toOK || v.From == v.To || !serviceName.MatchString(v.Alias) {
			return invalidBlueprint("invalid connection endpoints or alias")
		}
		if (v.From.Kind == "project" || v.To.Kind == "project") && !p.perms["project.settings"] {
			return errBlueprintForbidden
		}
		pair := [2]blueprintEndpoint{v.From, v.To}
		alias := envPrefix(v.Alias)
		if pairs[pair] || aliases[v.From][alias] {
			return invalidBlueprint("duplicate connection or alias")
		}
		pairs[pair] = true
		if aliases[v.From] == nil {
			aliases[v.From] = map[string]bool{}
		}
		aliases[v.From][alias] = true
		name := v.From.Key + " / " + v.Alias
		if from == "" || to == "" {
			p.change("connection", name, "skip", "dependency will not be created")
			continue
		}
		p.change("connection", name, "create", "")
		p.connections = append(p.connections, Connection{ID: randomID(), WorkspaceID: ws, Alias: v.Alias,
			From: Endpoint{v.From.Kind, from}, To: Endpoint{v.To.Kind, to}, Created: now, CreatedBy: uid})
	}
	return nil
}

func insertBlueprintResource(tx *store.Tx, table, id, ws string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO "+table+" VALUES(?,?,?)", id, ws, string(body))
	return err
}

func (a *Server) writeBlueprint(tx *store.Tx, plan blueprintPlan) error {
	for _, v := range plan.services {
		if err := insertBlueprintResource(tx, "services", v.ID, v.WorkspaceID, v); err != nil {
			return err
		}
	}
	for _, v := range plan.volumes {
		if err := insertBlueprintResource(tx, "volumes", v.ID, v.WorkspaceID, v); err != nil {
			return err
		}
	}
	for _, c := range plan.connections {
		if err := insertBlueprintResource(tx, "connections", c.ID, c.WorkspaceID, c); err != nil {
			return err
		}
	}
	for _, p := range plan.projects {
		if err := tx.Save(p.record); err != nil {
			return err
		}
		kind, config := "standard", []byte("{}")
		if p.compose != nil {
			kind = "compose"
			var err error
			config, err = json.Marshal(p.compose)
			if err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT INTO project_deploy_strategies(project_id,kind,config) VALUES(?,?,?)", p.record.ID, kind, string(config)); err != nil {
			return err
		}
		for _, e := range p.envs {
			if err := a.writeBlueprintEnvironment(tx, e); err != nil {
				return err
			}
		}
	}
	return nil
}

func (a *Server) writeBlueprintEnvironment(tx *store.Tx, e blueprintPlannedEnvironment) error {
	if err := tx.CreateEnvironment(e.env); err != nil {
		return err
	}
	if err := tx.ReplaceEnvironmentInputs(e.env.ID, e.inputs); err != nil {
		return err
	}
	for alias, id := range e.bindings {
		if _, err := tx.Exec("INSERT INTO environment_service_bindings(id,environment_id,workspace_id,service_id,alias) VALUES(?,?,?,?,?)",
			randomID(), e.env.ID, e.env.WorkspaceID, id, alias); err != nil {
			return err
		}
	}
	if len(e.secrets) == 0 {
		return nil
	}
	box, err := a.environmentCipher(true)
	if err != nil {
		return err
	}
	for name, value := range e.secrets {
		id := randomID()
		nonce := make([]byte, box.NonceSize())
		if _, err := rand.Read(nonce); err != nil {
			return err
		}
		sealed := box.Seal(nonce, nonce, []byte(value), environmentSecretAAD(e.env.ID, name, id))
		if _, err := tx.Exec("INSERT INTO environment_secret_versions(id,environment_id,name,version,ciphertext) VALUES(?,?,?,1,?)",
			id, e.env.ID, name, sealed); err != nil {
			return err
		}
	}
	return nil
}

func (a *Server) importBlueprintAPI(w http.ResponseWriter, r *http.Request, ws Record, uid string, perms map[string]bool, apply bool) {
	var req blueprintRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&req) != nil || decoder.Decode(new(any)) != io.EOF {
		fail(w, 400, "invalid blueprint request")
		return
	}
	if len(req.YAML) > 1<<20 || len(req.Prefix) > 60 || strings.ContainsAny(req.Prefix, "\r\n\t\x00") {
		fail(w, 400, "blueprint or prefix is too large or invalid")
		return
	}
	if req.Conflict != "" && req.Conflict != "fail" && req.Conflict != "skip" && req.Conflict != "rename" {
		fail(w, 400, "conflict strategy must be fail, skip or rename")
		return
	}
	b, err := parseBlueprint(req.YAML)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	var plan blueprintPlan
	var createdVolumes []Volume
	scope := activityScope{kind: scopeWorkspace, id: ws.ID, workspace: ws.ID}
	if apply {
		a.resourcesMu.Lock()
		defer a.resourcesMu.Unlock()
	}
	err = a.store.Tx(func(tx *store.Tx) error {
		current, err := tx.Get(ws.ID)
		if err != nil || current.Kind != "workspaces" {
			return errors.New("workspace no longer available")
		}
		plan, err = a.planBlueprint(tx, current, uid, perms, b, req)
		if err != nil || !apply {
			return err
		}
		if !plan.preview.CanApply {
			return errBlueprintNotReady
		}
		if err := a.writeBlueprint(tx, plan); err != nil {
			return err
		}
		for _, v := range plan.volumes {
			if _, err := a.serviceDocker("volume", "create", volumeName(v.ID)); err != nil {
				return err
			}
			createdVolumes = append(createdVolumes, v)
		}
		return writeAudit(tx, requestSession(r.Context()), uid, "blueprint.apply", "Stack blueprint", "system", scope, nil)
	})
	if err != nil {
		cleanupFailed := false
		for _, v := range createdVolumes {
			if _, err := a.serviceDocker("volume", "rm", volumeName(v.ID)); err != nil {
				cleanupFailed = true
			}
		}
		switch {
		case cleanupFailed:
			fail(w, 500, "import rolled back, but an empty Docker volume could not be removed")
		case errors.Is(err, errBlueprintForbidden):
			forbidden(w)
		case errors.Is(err, errBlueprintNotReady):
			reply(w, 409, struct {
				blueprintPreview
				Error string `json:"error"`
			}{plan.preview, "resolve conflicts and supply all required secrets before applying"})
		case errors.Is(err, errInvalidBlueprint):
			fail(w, 400, err.Error())
		default:
			fail(w, 500, "could not process blueprint")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if apply {
		for _, v := range plan.volumes {
			a.store.Notify(Record{ID: v.ID, Kind: "volumes", WorkspaceID: ws.ID})
		}
		for _, v := range plan.services {
			a.store.Notify(Record{ID: v.ID, Kind: "services", WorkspaceID: ws.ID})
		}
		for _, c := range plan.connections {
			a.store.Notify(Record{ID: c.ID, Kind: "connections", WorkspaceID: ws.ID})
		}
		a.publishActivity(uid, scope)
		reply(w, 201, plan.preview)
		return
	}
	reply(w, 200, plan.preview)
}
