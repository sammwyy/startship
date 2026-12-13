package server

import (
	"database/sql"
	"errors"
	"maps"
	"reflect"

	"github.com/sammwyy/startship/internal/server/environments"
	"github.com/sammwyy/startship/internal/store"
)

func (p *blueprintPlanner) reuseMap(refs, values map[string]string) {
	for name, ref := range refs {
		if value, ok := values[name]; ok {
			p.reuse[ref] = value
		}
	}
}

func blueprintMatchingEnvironment(old []store.Environment, name string, production bool) store.Environment {
	for _, e := range old {
		if e.Kind == "persistent" && (production && e.Production || !production && !e.Production && e.Name == name) {
			return e
		}
	}
	return store.Environment{}
}

func (a *Server) blueprintSecretValues(tx *store.Tx, environment string) (map[string]string, error) {
	refs, err := snapshotEnvironmentSecrets(tx, environment)
	if err != nil || len(refs) == 0 {
		return refs, err
	}
	box, err := a.environmentCipher(false)
	if err != nil {
		return nil, err
	}
	for name, id := range refs {
		var sealed []byte
		if err := tx.QueryRow("SELECT ciphertext FROM environment_secret_versions WHERE id=?", id).Scan(&sealed); err != nil {
			return nil, err
		}
		if len(sealed) < box.NonceSize() {
			return nil, errors.New("invalid environment secret ciphertext")
		}
		value, err := box.Open(nil, sealed[:box.NonceSize()], sealed[box.NonceSize():], []byte(environments.SecretAAD(environment, name, id)))
		if err != nil {
			return nil, err
		}
		refs[name] = string(value)
	}
	return refs, nil
}

func (a *Server) blueprintProjectSecrets(tx *store.Tx, p *blueprintPlanner, x *access, old Record, v blueprintProject) ([]store.Environment, error) {
	oldEnvs, err := tx.EnvironmentsForProject(old.ID)
	if err != nil {
		return nil, err
	}
	p.reuse = map[string]string{}
	p.reuseMap(v.Env, old.Env)
	if v.GitToken != "" && old.GitToken != "" && v.GitURL == old.GitURL {
		p.reuse[v.GitToken] = old.GitToken
	}
	for _, in := range v.Environments {
		e := blueprintMatchingEnvironment(oldEnvs, in.Name, in.Production)
		if e.ID == "" {
			continue
		}
		for _, perm := range []string{"project.view", "project.environment", "environments.manage", "environment.secrets.manage"} {
			if !x.environmentAllows(tx, old, e.ID, perm) {
				return nil, errBlueprintForbidden
			}
		}
		inputs, err := tx.EnvironmentInputs(e.ID)
		if err != nil {
			return nil, err
		}
		p.reuseMap(in.Build, inputs["build"])
		p.reuseMap(in.Runtime, inputs["runtime"])
		values, err := a.blueprintSecretValues(tx, e.ID)
		if err != nil {
			return nil, err
		}
		p.reuseMap(in.Secrets, values)
	}
	return oldEnvs, nil
}

func (a *Server) reconcileBlueprintProject(tx *store.Tx, x *access, p *blueprintPlanner, old Record, oldEnvs []store.Environment, project *blueprintPlannedProject, in blueprintProject, change int) error {
	next := project.record
	merged := old
	if in.GitURL != "" {
		merged.GitURL, merged.GitToken, merged.GitHub = next.GitURL, next.GitToken, nil
		merged.SourceArchiveID, merged.SourceArchive = "", ""
		if old.GitURL != next.GitURL || old.WebhookSecret == "" {
			merged.WebhookSecret = next.WebhookSecret
		}
	}
	merged.Branch = next.Branch
	if merged.Branch == "" && in.GitURL == "" {
		merged.Branch = old.Branch
	}
	merged.RootDir, merged.BuildType, merged.Pipeline = next.RootDir, next.BuildType, next.Pipeline
	merged.Port, merged.TestCommand, merged.SleepAfter = next.Port, next.TestCommand, next.SleepAfter
	merged.Previews, merged.AutoDeploy = next.Previews, next.AutoDeploy
	if !maps.Equal(old.Env, next.Env) {
		merged.Env = next.Env
	}
	project.record, project.update = merged, true
	strategy, err := readStrategy(tx, old.ID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	var oldCompose *composeStrategy
	if strategy.Kind == "compose" {
		oldCompose = &strategy.Config
	}
	project.save = !reflect.DeepEqual(old, merged) || !reflect.DeepEqual(oldCompose, project.compose)
	if !project.save {
		p.preview.Changes[change].Action = "unchanged"
	}
	for i := range project.envs {
		e := &project.envs[i]
		e.env.ProjectID = old.ID
		existing := blueprintMatchingEnvironment(oldEnvs, e.env.Name, e.env.Production)
		for _, other := range oldEnvs {
			if other.Name == e.env.Name && other.ID != existing.ID {
				return invalidBlueprint("environment name is already in use")
			}
		}
		if existing.ID == "" {
			continue
		}
		for _, perm := range []string{"project.view", "project.environment", "environments.manage", "environment.secrets.manage"} {
			if !x.environmentAllows(tx, old, existing.ID, perm) {
				return errBlueprintForbidden
			}
		}
		if existing.State != "enabled" && existing.State != "disabled" {
			return invalidBlueprint("environment is being removed")
		}
		env := existing
		env.Name, env.RefKind, env.SourceRef = e.env.Name, e.env.RefKind, e.env.SourceRef
		env.AutoDeploy, env.Limits, env.State = e.env.AutoDeploy, e.env.Limits, e.env.State
		e.env, e.update = env, true
		inputs, err := tx.EnvironmentInputs(env.ID)
		if err != nil {
			return err
		}
		if len(e.secrets) > 0 {
			values, err := a.blueprintSecretValues(tx, env.ID)
			if err != nil {
				return err
			}
			for name, value := range e.secrets {
				if values[name] == value {
					delete(e.secrets, name)
				}
			}
		}
		e.changed = !reflect.DeepEqual(env, existing) || !maps.Equal(inputs["build"], e.inputs["build"]) ||
			!maps.Equal(inputs["runtime"], e.inputs["runtime"]) || len(e.secrets) > 0
		p.preview.Changes[e.change].Action = "unchanged"
		if e.changed {
			p.preview.Changes[e.change].Action = "update"
		}
	}
	return nil
}
