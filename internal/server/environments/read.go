package environments

import (
	"encoding/json"

	"github.com/sammwyy/startship/internal/store"
)

type View struct {
	ID          string                  `json:"id"`
	ProjectID   string                  `json:"project_id"`
	WorkspaceID string                  `json:"workspace_id"`
	Name        string                  `json:"name"`
	Kind        string                  `json:"kind"`
	Production  bool                    `json:"production"`
	AutoDeploy  bool                    `json:"auto_deploy"`
	RefKind     string                  `json:"ref_kind"`
	SourceRef   *string                 `json:"source_ref"`
	Version     int64                   `json:"version"`
	State       string                  `json:"state"`
	CreatedAt   int64                   `json:"created_at"`
	ExpiresAt   *int64                  `json:"expires_at"`
	Limits      store.EnvironmentLimits `json:"limits"`
	TrafficView bool                    `json:"traffic_view"`
	Maintenance MaintenanceView         `json:"maintenance"`
}

func Read(e store.Environment, trafficView, manage bool) View {
	var limits store.EnvironmentLimits
	_ = json.Unmarshal([]byte(e.Limits), &limits)
	return View{e.ID, e.ProjectID, e.WorkspaceID, e.Name, e.Kind, e.Production, e.AutoDeploy,
		e.RefKind, e.SourceRef, e.Version, e.State, e.CreatedAt, e.ExpiresAt, limits, trafficView, ReadMaintenance(e, manage)}
}

type MaintenanceView struct {
	Enabled               bool     `json:"enabled"`
	Headline              string   `json:"headline,omitempty"`
	Message               string   `json:"message,omitempty"`
	RetryAfterSeconds     int      `json:"retry_after_seconds,omitempty"`
	ETA                   string   `json:"eta,omitempty"`
	BypassCIDRs           []string `json:"bypass_cidrs,omitempty"`
	BypassToken           string   `json:"bypass_token,omitempty"`
	BypassTokenConfigured bool     `json:"bypass_token_configured"`
	PauseCron             bool     `json:"pause_cron"`
	StopContainers        bool     `json:"stop_containers"`
	UpdatedAt             int64    `json:"updated_at,omitempty"`
}

func ReadMaintenance(e store.Environment, includeToken bool) MaintenanceView {
	cfg := e.MaintenanceConfig()
	out := MaintenanceView{
		Enabled:               cfg.Enabled,
		Headline:              cfg.Headline,
		Message:               cfg.Message,
		RetryAfterSeconds:     cfg.RetryAfterSeconds,
		ETA:                   cfg.ETA,
		BypassCIDRs:           append([]string(nil), cfg.BypassCIDRs...),
		BypassTokenConfigured: cfg.BypassToken != "",
		PauseCron:             cfg.PauseCron,
		StopContainers:        cfg.StopContainers,
		UpdatedAt:             cfg.UpdatedAt,
	}
	if includeToken {
		out.BypassToken = cfg.BypassToken
	}
	return out
}
