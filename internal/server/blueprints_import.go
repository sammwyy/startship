package server

import (
	"context"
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
	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
)

var blueprintKey = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,63}$`)
var blueprintSecretRef = regexp.MustCompile(`^\$\{secret:([a-zA-Z0-9_.-]{1,255})\}$`)
var errInvalidBlueprint = errors.New("invalid blueprint")
var errBlueprintNotReady = errors.New("blueprint cannot be applied")
var errBlueprintCleanup = errors.New("import rolled back, but an empty Docker volume could not be removed")

func invalidBlueprint(msg string) error { return fmt.Errorf("%w: %s", errInvalidBlueprint, msg) }

type blueprintPlannedProject struct {
	record  Record
	compose *composeStrategy
	envs    []blueprintPlannedEnvironment
	update  bool
	save    bool
}

type blueprintPlannedEnvironment struct {
	env      store.Environment
	inputs   map[string]map[string]string
	secrets  map[string]string
	bindings map[string]string
	update   bool
	changed  bool
	change   int
}

type blueprintPlan struct {
	preview       blueprintPreview
	projects      []blueprintPlannedProject
	volumes       []Volume
	services      []Service
	connections   []Connection
	extra         []func(*store.Tx) error
	existing      map[string]bool
	notifications []Record
}

type blueprintPlanner struct {
	blueprintPlan
	server         *Server
	gitPolicy      GitSourcePolicy
	request        blueprintRequest
	perms          map[string]bool
	required       map[string]bool
	missing        bool
	matched        map[string]bool
	reuse          map[string]string
	servicePorts   map[int]bool
	backupServices map[string]bool
	domains        []WorkspaceDomain
	projectPerms   map[string]map[string]bool
}

func (p *blueprintPlanner) change(kind, name, action, reason string) {
	p.preview.Changes = append(p.preview.Changes, blueprintChange{kind, name, action, reason})
	if action == "conflict" {
		p.preview.CanApply = false
	}
}

func (p *blueprintPlanner) name(kind, name string, used map[string]bool, valid func(string) bool, dependent bool) (string, bool, error) {
	return p.named(kind, p.request.Prefix+name, used, valid, dependent, func(name string) string { return name })
}

func (p *blueprintPlanner) named(kind, name string, used map[string]bool, valid func(string) bool, dependent bool, fold func(string) string) (string, bool, error) {
	if !valid(name) {
		return "", false, invalidBlueprint("invalid " + kind + " name with the selected prefix")
	}
	if dependent {
		p.change(kind, name, "skip", "dependency will not be created")
		return name, false, nil
	}
	if used[fold(name)] {
		if p.request.Mode == "sync" {
			key := kind + "\x00" + fold(name)
			if p.matched[key] {
				return "", false, invalidBlueprint("duplicate " + kind + " name")
			}
			p.matched[key] = true
			p.change(kind, name, "update", "")
			return name, true, nil
		}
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
				if !used[fold(name)] {
					break
				}
			}
			used[fold(name)] = true
			p.change(kind, name, "create", "renamed from "+base)
			return name, true, nil
		default:
			p.change(kind, name, "conflict", "name already in use")
			return name, false, nil
		}
	}
	used[fold(name)] = true
	p.matched[kind+"\x00"+fold(name)] = true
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
	value, supplied := p.request.Secrets[m[1]]
	if !supplied {
		if value, ok := p.reuse[ref]; ok {
			return value, nil
		}
	}
	p.required[m[1]] = true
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
		patch := environments.Patch{Name: &in.Name, RefKind: &in.RefKind, SourceRef: in.SourceRef,
			AutoDeploy: &in.AutoDeploy, State: &in.State, Limits: &in.Limits}
		if err := patch.Apply(&e); err != nil {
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
		envs = append(envs, blueprintPlannedEnvironment{env: e, inputs: map[string]map[string]string{"build": build, "runtime": runtime}, secrets: secrets, bindings: maps.Clone(in.Bindings), changed: true, change: len(p.preview.Changes) - 1})
	}
	if !production {
		return nil, invalidBlueprint("each project needs a production environment")
	}
	return envs, nil
}

func (a *Server) planBlueprint(tx *store.Tx, ws Record, x *access, perms map[string]bool, projectPerms map[string]map[string]bool, b stackBlueprint, request blueprintRequest) (blueprintPlan, error) {
	uid := x.uid
	p := blueprintPlanner{server: a, gitPolicy: platformPoliciesFrom(tx).GitSource, request: request, perms: perms, projectPerms: projectPerms, required: map[string]bool{}, matched: map[string]bool{}}
	p.existing = map[string]bool{}
	p.backupServices = map[string]bool{}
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
	oldProjects, oldServices, oldVolumes := map[string]Record{}, map[string]Service{}, map[string]Volume{}
	for _, v := range projects {
		if projectWorkspace(v) == ws.ID {
			projectNames[v.Name] = true
			oldProjects[v.Name] = v
		}
	}
	for _, v := range services {
		if v.WorkspaceID == ws.ID {
			serviceNames[v.Name] = true
			oldServices[v.Name] = v
		}
		ports[v.ExternalPort] = true
	}
	p.servicePorts = ports
	for _, v := range volumes {
		volumeNames[v.Name] = true
		oldVolumes[v.Name] = v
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
		change := len(p.preview.Changes) - 1
		old := oldProjects[name]
		var oldEnvs []store.Environment
		if request.Mode == "sync" && old.ID != "" {
			for _, permission := range blueprintProjectPermissionKeys {
				if !projectPerms[old.ID][permission] {
					return p.blueprintPlan, errBlueprintForbidden
				}
			}
			oldEnvs, err = a.blueprintProjectSecrets(tx, &p, x, old, v)
			if err != nil {
				return p.blueprintPlan, err
			}
		}
		project, err := p.project(v, ws, name, now, create)
		p.reuse = nil
		if err != nil {
			return p.blueprintPlan, err
		}
		if create {
			project.save = true
			if oldEnvs != nil {
				if err := a.reconcileBlueprintProject(tx, x, &p, old, oldEnvs, &project, v, change); err != nil {
					return p.blueprintPlan, err
				}
			}
			if err := p.planGitHub(tx, &project, v, change); err != nil {
				return p.blueprintPlan, err
			}
			for i, env := range v.Environments {
				if env.Access != nil {
					if err := p.planAccess(tx, x, old, &project.envs[i], *env.Access); err != nil {
						return p.blueprintPlan, err
					}
				}
			}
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
			old := oldVolumes[name]
			if request.Mode == "sync" && old.ID != "" {
				if old.Purpose != "" || old.ServiceID != "" && serviceVolumeOwners[v.Key] == "" {
					return p.blueprintPlan, invalidBlueprint("volume name belongs to a volume managed outside this blueprint")
				}
				if old.ProjectID != "" && old.ProjectID != projectID {
					p.change("volume mount", name, "conflict", "sync cannot move an existing project's volume to another owner")
				}
				id = old.ID
				p.existing[id] = true
			}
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
		old := oldServices[name]
		update := request.Mode == "sync" && old.ID != ""
		if create && port != 0 && (!update || port != old.ExternalPort) && (ports[port] || a.daemonPortReserved(port) || slices.ContainsFunc(apps, func(app recipeApp) bool {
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
		if update && old.Engine == v.Engine {
			p.reuse = map[string]string{}
			p.reuseMap(v.Config, old.Config)
		}
		cfg, err := p.serviceConfig(v, e, create)
		p.reuse = nil
		if err != nil {
			return p.blueprintPlan, err
		}
		if !create {
			continue
		}
		ports[port] = true
		id, volumeID := randomID(), volumeIDs[v.Volume]
		change := len(p.preview.Changes) - 1
		if update {
			id = old.ID
			p.existing[id] = true
			if v.Volume == "" && e.DataPath != "" {
				volumeID = old.VolumeID
			}
		}
		if update && (old.Engine != e.ID || old.VolumeID != volumeID) {
			p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "sync cannot change an existing service's engine or move its data volume"
			p.preview.CanApply = false
			continue
		}
		for _, volume := range oldVolumes {
			if volume.ID == volumeID && volume.ServiceID != "" && volume.ServiceID != id {
				p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "data volume belongs to another service"
				p.preview.CanApply = false
			}
		}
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
		p.backupServices[id] = volumeID != ""
		service := Service{ID: id, WorkspaceID: ws.ID, Name: name, Engine: e.ID, Definition: &e,
			Version: v.Version, Config: cfg, ExternalPort: port, VolumeID: volumeID, Status: "stopped",
			Created: now, Updated: now, CreatedBy: uid}
		if update {
			service = old
			service.Engine, service.Definition, service.Version, service.Config, service.ExternalPort, service.VolumeID = e.ID, &e, v.Version, cfg, port, volumeID
			if old.Engine == service.Engine && old.Version == service.Version && maps.Equal(old.Config, cfg) && old.ExternalPort == port && old.VolumeID == volumeID {
				p.preview.Changes[change].Action = "unchanged"
				continue
			}
			if old.Status != "stopped" && old.Status != "" {
				p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "stop the service before changing its configuration"
				p.preview.CanApply = false
				continue
			}
			service.Updated = now
		}
		p.services = append(p.services, service)
	}
	volumeServices := map[string]string{}
	for _, s := range p.services {
		volumeServices[s.VolumeID] = s.ID
	}
	for _, s := range oldServices {
		if volumeServices[s.VolumeID] == "" {
			volumeServices[s.VolumeID] = s.ID
		}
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
	for i := range p.volumes {
		v := &p.volumes[i]
		if p.existing[v.ID] {
			old := oldVolumes[v.Name]
			v.Created, v.CreatedBy = old.Created, old.CreatedBy
		}
		for _, old := range oldVolumes {
			if v.ID != old.ID && v.ProjectID != "" && v.ProjectID == old.ProjectID && v.MountPath == old.MountPath {
				p.change("volume mount", v.Name, "conflict", "mount path is already in use")
			}
		}
	}
	p.volumes = slices.DeleteFunc(p.volumes, func(v Volume) bool {
		if !p.existing[v.ID] {
			return false
		}
		old := oldVolumes[v.Name]
		if old.ProjectID != v.ProjectID || old.MountPath != v.MountPath || old.ServiceID != v.ServiceID {
			return false
		}
		for i := range p.preview.Changes {
			change := &p.preview.Changes[i]
			if change.Kind == "volume" && change.Name == v.Name {
				change.Action = "unchanged"
			}
		}
		return true
	})
	for _, project := range allProjects {
		for i := range project.envs {
			env := &project.envs[i]
			previous := map[string]string{}
			if env.update {
				bindings, err := tx.EnvironmentBindings(env.env.ID)
				if err != nil {
					return p.blueprintPlan, err
				}
				for _, binding := range bindings {
					previous[binding.Alias] = binding.ServiceID
				}
			}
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
					action := "create"
					if old, ok := previous[alias]; ok {
						action = "update"
						if old == id {
							action = "unchanged"
						}
					}
					p.change("binding", name, action, "")
				}
			}
			if env.update && !maps.Equal(previous, env.bindings) {
				if !perms["services.manage"] {
					return p.blueprintPlan, errBlueprintForbidden
				}
				env.changed = true
				p.preview.Changes[env.change].Action = "update"
			}
		}
		if project.record.ID != "" {
			p.projects = append(p.projects, project)
		}
	}
	if err := p.planConnections(tx, b.Connections, ws.ID, uid, now, projectIDs, serviceIDs); err != nil {
		return p.blueprintPlan, err
	}
	if err := a.planBlueprintExtras(tx, &p, ws.ID, uid, b, projectIDs, serviceIDs, apps); err != nil {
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
		if p.server.validateGitSourceWithPolicy(r.GitURL, p.gitPolicy, false) != nil || blueprintGitURL(r.GitURL) != r.GitURL {
			return project, invalidBlueprint("use an allowed portable Git URL without inline credentials")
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

func (p *blueprintPlanner) planConnections(tx *store.Tx, connections []blueprintConnection, ws, uid string, now time.Time, projects, services map[string]string) error {
	old, err := blueprintResources[Connection](tx, "connections", ws)
	if err != nil {
		return err
	}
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
		c := Connection{ID: randomID(), WorkspaceID: ws, Alias: v.Alias,
			From: Endpoint{v.From.Kind, from}, To: Endpoint{v.To.Kind, to}, Created: now, CreatedBy: uid}
		action := "create"
		for _, existing := range old {
			if c.From == existing.From && c.To == existing.To && p.request.Mode == "sync" {
				action = "update"
				c.ID, c.Created, c.CreatedBy = existing.ID, existing.Created, existing.CreatedBy
				if c.Alias == existing.Alias {
					action = "unchanged"
				}
			} else if c.From == existing.From && envPrefix(c.Alias) == envPrefix(existing.Alias) {
				action = "conflict"
				break
			}
		}
		p.change("connection", name, action, "")
		if action == "create" || action == "update" {
			p.connections = append(p.connections, c)
		}
	}
	return nil
}

func insertBlueprintResource(tx *store.Tx, table, id, ws string, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = tx.Exec("INSERT INTO "+table+" VALUES(?,?,?) ON CONFLICT(id) DO UPDATE SET body=excluded.body", id, ws, string(body))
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
		if p.save {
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
			if _, err := tx.Exec("INSERT INTO project_deploy_strategies(project_id,kind,config) VALUES(?,?,?) ON CONFLICT(project_id) DO UPDATE SET kind=excluded.kind,config=excluded.config", p.record.ID, kind, string(config)); err != nil {
				return err
			}
		}
		for _, e := range p.envs {
			if e.changed {
				if err := a.writeBlueprintEnvironment(tx, e); err != nil {
					return err
				}
			}
		}
	}
	for _, write := range plan.extra {
		if err := write(tx); err != nil {
			return err
		}
	}
	return nil
}

func (a *Server) writeBlueprintEnvironment(tx *store.Tx, e blueprintPlannedEnvironment) error {
	if e.update {
		if err := tx.UpdateEnvironment(e.env); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM environment_service_bindings WHERE environment_id=?", e.env.ID); err != nil {
			return err
		}
	} else if err := tx.CreateEnvironment(e.env); err != nil {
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
		sealed := box.Seal(nonce, nonce, []byte(value), []byte(environments.SecretAAD(e.env.ID, name, id)))
		if _, err := tx.Exec(`INSERT INTO environment_secret_versions(id,environment_id,name,version,ciphertext)
			VALUES(?,?,?,(SELECT coalesce(max(version),0)+1 FROM environment_secret_versions WHERE environment_id=? AND name=?),?)`,
			id, e.env.ID, name, e.env.ID, name, sealed); err != nil {
			return err
		}
	}
	return nil
}

func (a *Server) importBlueprintAPI(w http.ResponseWriter, r *http.Request, ws Record, x *access, perms map[string]bool, apply bool) {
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
	if req.Mode != "" && req.Mode != "import" && req.Mode != "sync" || req.Mode == "sync" && req.Conflict != "" && req.Conflict != "fail" {
		fail(w, 400, "mode must be import or sync; sync does not accept a conflict strategy")
		return
	}
	b, err := parseBlueprint(req.YAML)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	preview, err := a.reconcileBlueprint(r.Context(), ws, x, perms, b, req, apply, false)
	if err != nil {
		switch {
		case errors.Is(err, errBlueprintCleanup):
			fail(w, 500, errBlueprintCleanup.Error())
		case errors.Is(err, errBlueprintForbidden):
			forbidden(w)
		case errors.Is(err, errBlueprintNotReady):
			reply(w, 409, struct {
				blueprintPreview
				Error string `json:"error"`
			}{preview, "resolve conflicts and supply all required secrets before applying"})
		case errors.Is(err, errInvalidBlueprint):
			fail(w, 400, err.Error())
		default:
			fail(w, 500, "could not process blueprint")
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if apply {
		reply(w, 201, preview)
		return
	}
	reply(w, 200, preview)
}

func blueprintHasChanges(preview blueprintPreview) bool {
	return slices.ContainsFunc(preview.Changes, func(c blueprintChange) bool {
		return c.Action == "create" || c.Action == "update" || c.Action == "delete"
	})
}

func (a *Server) reconcileBlueprint(ctx context.Context, ws Record, x *access, perms map[string]bool, b stackBlueprint, req blueprintRequest, apply, automatic bool) (blueprintPreview, error) {
	uid, action, actor := x.uid, "blueprint.apply", "system"
	if automatic {
		uid, action, actor = "", "gitops.apply", "GitOps"
	}
	var plan blueprintPlan
	var createdVolumes []Volume
	scope := activityScope{kind: scopeWorkspace, id: ws.ID, workspace: ws.ID}
	if apply {
		a.resourcesMu.Lock()
		defer a.resourcesMu.Unlock()
	}
	projectPerms := map[string]map[string]bool{}
	if req.Mode == "sync" {
		for _, project := range a.store.List("projects", ws.Owner) {
			if projectWorkspace(project) == ws.ID {
				projectPerms[project.ID] = x.at(ws.ID, project.ID)
			}
		}
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		current, err := tx.Get(ws.ID)
		if err != nil || current.Kind != "workspaces" {
			return errors.New("workspace no longer available")
		}
		plan, err = a.planBlueprint(tx, current, x, perms, projectPerms, b, req)
		if err != nil || !apply {
			return err
		}
		if !plan.preview.CanApply {
			return errBlueprintNotReady
		}
		if automatic && !blueprintHasChanges(plan.preview) {
			return nil
		}
		if err := a.writeBlueprint(tx, plan); err != nil {
			return err
		}
		for _, v := range plan.volumes {
			if plan.existing[v.ID] {
				continue
			}
			if _, err := a.serviceDocker("volume", "create", volumeName(v.ID)); err != nil {
				return err
			}
			createdVolumes = append(createdVolumes, v)
		}
		if req.Mode == "sync" && !blueprintHasChanges(plan.preview) {
			return nil
		}
		return writeAudit(tx, requestSession(ctx), uid, action, "Stack blueprint", actor, scope, nil)
	})
	if err != nil {
		for _, v := range createdVolumes {
			if _, cleanupErr := a.serviceDocker("volume", "rm", volumeName(v.ID)); cleanupErr != nil {
				err = errBlueprintCleanup
			}
		}
		return plan.preview, err
	}
	if apply && (!automatic || blueprintHasChanges(plan.preview)) {
		for _, record := range plan.notifications {
			a.store.Notify(record)
		}
		for _, project := range plan.projects {
			if slices.ContainsFunc(project.envs, func(e blueprintPlannedEnvironment) bool { return e.changed }) {
				a.live.publish(liveEvent{changeKey: "environments:" + project.record.ID, record: project.record})
			}
		}
		for _, v := range plan.volumes {
			a.store.Notify(Record{ID: v.ID, Kind: "volumes", WorkspaceID: ws.ID})
		}
		for _, v := range plan.services {
			a.store.Notify(Record{ID: v.ID, Kind: "services", WorkspaceID: ws.ID})
		}
		for _, c := range plan.connections {
			a.store.Notify(Record{ID: c.ID, Kind: "connections", WorkspaceID: ws.ID})
		}
		if slices.ContainsFunc(plan.preview.Changes, func(c blueprintChange) bool {
			return (c.Kind == "domain" || c.Kind == "domain grant" || c.Kind == "app") && (c.Action == "create" || c.Action == "update" || c.Action == "delete")
		}) {
			a.publishDomains(ws.ID)
			a.refresh()
		} else if slices.ContainsFunc(plan.projects, func(project blueprintPlannedProject) bool {
			return slices.ContainsFunc(project.envs, func(e blueprintPlannedEnvironment) bool { return e.changed })
		}) {
			a.refreshTLSCertificates()
		}
		if slices.ContainsFunc(plan.preview.Changes, func(c blueprintChange) bool {
			return strings.HasPrefix(c.Kind, "backup ") && (c.Action == "create" || c.Action == "update" || c.Action == "delete")
		}) {
			a.backupsChanged(ws.ID)
		}
		a.publishActivity(uid, scope)
	}
	return plan.preview, nil
}
