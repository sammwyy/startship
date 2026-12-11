package server

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/recipes"
	"github.com/sammwyy/startship/internal/store"
)

type blueprintGitHub struct {
	Account    string `json:"account"`
	Repository string `json:"repository"`
}

type blueprintDeny struct {
	SubjectType string `json:"subject_type"`
	Subject     string `json:"subject"`
	Permission  string `json:"permission"`
}

type blueprintDomain struct {
	Name     string                 `json:"name"`
	Policies map[string]string      `json:"policies"`
	Grants   []blueprintDomainGrant `json:"grants,omitempty"`
}

type blueprintDomainGrant struct {
	Project     string `json:"project"`
	Environment string `json:"environment,omitempty"`
	Coverage    string `json:"coverage"`
	PatternKind string `json:"pattern_kind"`
	Pattern     string `json:"pattern,omitempty"`
}

type blueprintApp struct {
	Key    string              `json:"key"`
	Name   string              `json:"name"`
	Recipe string              `json:"recipe"`
	Config map[string]any      `json:"config,omitempty"`
	Ports  map[string]int      `json:"ports,omitempty"`
	Routes []blueprintAppRoute `json:"routes,omitempty"`
}

type blueprintAppRoute struct {
	Endpoint   string `json:"endpoint"`
	Host       string `json:"host"`
	ForceHTTPS bool   `json:"force_https,omitempty"`
}

func exportBlueprintAccess(tx *store.Tx, x *access, project Record, id string, env *blueprintEnvironment) error {
	rules, err := readEnvironmentDenies(tx, id)
	if err != nil || len(rules) == 0 {
		return err
	}
	if !x.can(project, "environment.access.manage") || !x.environmentAllows(tx, project, id, "environment.access.manage") {
		return errBlueprintForbidden
	}
	out := make([]blueprintDeny, 0, len(rules))
	for _, d := range rules {
		subject := ""
		if d.SubjectType == "user" {
			err = tx.QueryRow("SELECT username FROM users WHERE id=?", d.SubjectID).Scan(&subject)
		} else if i := slices.IndexFunc(builtinRoles, func(r Role) bool { return r.ID == d.SubjectID }); i >= 0 {
			subject = d.SubjectID
			err = nil
		} else {
			err = tx.QueryRow("SELECT name FROM roles WHERE id=?", d.SubjectID).Scan(&subject)
		}
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		out = append(out, blueprintDeny{d.SubjectType, subject, d.Permission})
	}
	env.Access = &out
	return nil
}

func (p *blueprintPlanner) planAccess(tx *store.Tx, x *access, old Record, env *blueprintPlannedEnvironment, rules []blueprintDeny) error {
	perms := p.perms
	if old.ID != "" {
		perms = p.projectPerms[old.ID]
	}
	const manage = "environment.access.manage"
	if !perms[manage] || env.update && !x.environmentAllows(tx, old, env.env.ID, manage) {
		return errBlueprintForbidden
	}
	if len(rules) > 500 {
		return invalidBlueprint("provide up to 500 environment deny rules")
	}
	previous, err := readEnvironmentDenies(tx, env.env.ID)
	if err != nil {
		return err
	}
	next := map[environmentDeny]bool{}
	for _, rule := range rules {
		d := environmentDeny{SubjectType: rule.SubjectType, Permission: rule.Permission}
		if permissionByKey[d.Permission].Scope != scopeProject || rule.Subject == "" {
			return invalidBlueprint("invalid environment deny rule")
		}
		switch rule.SubjectType {
		case "user":
			err = tx.QueryRow("SELECT id FROM users WHERE username=?", rule.Subject).Scan(&d.SubjectID)
		case "role":
			if slices.ContainsFunc(builtinRoles, func(r Role) bool { return r.ID == rule.Subject }) {
				d.SubjectID = rule.Subject
				err = nil
			} else {
				err = tx.QueryRow("SELECT min(id) FROM roles WHERE name=? GROUP BY name HAVING count(*)=1", rule.Subject).Scan(&d.SubjectID)
			}
		default:
			return invalidBlueprint("invalid environment deny subject type")
		}
		if errors.Is(err, sql.ErrNoRows) {
			p.change("access policy", env.env.Name, "conflict", "deny subject is missing or ambiguous in the target installation")
			return nil
		}
		if err != nil {
			return err
		}
		if next[d] {
			return invalidBlueprint("duplicate environment deny rule")
		}
		next[d] = true
		if slices.Contains(previous, d) {
			continue
		}
		if !perms[d.Permission] || env.update && !x.environmentAllows(tx, old, env.env.ID, d.Permission) {
			return errBlueprintForbidden
		}
		var assigned bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM role_assignments WHERE
			((?='role' AND role_id=?) OR (?='user' AND user_id=?))
			AND (scope='platform' OR scope='workspace' AND scope_id=? OR scope='project' AND scope_id=?))`,
			d.SubjectType, d.SubjectID, d.SubjectType, d.SubjectID, env.env.WorkspaceID, env.env.ProjectID).Scan(&assigned); err != nil {
			return err
		}
		if !assigned {
			p.change("access policy", env.env.Name, "conflict", "assign the deny subject at the destination scope first")
			return nil
		}
	}
	changed := len(previous) != len(next)
	for _, d := range previous {
		if !next[d] {
			if !perms[d.Permission] || !x.environmentAllows(tx, old, env.env.ID, d.Permission) {
				return errBlueprintForbidden
			}
			changed = true
		}
	}
	if !changed {
		p.change("access policy", env.env.Name, "unchanged", "")
		return nil
	}
	action := "create"
	if env.update {
		action = "update"
		env.changed = true
		p.preview.Changes[env.change].Action = "update"
	}
	p.change("access policy", env.env.Name, action, "")
	p.extra = append(p.extra, func(tx *store.Tx) error {
		if _, err := tx.Exec("DELETE FROM environment_denies WHERE environment_id=?", env.env.ID); err != nil {
			return err
		}
		for d := range next {
			if _, err := tx.Exec("INSERT INTO environment_denies VALUES(?,?,?,?)", env.env.ID, d.SubjectType, d.SubjectID, d.Permission); err != nil {
				return err
			}
		}
		return nil
	})
	return nil
}

func (p *blueprintPlanner) planGitHub(tx *store.Tx, project *blueprintPlannedProject, in blueprintProject, change int) error {
	if in.GitHub == nil {
		return nil
	}
	if !p.perms["integrations.view"] || !p.perms["project.source"] {
		return errBlueprintForbidden
	}
	v := in.GitHub
	if v.Account == "" || !githubRepoName.MatchString(v.Repository) || in.GitURL != "" {
		return invalidBlueprint("provide an account and owner/repository for the GitHub source, without a Git URL")
	}
	var source store.GitHubSource
	var branch string
	err := tx.QueryRow(`SELECT min(i.id),min(r.repository_id),min(r.full_name),min(r.default_branch)
		FROM github_integrations i JOIN github_repositories r ON r.integration_id=i.id
		WHERE i.workspace_id=? AND i.status='active' AND r.available=1 AND lower(i.account_login)=lower(?)
		AND lower(r.full_name)=lower(?) HAVING count(*)=1`,
		project.record.Parent, v.Account, v.Repository).Scan(&source.IntegrationID, &source.RepositoryID, &source.Repository, &branch)
	if errors.Is(err, sql.ErrNoRows) {
		p.change("GitHub binding", project.record.Name, "conflict", "connect a GitHub integration with access to the repository in the target workspace")
		return nil
	}
	if err != nil {
		return err
	}
	r := &project.record
	if in.Branch != "" {
		branch = in.Branch
	}
	cloneURL := githubCloneURL(source.Repository)
	if reflect.DeepEqual(r.GitHub, &source) && r.Branch == branch && r.GitURL == cloneURL {
		p.change("GitHub binding", r.Name, "unchanged", "")
		return nil
	}
	action := "create"
	if project.update {
		action = "update"
		p.preview.Changes[change].Action = "update"
	}
	p.change("GitHub binding", r.Name, action, "")
	r.GitHub, r.Branch = &source, branch
	r.GitURL, r.GitToken, r.SourceArchiveID, r.SourceArchive, r.WebhookSecret = cloneURL, "", "", "", ""
	project.save = true
	return nil
}

func exportBlueprintExtras(tx *store.Tx, ws, selected string, perms map[string]bool, projects, services map[string]string, out *stackBlueprint) error {
	domains, err := readDomains(tx, ws)
	if err != nil {
		return err
	}
	for _, d := range domains {
		grants, err := domainGrants(tx, d.ID, selected)
		if err != nil {
			return err
		}
		if selected != "" && len(grants) == 0 {
			continue
		}
		if !perms["workspace.domains"] {
			return errBlueprintForbidden
		}
		v := blueprintDomain{Name: d.Name, Policies: d.Policies}
		for _, g := range grants {
			if projects[g.ProjectID] == "" {
				continue
			}
			b := blueprintDomainGrant{Project: projects[g.ProjectID], Coverage: g.Coverage, PatternKind: g.PatternKind, Pattern: g.Pattern}
			if g.EnvironmentID != "" {
				e, err := tx.GetEnvironment(g.ProjectID, g.EnvironmentID)
				if err != nil {
					return err
				}
				if e.Kind != "persistent" || e.State == "archived" {
					continue
				}
				b.Environment = e.Name
			}
			v.Grants = append(v.Grants, b)
		}
		out.Domains = append(out.Domains, v)
	}
	if selected == "" {
		apps, err := blueprintResources[recipeApp](tx, "recipe_apps", ws)
		if err != nil {
			return err
		}
		if len(apps) > 0 && !perms["apps.manage"] {
			return errBlueprintForbidden
		}
		for _, app := range apps {
			if len(app.Domains) > 0 && !perms["workspace.domains"] {
				return errBlueprintForbidden
			}
			v := blueprintApp{Key: app.Name, Name: app.Name, Recipe: app.Recipe.ID, Config: maps.Clone(app.Config), Ports: app.Ports}
			for name, value := range v.Config {
				if _, ok := value.(string); ok {
					v.Config[name] = blueprintPlaceholder("app." + v.Key + ".config." + name)
				}
			}
			for _, route := range app.Domains {
				v.Routes = append(v.Routes, blueprintAppRoute{route.Endpoint, route.Host, route.ForceHTTPS})
			}
			out.Apps = append(out.Apps, v)
		}
	}
	return exportBlueprintBackups(tx, ws, selected, perms, services, out)
}

func (a *Server) planBlueprintExtras(tx *store.Tx, p *blueprintPlanner, ws, uid string, b stackBlueprint, projects, services map[string]string, apps []recipeApp) error {
	if err := a.planBlueprintDomains(tx, p, ws, uid, b.Domains, projects); err != nil {
		return err
	}
	if err := a.planBlueprintApps(tx, p, ws, b.Apps, apps); err != nil {
		return err
	}
	if b.Backups != nil {
		return a.planBlueprintBackups(tx, p, ws, *b.Backups, services, time.Now().UTC())
	}
	return nil
}

func (a *Server) planBlueprintDomains(tx *store.Tx, p *blueprintPlanner, ws, uid string, input []blueprintDomain, projects map[string]string) error {
	if len(input) == 0 {
		return nil
	}
	if !p.perms["workspace.domains"] {
		return errBlueprintForbidden
	}
	domains, err := readDomains(tx, ws)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	start := len(p.extra)
	for _, v := range input {
		host, ok := canonicalHostname(v.Name)
		if !ok || seen[host] || len(v.Policies) == 0 {
			return invalidBlueprint("invalid or duplicate workspace domain")
		}
		seen[host] = true
		d := WorkspaceDomain{ID: randomID(), Name: host, WorkspaceID: ws, Policies: v.Policies, Created: nowStamp(), CreatedBy: uid}
		for coverage, policy := range v.Policies {
			if !validPolicy(policy) || coverage != coverageApex && coverage != coverageDescendants || coverage == coverageDescendants && len(host) > 251 {
				return invalidBlueprint("invalid workspace domain policy")
			}
			d.Apex = d.Apex || coverage == coverageApex
			d.Subdomains = d.Subdomains || coverage == coverageDescendants
		}
		action, reason := "create", ""
		var old WorkspaceDomain
		for _, existing := range domains {
			if existing.Name == host {
				old = existing
				break
			}
		}
		if old.ID != "" {
			d.ID = old.ID
			switch p.request.Mode {
			case "sync":
				action = "update"
				if maps.Equal(old.Policies, d.Policies) {
					action = "unchanged"
				}
			default:
				action, reason = "conflict", "hostname cannot be renamed"
				if p.request.Conflict == "skip" {
					action = "skip"
				}
			}
		}
		if err := a.checkDomainCoverage(tx, d); err != nil {
			var problem domainError
			if !errors.As(err, &problem) {
				return err
			}
			action, reason = "conflict", problem.Error()
		}
		p.change("domain", host, action, reason)
		if action == "conflict" || action == "skip" {
			continue
		}
		p.domains = append(p.domains, d)
		if action == "create" || action == "update" {
			p.extra = append(p.extra, func(tx *store.Tx) error {
				if old.ID == "" {
					return a.insertDomain(tx, d)
				}
				for coverage, policy := range old.Policies {
					if d.Policies[coverage] != policy {
						if _, err := tx.Exec("DELETE FROM domain_policies WHERE domain_id=? AND coverage=?", d.ID, coverage); err != nil {
							return err
						}
					}
				}
				for coverage, policy := range d.Policies {
					if old.Policies[coverage] == policy {
						continue
					}
					if _, err := tx.Exec("INSERT INTO domain_policies VALUES(?,?,?) ON CONFLICT(domain_id,coverage) DO UPDATE SET policy=excluded.policy", d.ID, coverage, policy); err != nil {
						return err
					}
				}
				return nil
			})
		}
		grants, err := domainGrants(tx, d.ID, "")
		if err != nil {
			return err
		}
		for _, in := range v.Grants {
			projectID, known := projects[in.Project]
			if !known {
				return invalidBlueprint("domain grant references an unknown project")
			}
			if projectID == "" {
				p.change("domain grant", host+" / "+in.Project, "skip", "project will not be created")
				continue
			}
			g := domainGrant{Coverage: in.Coverage, ProjectID: projectID, PatternKind: in.PatternKind, Pattern: in.Pattern}
			if in.Environment != "" {
				for _, project := range p.projects {
					if project.record.ID == projectID {
						for _, e := range project.envs {
							if e.env.Name == in.Environment {
								g.EnvironmentID = e.env.ID
							}
						}
					}
				}
				if g.EnvironmentID == "" {
					return invalidBlueprint("domain grant references an unknown environment")
				}
			}
			if !g.validate(d) {
				return invalidBlueprint("invalid domain grant")
			}
			grantName := strings.TrimSpace(host + " / " + in.Project + " " + g.Pattern)
			if slices.ContainsFunc(grants, func(existing domainGrant) bool {
				existing.ID = ""
				return existing == g && old.Policies[existing.Coverage] == d.Policies[existing.Coverage]
			}) {
				p.change("domain grant", grantName, "unchanged", "")
				continue
			}
			grants = append(grants, g)
			p.change("domain grant", grantName, "create", "")
			p.extra = append(p.extra, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO domain_grants(id,domain_id,workspace_id,coverage,project_id,environment_id,pattern_kind,pattern)
					VALUES(?,?,?,?,?,nullif(?,''),?,?)`, randomID(), d.ID, ws, g.Coverage, g.ProjectID, g.EnvironmentID, g.PatternKind, g.Pattern)
				return err
			})
		}
	}
	if len(p.extra) == start {
		return nil
	}
	p.extra = append(p.extra, func(tx *store.Tx) error {
		claims, err := a.verifyDomainClaims(tx, ws)
		if err != nil {
			return err
		}
		if len(claims) != 0 {
			return invalidBlueprint("domain changes would invalidate existing hostname claims")
		}
		return nil
	})
	return nil
}

func (a *Server) planBlueprintApps(tx *store.Tx, p *blueprintPlanner, ws string, input []blueprintApp, existing []recipeApp) error {
	if len(input) == 0 {
		return nil
	}
	if !p.perms["apps.manage"] {
		return errBlueprintForbidden
	}
	names := map[string]bool{}
	old := map[string]recipeApp{}
	for _, app := range existing {
		if app.WorkspaceID == ws {
			names[app.Name], old[app.Name] = true, app
		}
	}
	keys, plannedHosts := map[string]string{}, map[string]string{}
	index, _ := a.recipeRegistry()
	domains, err := readDomains(tx, ws)
	if err != nil {
		return err
	}
	dashboardHost, _ := canonicalHostname(a.currentDashboardDomain())
	for _, v := range input {
		if len(v.Routes) > 0 && !p.perms["workspace.domains"] {
			return errBlueprintForbidden
		}
		if err := blueprintUniqueKey(keys, v.Key); err != nil {
			return err
		}
		recipe, ok := index[v.Recipe]
		if !ok {
			return invalidBlueprint("unknown app recipe")
		}
		name, active, err := p.name("app", v.Name, names, serviceName.MatchString, false)
		if err != nil {
			return err
		}
		if !active {
			continue
		}
		change := len(p.preview.Changes) - 1
		prior := old[name]
		update := prior.ID != "" && p.request.Mode == "sync"
		app := recipeApp{ID: randomID(), WorkspaceID: ws, Name: name, Recipe: recipe, Status: "stopped", Created: time.Now().UTC(),
			Domains: []recipeDomain{}, Containers: map[string]appStatus{}}
		if update {
			app = prior
			if prior.Recipe.ID != recipe.ID {
				p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "an existing app cannot change recipes"
				p.preview.CanApply = false
				continue
			}
			recipe = prior.Recipe
		}
		config := map[string]any{}
		for key, value := range v.Config {
			ref, redacted := value.(string)
			if redacted && strings.HasPrefix(ref, "${secret:") {
				f := recipe.Config.Properties[key]
				sample := "Blueprint1!"
				if f.MinLength != nil && len(sample) < *f.MinLength {
					sample = strings.Repeat("a", *f.MinLength)
				}
				if f.MaxLength != nil && len(sample) > *f.MaxLength {
					sample = sample[:*f.MaxLength]
				}
				if len(f.Enum) > 0 {
					if s, ok := f.Enum[0].(string); ok {
						sample = s
					}
				}
				if s, ok := prior.Config[key].(string); update && ok {
					p.reuse = map[string]string{ref: s}
				}
				value, err = p.secret(ref, sample, true)
				p.reuse = nil
				if err != nil {
					return err
				}
			}
			config[key] = value
		}
		app.Config, err = recipe.Config.Validate(config, true)
		if err != nil {
			return invalidBlueprint("invalid app configuration: " + err.Error())
		}
		app.Ports = map[string]int{}
		for _, port := range recipe.Ports {
			app.Ports[port.ID] = port.HostPort
		}
		for id, n := range v.Ports {
			if _, ok := app.Ports[id]; !ok || n < 0 || n > 65535 {
				return invalidBlueprint("invalid app port")
			}
			app.Ports[id] = n
		}
		ports := map[string]bool{}
		for _, port := range recipe.Ports {
			n := app.Ports[port.ID]
			if n == 0 || update && prior.Ports[port.ID] == n {
				continue
			}
			key := port.Protocol + "/" + fmt.Sprint(n)
			if ports[key] || a.daemonPortReserved(n) || slices.ContainsFunc(existing, func(other recipeApp) bool {
				return other.ID != app.ID && recipePortUsed(other, n, port.Protocol)
			}) || port.Protocol == "tcp" && (p.servicePorts[n] || slices.ContainsFunc(p.services, func(s Service) bool { return s.ExternalPort == n })) {
				p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "published port already in use"
				p.preview.CanApply = false
			}
			ports[key] = true
		}
		if update && (prior.Running || prior.Action != "") && (!reflect.DeepEqual(prior.Config, app.Config) || !maps.Equal(prior.Ports, app.Ports)) {
			p.preview.Changes[change].Action, p.preview.Changes[change].Reason = "conflict", "stop the app before changing its configuration"
			p.preview.CanApply = false
		}
		existing = append(existing, app)
		app.Domains = slices.Clone(app.Domains)
		newHosts := []string{}
		for _, route := range v.Routes {
			host, valid := canonicalHostname(route.Host)
			if !valid || plannedHosts[host] != "" || !slices.ContainsFunc(recipe.HTTP, func(e recipes.Endpoint) bool { return e.ID == route.Endpoint }) {
				return invalidBlueprint("invalid or duplicate app route")
			}
			plannedHosts[host] = app.ID
			if host == dashboardHost || !slices.ContainsFunc(append(slices.Clone(domains), p.domains...), func(d WorkspaceDomain) bool { return d.matches(host) }) {
				p.change("app route", host, "conflict", "hostname must be covered by a workspace domain and cannot serve the dashboard")
				continue
			}
			current := slices.IndexFunc(app.Domains, func(d recipeDomain) bool { return d.Host == host })
			if current >= 0 {
				d := &app.Domains[current]
				d.Endpoint, d.ForceHTTPS = route.Endpoint, route.ForceHTTPS
				continue
			}
			var owner string
			err := tx.QueryRow("SELECT target_id FROM host_claims WHERE host=?", host).Scan(&owner)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if owner != "" && owner != app.ID {
				p.change("app route", host, "conflict", "hostname is already claimed")
				continue
			}
			app.Domains = append(app.Domains, recipeDomain{ID: randomID(), Endpoint: route.Endpoint, Host: host, ForceHTTPS: route.ForceHTTPS})
			newHosts = append(newHosts, host)
		}
		if update && reflect.DeepEqual(app, prior) && p.preview.Changes[change].Action == "update" {
			p.preview.Changes[change].Action = "unchanged"
			continue
		}
		p.notifications = append(p.notifications, Record{ID: app.ID, Kind: "recipe_apps", WorkspaceID: ws})
		p.extra = append(p.extra, func(tx *store.Tx) error {
			if err := insertBlueprintResource(tx, "recipe_apps", app.ID, ws, app); err != nil {
				return err
			}
			for _, host := range newHosts {
				if _, err := a.claimHost(tx, ws, targetRecipeApp, app.ID, host, false); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return nil
}
