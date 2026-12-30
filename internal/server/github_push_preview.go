package server

import (
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

type githubPushTargets struct {
	productionBranch  string
	productionEnabled bool
	productionRefKind string
	productionState   string
	matching          []store.Environment
	disabledBranchEnv string
}

func (a *Server) githubPushTargets(project Record, branch string) (githubPushTargets, error) {
	targets := githubPushTargets{productionBranch: project.Branch, productionEnabled: true, productionState: "enabled"}
	err := a.store.Tx(func(tx *store.Tx) error {
		envs, err := tx.EnvironmentsForProject(project.ID)
		if err != nil {
			return err
		}
		for _, env := range envs {
			ref := project.Branch
			if env.SourceRef != nil {
				ref = *env.SourceRef
			}
			if env.Production {
				targets.productionBranch = ref
				targets.productionRefKind, targets.productionState = env.RefKind, env.State
				targets.productionEnabled = env.State == "enabled" && env.RefKind != "tag"
			} else if env.Kind == "persistent" && env.RefKind != "tag" && ref == branch {
				if env.State == "enabled" && env.AutoDeploy {
					targets.matching = append(targets.matching, env)
				} else if targets.disabledBranchEnv == "" {
					targets.disabledBranchEnv = env.Name
				}
			}
		}
		return nil
	})
	return targets, err
}

type pushPreviewRequest struct {
	Branch        string            `json:"branch"`
	ChangedPaths  []string          `json:"changed_paths"`
	CommitMessage string            `json:"commit_message"`
	Draft         *pushPreviewDraft `json:"draft,omitempty"`
}

type pushPreviewDraft struct {
	AutoDeploy     *bool                 `json:"auto_deploy,omitempty"`
	WebhookFilters *store.WebhookFilters `json:"webhook_filters,omitempty"`
}

type pushPreviewReason struct {
	ReasonCode string `json:"reason_code"`
	Summary    string `json:"summary"`
	Detail     string `json:"detail"`
}

type pushPreviewFilter struct {
	pushPreviewReason
	Allowed bool `json:"allowed"`
}

type pushPreviewProduction struct {
	pushPreviewReason
	Eligible      bool   `json:"eligible"`
	Outcome       string `json:"outcome"`
	TrackedBranch string `json:"tracked_branch"`
	RefKind       string `json:"ref_kind"`
	State         string `json:"state"`
}

type pushPreviewTarget struct {
	Kind     string `json:"kind"`
	Name     string `json:"name"`
	Eligible bool   `json:"eligible"`
	Summary  string `json:"summary"`
}

type pushPreviewResult struct {
	Filter       pushPreviewFilter     `json:"filter"`
	Production   pushPreviewProduction `json:"production"`
	OtherTargets []pushPreviewTarget   `json:"other_targets"`
}

type pushPreviewComparison struct {
	Changed           bool   `json:"changed"`
	FilterChanged     bool   `json:"filter_changed"`
	ProductionChanged bool   `json:"production_changed"`
	Summary           string `json:"summary"`
}

type pushPreviewResponse struct {
	Saved      pushPreviewResult     `json:"saved"`
	Draft      pushPreviewResult     `json:"draft"`
	Comparison pushPreviewComparison `json:"comparison"`
}

func (a *Server) projectPushPreview(w http.ResponseWriter, r *http.Request, project Record) {
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	var req pushPreviewRequest
	if decodeMutationBody(w, r, &req) != nil {
		fail(w, 400, "invalid JSON")
		return
	}
	branch := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(req.Branch), "refs/heads/"))
	if branch == "" {
		fail(w, 400, "branch is required")
		return
	}
	draft := project
	if req.Draft != nil {
		if err := validateWebhookFilters(req.Draft.WebhookFilters); err != nil {
			fail(w, 400, err.Error())
			return
		}
		if req.Draft.AutoDeploy != nil {
			draft.AutoDeploy = *req.Draft.AutoDeploy
		}
		if req.Draft.WebhookFilters != nil {
			// Saving omits empty include paths, which lets external watch rules apply.
			if len(req.Draft.WebhookFilters.IncludePaths) == 0 {
				req.Draft.WebhookFilters.IncludePaths = nil
			}
			draft.WebhookFilters = req.Draft.WebhookFilters
		}
	}
	paths := make([]string, 0, len(req.ChangedPaths))
	for _, path := range req.ChangedPaths {
		if path := strings.TrimSpace(path); path != "" {
			paths = append(paths, path)
		}
	}
	event := githubWebhookEvent{Ref: "refs/heads/" + branch, HeadCommit: &githubCommit{Message: req.CommitMessage, Modified: paths}}
	targets, err := a.githubPushTargets(project, branch)
	if err != nil {
		fail(w, 500, "could not read deployment environments")
		return
	}
	savedResult := a.evaluatePushPreview(project, targets, branch, event)
	draftResult := a.evaluatePushPreview(draft, targets, branch, event)
	reply(w, 200, pushPreviewResponse{savedResult, draftResult, comparePushPreview(savedResult, draftResult)})
}

func (a *Server) evaluatePushPreview(project Record, targets githubPushTargets, branch string, event githubWebhookEvent) pushPreviewResult {
	dec := a.evaluateDeclarativePush(project, "", branch, event)
	filter := pushPreviewFilter{pushPreviewReason{dec.ReasonCode, dec.Summary, dec.Detail}, dec.Allowed}
	if dec.Allowed {
		filter.pushPreviewReason = pushPreviewReason{"matched", "Matched deploy filters", "No skip marker, branch, path or active watch rule blocked this push."}
	}
	production := pushPreviewProduction{
		Outcome: "skipped", TrackedBranch: targets.productionBranch,
		RefKind: targets.productionRefKind, State: targets.productionState,
	}
	result := pushPreviewResult{Filter: filter, OtherTargets: []pushPreviewTarget{}}
	zip := project.SourceArchiveID != "" || project.SourceArchive != ""
	switch {
	case zip:
		production.pushPreviewReason = pushPreviewReason{"zip_source", "ZIP source", "ZIP sources do not deploy from GitHub pushes."}
	case branch != targets.productionBranch:
		production.pushPreviewReason = pushPreviewReason{"branch_mismatch", "Branch mismatch", fmt.Sprintf("Production tracks %q, not %q.", targets.productionBranch, branch)}
	case !targets.productionEnabled && targets.productionRefKind == "tag":
		production.pushPreviewReason = pushPreviewReason{"production_pinned_tag", "Production pinned to tag", "Production deploys from a Git tag rather than branch pushes."}
	case !targets.productionEnabled:
		production.pushPreviewReason = pushPreviewReason{"production_disabled", "Production disabled", fmt.Sprintf("The production environment is %s.", targets.productionState)}
	case !project.AutoDeploy:
		production.pushPreviewReason = pushPreviewReason{"auto_deploy_disabled", "Automatic deployments off", "Project auto-deploy is disabled."}
	case !filter.Allowed:
		production.pushPreviewReason = filter.pushPreviewReason
	case project.GitURL == "":
		production.pushPreviewReason = pushPreviewReason{"source_unconfigured", "No Git source", "Configure a Git source before deploying."}
	default:
		production.Eligible, production.Outcome = true, "would_deploy"
		production.pushPreviewReason = pushPreviewReason{"queued", "Eligible for automatic deployment", fmt.Sprintf("This push matches the filters on the tracked branch %q.", branch)}
	}
	result.Production = production
	if !zip && project.GitURL != "" {
		if len(targets.matching) != 0 {
			for _, env := range targets.matching {
				if a.evaluateDeclarativePush(project, env.ID, branch, event).Allowed {
					result.OtherTargets = append(result.OtherTargets, pushPreviewTarget{"environment", env.Name, true, "Would deploy"})
				}
			}
		} else if project.Previews && project.AutoDeploy && branch != targets.productionBranch && evaluateWebhookPush(project.WebhookFilters, branch, event).Allowed {
			result.OtherTargets = append(result.OtherTargets, pushPreviewTarget{"preview", branch, true, "Would deploy"})
		}
	}
	return result
}

func comparePushPreview(saved, draft pushPreviewResult) pushPreviewComparison {
	filterChanged := saved.Filter != draft.Filter
	productionChanged := saved.Production != draft.Production
	otherChanged := !slices.Equal(saved.OtherTargets, draft.OtherTargets)
	var changes []string
	if productionChanged {
		switch {
		case draft.Production.Eligible && !saved.Production.Eligible:
			changes = append(changes, "Production: skipped → would deploy")
		case !draft.Production.Eligible && saved.Production.Eligible:
			changes = append(changes, "Production: would deploy → skipped")
		default:
			changes = append(changes, "Production skip reason changes")
		}
	}
	if filterChanged {
		switch {
		case draft.Filter.Allowed && !saved.Filter.Allowed:
			changes = append(changes, "Filters: skipped → matched")
		case !draft.Filter.Allowed && saved.Filter.Allowed:
			changes = append(changes, "Filters: matched → skipped")
		default:
			changes = append(changes, "Filter skip reason changes")
		}
	}
	if otherChanged {
		changes = append(changes, "Other deployment targets change")
	}
	summary := "No change for this push"
	if len(changes) > 0 {
		summary = strings.Join(changes, " · ")
	}
	return pushPreviewComparison{len(changes) > 0, filterChanged, productionChanged, summary}
}
