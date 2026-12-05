package server

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

type maintenanceRead struct {
	Enabled               bool     `json:"enabled"`
	Headline              string   `json:"headline,omitempty"`
	Message               string   `json:"message,omitempty"`
	RetryAfterSeconds     int      `json:"retry_after_seconds,omitempty"`
	ETA                   string   `json:"eta,omitempty"`
	BypassCIDRs           []string `json:"bypass_cidrs,omitempty"`
	BypassToken           string   `json:"bypass_token,omitempty"`
	BypassTokenConfigured bool     `json:"bypass_token_configured"`
	UpdatedAt             int64    `json:"updated_at,omitempty"`
}

type maintenanceResponse struct {
	EnvironmentID   string          `json:"environment_id"`
	EnvironmentName string          `json:"environment_name"`
	Version         int64           `json:"version"`
	Maintenance     maintenanceRead `json:"maintenance"`
}

type maintenancePatch struct {
	Version           *int64    `json:"version"`
	Enabled           *bool     `json:"enabled"`
	Headline          *string   `json:"headline"`
	Message           *string   `json:"message"`
	RetryAfterSeconds *int      `json:"retry_after_seconds"`
	ETA               *string   `json:"eta"`
	BypassCIDRs       *[]string `json:"bypass_cidrs"`
	BypassToken       *string   `json:"bypass_token"`
}

func readMaintenance(e store.Environment, includeToken bool) maintenanceRead {
	cfg := e.MaintenanceConfig()
	out := maintenanceRead{
		Enabled:               cfg.Enabled,
		Headline:              cfg.Headline,
		Message:               cfg.Message,
		RetryAfterSeconds:     cfg.RetryAfterSeconds,
		ETA:                   cfg.ETA,
		BypassCIDRs:           append([]string(nil), cfg.BypassCIDRs...),
		BypassTokenConfigured: cfg.BypassToken != "",
		UpdatedAt:             cfg.UpdatedAt,
	}
	if includeToken {
		out.BypassToken = cfg.BypassToken
	}
	return out
}

func (a *Server) environmentMaintenanceAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, id string) {
	if r.Method != http.MethodGet && r.Method != http.MethodPut {
		fail(w, 405, "method not allowed")
		return
	}
	manage := x.can(project, "environments.manage")
	if r.Method == http.MethodPut && !manage {
		forbidden(w)
		return
	}
	var patch maintenancePatch
	if r.Method == http.MethodPut && decode(w, r, &patch) != nil {
		fail(w, 400, "invalid maintenance settings")
		return
	}
	var env store.Environment
	var includeToken bool
	var bad error
	err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		env, err = tx.GetEnvironment(project.ID, id)
		if err != nil {
			return err
		}
		if env.Kind != "persistent" || env.State == "archived" {
			return sql.ErrNoRows
		}
		if !x.environmentAllows(tx, project, env.ID, "project.view") {
			return sql.ErrNoRows
		}
		includeToken = manage && x.environmentAllows(tx, project, env.ID, "environments.manage")
		if r.Method == http.MethodGet {
			return nil
		}
		if !includeToken {
			return errEnvironmentDenied
		}
		if patch.Version != nil && *patch.Version != env.Version {
			return store.ErrConflict
		}
		cfg := env.MaintenanceConfig()
		if patch.Enabled != nil {
			cfg.Enabled = *patch.Enabled
		}
		if patch.Headline != nil {
			cfg.Headline = *patch.Headline
		}
		if patch.Message != nil {
			cfg.Message = *patch.Message
		}
		if patch.RetryAfterSeconds != nil {
			cfg.RetryAfterSeconds = *patch.RetryAfterSeconds
		}
		if patch.ETA != nil {
			cfg.ETA = *patch.ETA
		}
		if patch.BypassCIDRs != nil {
			cfg.BypassCIDRs = append([]string(nil), (*patch.BypassCIDRs)...)
		}
		if patch.BypassToken != nil {
			cfg.BypassToken = *patch.BypassToken
		}
		cfg.UpdatedAt = time.Now().Unix()
		if err := env.SetMaintenanceConfig(cfg); err != nil {
			bad = err
			return err
		}
		if err := tx.UpdateEnvironment(env); err != nil {
			return err
		}
		env, err = tx.GetEnvironment(project.ID, env.ID)
		if err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), x.uid, "environment.maintenance.update", env.ID, "system",
			activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent}, nil)
	})
	if !environmentWriteResult(w, err, bad) {
		return
	}
	if r.Method == http.MethodPut {
		a.refresh()
		a.publishActivity(x.uid, activityScope{kind: scopeProject, id: project.ID, workspace: project.Parent})
		a.live.publish(liveEvent{changeKey: "environments:" + project.ID})
	}
	reply(w, 200, maintenanceResponse{
		EnvironmentID:   env.ID,
		EnvironmentName: env.Name,
		Version:         env.Version,
		Maintenance:     readMaintenance(env, includeToken),
	})
}
