package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/catalog"
	"github.com/sammwyy/startship/internal/pipeline"
	"github.com/sammwyy/startship/internal/store"
	"gopkg.in/yaml.v3"
)

const blueprintVersion = "startship.io/v1alpha1"
const blueprintKind = "StackBlueprint"

type stackBlueprint struct {
	APIVersion  string                `json:"apiVersion"`
	Kind        string                `json:"kind"`
	Projects    []blueprintProject    `json:"projects,omitempty"`
	Volumes     []blueprintVolume     `json:"volumes,omitempty"`
	Services    []blueprintService    `json:"services,omitempty"`
	Connections []blueprintConnection `json:"connections,omitempty"`
	Domains     []blueprintDomain     `json:"domains,omitempty"`
	Apps        []blueprintApp        `json:"apps,omitempty"`
	Backups     *blueprintBackups     `json:"backups,omitempty"`
	Notes       []string              `json:"notes,omitempty"`
}

type blueprintProject struct {
	Key          string                 `json:"key"`
	Name         string                 `json:"name"`
	GitURL       string                 `json:"git_url,omitempty"`
	GitToken     string                 `json:"git_token,omitempty"`
	Branch       string                 `json:"branch,omitempty"`
	RootDir      string                 `json:"root_dir,omitempty"`
	BuildType    string                 `json:"build_type,omitempty"`
	Pipeline     *pipeline.Pipeline     `json:"pipeline,omitempty"`
	Compose      *composeStrategy       `json:"compose,omitempty"`
	Port         int                    `json:"port,omitempty"`
	TestCommand  string                 `json:"test_command,omitempty"`
	SleepAfter   int                    `json:"sleep_after,omitempty"`
	Previews     bool                   `json:"previews,omitempty"`
	AutoDeploy   bool                   `json:"auto_deploy,omitempty"`
	Env          map[string]string      `json:"env,omitempty"`
	Environments []blueprintEnvironment `json:"environments,omitempty"`
	GitHub       *blueprintGitHub       `json:"github,omitempty"`
}

type blueprintEnvironment struct {
	Name       string                  `json:"name"`
	Production bool                    `json:"production,omitempty"`
	RefKind    string                  `json:"ref_kind,omitempty"`
	SourceRef  *string                 `json:"source_ref,omitempty"`
	AutoDeploy bool                    `json:"auto_deploy,omitempty"`
	State      string                  `json:"state,omitempty"`
	Limits     store.EnvironmentLimits `json:"limits,omitempty"`
	Build      map[string]string       `json:"build,omitempty"`
	Runtime    map[string]string       `json:"runtime,omitempty"`
	Secrets    map[string]string       `json:"secrets,omitempty"`
	Bindings   map[string]string       `json:"bindings,omitempty"`
	Access     *[]blueprintDeny        `json:"access,omitempty"`
}

type blueprintVolume struct {
	Key       string `json:"key"`
	Name      string `json:"name"`
	Project   string `json:"project,omitempty"`
	MountPath string `json:"mount_path,omitempty"`
}

type blueprintService struct {
	Key          string            `json:"key"`
	Name         string            `json:"name"`
	Engine       string            `json:"engine"`
	Version      string            `json:"version"`
	Config       map[string]string `json:"config,omitempty"`
	ExternalPort int               `json:"external_port,omitempty"`
	Volume       string            `json:"volume,omitempty"`
}

type blueprintEndpoint struct {
	Kind string `json:"kind"`
	Key  string `json:"key"`
}

type blueprintConnection struct {
	From  blueprintEndpoint `json:"from"`
	To    blueprintEndpoint `json:"to"`
	Alias string            `json:"alias"`
}

type blueprintRequest struct {
	Mode     string            `json:"mode,omitempty"`
	YAML     string            `json:"yaml"`
	Prefix   string            `json:"prefix"`
	Conflict string            `json:"conflict"`
	Secrets  map[string]string `json:"secrets"`
}

type blueprintChange struct {
	Kind   string `json:"kind"`
	Name   string `json:"name"`
	Action string `json:"action"`
	Reason string `json:"reason,omitempty"`
}

type blueprintPreview struct {
	Changes         []blueprintChange `json:"changes"`
	RequiredSecrets []string          `json:"required_secrets"`
	CanApply        bool              `json:"can_apply"`
	Notes           []string          `json:"notes,omitempty"`
}

var errBlueprintForbidden = errors.New("blueprint access denied")

func marshalBlueprint(v stackBlueprint) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var data map[string]any
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	return yaml.Marshal(data)
}

func parseBlueprint(body string) (stackBlueprint, error) {
	var out stackBlueprint
	decoder := yaml.NewDecoder(strings.NewReader(body))
	var data map[string]any
	if err := decoder.Decode(&data); err != nil {
		return out, fmt.Errorf("invalid blueprint YAML")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return out, fmt.Errorf("use exactly one YAML document")
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return out, fmt.Errorf("invalid blueprint fields")
	}
	strict := json.NewDecoder(strings.NewReader(string(raw)))
	strict.DisallowUnknownFields()
	if err := strict.Decode(&out); err != nil {
		return out, fmt.Errorf("invalid or unknown blueprint fields")
	}
	if out.APIVersion != blueprintVersion || out.Kind != blueprintKind {
		return out, fmt.Errorf("expected apiVersion %s and kind %s", blueprintVersion, blueprintKind)
	}
	return out, nil
}

func blueprintResources[T any](tx *store.Tx, table, ws string) ([]T, error) {
	rows, err := tx.Query("SELECT body FROM "+table+" WHERE (?='' OR workspace_id=?) ORDER BY id", ws, ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var raw string
		var v T
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(raw), &v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func blueprintPlaceholder(key string) string { return "${secret:" + key + "}" }

func blueprintRedact(values map[string]string, scope string) map[string]string {
	out := map[string]string{}
	for name := range values {
		out[name] = blueprintPlaceholder(scope + "." + name)
	}
	return out
}

func blueprintGitURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Scheme == "file" {
		return ""
	}
	if u.Scheme != "ssh" || u.User == nil || u.User.String() != "git" {
		u.User = nil
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	return u.String()
}

var blueprintProjectPermissionKeys = []string{"project.view", "project.source", "project.settings", "project.environment", "environments.manage", "environment.secrets.manage"}

func blueprintProjectPermissions(x *access, project Record) bool {
	for _, perm := range blueprintProjectPermissionKeys {
		if !x.can(project, perm) {
			return false
		}
	}
	return true
}

func exportBlueprint(tx *store.Tx, x *access, ws Record, selected string, projects []Record, perms map[string]bool) (stackBlueprint, error) {
	out := stackBlueprint{APIVersion: blueprintVersion, Kind: blueprintKind}
	projectKeys, serviceKeys, volumeKeys := map[string]string{}, map[string]string{}, map[string]string{}
	neededServices := map[string]bool{}
	notes := map[string]bool{}
	for _, p := range projects {
		current, err := tx.Get(p.ID)
		if err != nil {
			return out, err
		}
		if current.Kind != "projects" || projectWorkspace(current) != ws.ID {
			return out, errBlueprintForbidden
		}
		p = current
		key := fmt.Sprintf("project-%d", len(out.Projects)+1)
		projectKeys[p.ID] = key
		v := blueprintProject{
			Key: key, Name: p.Name, GitURL: blueprintGitURL(p.GitURL), Branch: p.Branch, RootDir: p.RootDir,
			BuildType: p.BuildType, Pipeline: p.Pipeline, Port: p.Port, TestCommand: p.TestCommand,
			SleepAfter: p.SleepAfter, Previews: p.Previews, AutoDeploy: p.AutoDeploy,
			Env: blueprintRedact(p.Env, key+".env"),
		}
		if p.GitToken != "" && v.GitURL != "" {
			v.GitToken = blueprintPlaceholder(key + ".git_token")
		}
		if p.SourceArchiveID != "" || p.GitURL != v.GitURL {
			notes["Reconnect local archives or Git URL credentials after importing."] = true
		}
		if p.GitHub != nil {
			if !perms["integrations.view"] {
				return out, errBlueprintForbidden
			}
			var gh blueprintGitHub
			if err := tx.QueryRow("SELECT account_login FROM github_integrations WHERE id=? AND workspace_id=?", p.GitHub.IntegrationID, ws.ID).Scan(&gh.Account); err != nil {
				return out, err
			}
			gh.Repository = p.GitHub.Repository
			v.GitHub = &gh
			v.GitURL, v.GitToken = "", ""
		}
		strategy, err := readStrategy(tx, p.ID)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
		if strategy.Kind == "compose" {
			v.Compose = &strategy.Config
		}
		envs, err := tx.EnvironmentsForProject(p.ID)
		if err != nil {
			return out, err
		}
		for _, e := range envs {
			if e.Kind != "persistent" || e.State == "archived" {
				continue
			}
			for _, perm := range []string{"project.view", "project.environment", "environments.manage", "environment.secrets.manage"} {
				if !x.environmentAllows(tx, p, e.ID, perm) {
					return out, errBlueprintForbidden
				}
			}
			env, err := exportBlueprintEnvironment(tx, e, fmt.Sprintf("%s.environment-%d", key, len(v.Environments)+1))
			if err != nil {
				return out, err
			}
			if err := exportBlueprintAccess(tx, x, p, e.ID, &env); err != nil {
				return out, err
			}
			for _, id := range env.Bindings {
				neededServices[id] = true
			}
			v.Environments = append(v.Environments, env)
		}
		out.Projects = append(out.Projects, v)
	}
	connections, err := blueprintResources[Connection](tx, "connections", ws.ID)
	if err != nil {
		return out, err
	}
	if selected != "" {
		for _, c := range connections {
			if c.From == (Endpoint{Kind: "project", ID: selected}) && c.To.Kind == "service" {
				neededServices[c.To.ID] = true
			}
			if c.To == (Endpoint{Kind: "project", ID: selected}) && c.From.Kind == "service" {
				neededServices[c.From.ID] = true
			}
		}
	}
	services, err := blueprintResources[Service](tx, "services", ws.ID)
	if err != nil {
		return out, err
	}
	neededVolumes := map[string]bool{}
	serviceVolumes := map[int]string{}
	for _, s := range services {
		if selected != "" && !neededServices[s.ID] {
			continue
		}
		key := fmt.Sprintf("service-%d", len(out.Services)+1)
		serviceKeys[s.ID] = key
		config := map[string]string{}
		engine, known := s.engineDefinition()
		for name, value := range s.Config {
			if !known || !slices.ContainsFunc(engine.Fields, func(f catalog.Field) bool { return f.Key == name && f.Type != "password" && !f.Generate }) {
				value = blueprintPlaceholder(key + ".config." + name)
			}
			config[name] = value
		}
		if s.VolumeID != "" {
			neededVolumes[s.VolumeID] = true
			serviceVolumes[len(out.Services)] = s.VolumeID
		}
		out.Services = append(out.Services, blueprintService{Key: key, Name: s.Name, Engine: s.Engine, Version: s.Version, Config: config, ExternalPort: s.ExternalPort})
	}
	volumes, err := blueprintResources[Volume](tx, "volumes", ws.ID)
	if err != nil {
		return out, err
	}
	for _, v := range volumes {
		if v.Purpose != "" || v.ProjectID != "" && projectKeys[v.ProjectID] == "" || v.ServiceID != "" && !neededVolumes[v.ID] ||
			selected != "" && v.ProjectID != selected && !neededVolumes[v.ID] {
			continue
		}
		key := fmt.Sprintf("volume-%d", len(out.Volumes)+1)
		volumeKeys[v.ID] = key
		out.Volumes = append(out.Volumes, blueprintVolume{Key: key, Name: v.Name, Project: projectKeys[v.ProjectID], MountPath: v.MountPath})
	}
	for i, id := range serviceVolumes {
		out.Services[i].Volume = volumeKeys[id]
	}
	for _, p := range out.Projects {
		for _, e := range p.Environments {
			for alias, id := range e.Bindings {
				if key := serviceKeys[id]; key != "" {
					e.Bindings[alias] = key
				} else {
					delete(e.Bindings, alias)
					notes["Bindings to unavailable services were omitted."] = true
				}
			}
		}
	}
	resolve := func(e Endpoint) blueprintEndpoint {
		return blueprintEndpoint{Kind: e.Kind, Key: map[string]map[string]string{"project": projectKeys, "service": serviceKeys}[e.Kind][e.ID]}
	}
	for _, c := range connections {
		from, to := resolve(c.From), resolve(c.To)
		if from.Key != "" && to.Key != "" {
			out.Connections = append(out.Connections, blueprintConnection{From: from, To: to, Alias: c.Alias})
		} else if selected == "" || c.From.ID == selected || c.To.ID == selected {
			notes["Connections to resources outside this blueprint were omitted."] = true
		}
	}
	if (len(out.Services)+len(out.Volumes) > 0 && !perms["services.manage"]) ||
		(len(out.Connections) > 0 && !perms["networks.manage"]) {
		return out, errBlueprintForbidden
	}
	if err := exportBlueprintExtras(tx, ws.ID, selected, perms, projectKeys, serviceKeys, &out); err != nil {
		return out, err
	}
	for note := range notes {
		out.Notes = append(out.Notes, note)
	}
	slices.Sort(out.Notes)
	return out, nil
}

func exportBlueprintEnvironment(tx *store.Tx, e store.Environment, scope string) (blueprintEnvironment, error) {
	v := blueprintEnvironment{Name: e.Name, Production: e.Production, AutoDeploy: e.AutoDeploy, RefKind: e.RefKind, SourceRef: e.SourceRef, State: e.State}
	if err := json.Unmarshal([]byte(e.Limits), &v.Limits); err != nil {
		return v, err
	}
	inputs, err := tx.EnvironmentInputs(e.ID)
	if err != nil {
		return v, err
	}
	secrets, err := snapshotEnvironmentSecrets(tx, e.ID)
	if err != nil {
		return v, err
	}
	bindings, err := tx.EnvironmentBindings(e.ID)
	if err != nil {
		return v, err
	}
	v.Build = blueprintRedact(inputs["build"], scope+".build")
	v.Runtime = blueprintRedact(inputs["runtime"], scope+".runtime")
	v.Secrets = blueprintRedact(secrets, scope+".secrets")
	v.Bindings = map[string]string{}
	for _, b := range bindings {
		v.Bindings[b.Alias] = b.ServiceID
	}
	return v, nil
}

func (a *Server) blueprintAPI(w http.ResponseWriter, r *http.Request, path []string, x *access) bool {
	if len(path) < 4 || path[3] != "blueprint" || (path[1] != "workspaces" && path[1] != "projects") {
		return false
	}
	target, err := a.store.Get(path[2])
	if err != nil || target.Kind != path[1] || !x.visible(target) {
		fail(w, 404, "not found")
		return true
	}
	ws := target
	if target.Kind == "projects" {
		ws, err = a.store.Get(projectWorkspace(target))
		if err != nil || ws.Kind != "workspaces" {
			fail(w, 404, "workspace not found")
			return true
		}
	}
	perms := x.at(ws.ID, "")
	switch {
	case len(path) == 4 && r.Method == http.MethodGet:
		selected := ""
		projects := []Record{target}
		if target.Kind == "projects" {
			selected = target.ID
		} else {
			projects = nil
			for _, project := range a.store.List("projects", "") {
				if projectWorkspace(project) == ws.ID {
					projects = append(projects, project)
				}
			}
		}
		for _, project := range projects {
			if !blueprintProjectPermissions(x, project) {
				forbidden(w)
				return true
			}
		}
		var manifest stackBlueprint
		err := a.store.Tx(func(tx *store.Tx) error {
			var err error
			manifest, err = exportBlueprint(tx, x, ws, selected, projects, perms)
			return err
		})
		if err != nil {
			if errors.Is(err, errBlueprintForbidden) {
				forbidden(w)
			} else {
				fail(w, 500, "could not export blueprint")
			}
			return true
		}
		data, err := marshalBlueprint(manifest)
		if err != nil {
			fail(w, 500, "could not encode blueprint")
			return true
		}
		w.Header().Set("Content-Type", "application/yaml")
		w.Header().Set("Content-Disposition", `attachment; filename="startship.yaml"`)
		w.Header().Set("Cache-Control", "no-store")
		w.Write(data)
	case len(path) == 5 && target.Kind == "workspaces" && r.Method == http.MethodPost && (path[4] == "validate" || path[4] == "apply"):
		a.importBlueprintAPI(w, r, ws, x, perms, path[4] == "apply")
	default:
		fail(w, 405, "method not allowed")
	}
	return true
}
