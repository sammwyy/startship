package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

const domainChallengePrefix = "_startship-challenge."

type WorkspaceDomain struct {
	ID                 string            `json:"id"`
	WorkspaceID        string            `json:"workspace_id"`
	Name               string            `json:"name"`
	Apex               bool              `json:"apex"`
	Subdomains         bool              `json:"subdomains"`
	Policies           map[string]string `json:"policies"`
	Routes             int               `json:"routes"`
	Verified           bool              `json:"verified"`
	VerificationRecord string            `json:"verification_record,omitempty"`
	VerificationToken  string            `json:"verification_token,omitempty"`
	VerifiedAt         string            `json:"verified_at,omitempty"`
	Created            string            `json:"created"`
	CreatedBy          string            `json:"created_by"`
}

var domainPattern = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]([a-z0-9-]{0,61}[a-z0-9])?$`)

func (d WorkspaceDomain) policy(coverage string) string { return d.Policies[coverage] }

func (d WorkspaceDomain) matches(host string) bool {
	return d.Apex && host == d.Name || d.Subdomains && descendant(host, d.Name)
}

func (d WorkspaceDomain) overlaps(o WorkspaceDomain) bool {
	return d.Name == o.Name || d.Subdomains && descendant(o.Name, d.Name) || o.Subdomains && descendant(d.Name, o.Name)
}

func readDomains(q domainQuery, workspaceID string) ([]WorkspaceDomain, error) {
	rows, err := q.Query(`SELECT d.id,d.workspace_id,d.name,d.verified,d.verification_token,d.verified_at,d.created,d.created_by,
		coalesce(ap.policy,''),coalesce(sub.policy,'')
		FROM workspace_domains d
		LEFT JOIN domain_policies ap ON ap.domain_id=d.id AND ap.coverage='apex'
		LEFT JOIN domain_policies sub ON sub.domain_id=d.id AND sub.coverage='descendants'
		WHERE (?='' OR d.workspace_id=?) ORDER BY d.name`, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []WorkspaceDomain{}
	for rows.Next() {
		var d WorkspaceDomain
		var verified int
		var apex, sub string
		if err := rows.Scan(&d.ID, &d.WorkspaceID, &d.Name, &verified, &d.VerificationToken, &d.VerifiedAt, &d.Created, &d.CreatedBy, &apex, &sub); err != nil {
			return nil, err
		}
		d.Verified = verified != 0
		d.VerificationRecord = domainChallengePrefix + d.Name
		d.Policies = map[string]string{}
		if apex != "" {
			d.Apex, d.Policies[coverageApex] = true, apex
		}
		if sub != "" {
			d.Subdomains, d.Policies[coverageDescendants] = true, sub
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (a *Server) domains(workspaceID string) []WorkspaceDomain {
	domains, _ := readDomains(a.store.DB, workspaceID)
	return domains
}

func (a *Server) lookupTXTRecords(ctx context.Context, name string) ([]string, error) {
	if a.lookupTXT != nil {
		return a.lookupTXT(ctx, name)
	}
	return net.DefaultResolver.LookupTXT(ctx, name)
}

func (a *Server) routeAllowed(workspaceID, host string, adminBypass bool) bool {
	if workspaceID == "" {
		return false
	}
	policy := a.platformPolicies().Domains
	if adminBypass && policy.AdminBypass {
		if dashboard, ok := canonicalHostname(a.currentDashboardDomain()); ok && dashboard == host {
			return false
		}
		return true
	}
	d, coverage := effectiveDomain(a.domains(workspaceID), host)
	if coverage != "" {
		if policy.RequireDNSVerification && !d.Verified {
			return false
		}
		return true
	}
	if !policy.RestrictProjectDomains && !policy.RequireDNSVerification {
		for _, other := range a.domains("") {
			if other.WorkspaceID != workspaceID && other.matches(host) {
				return false
			}
		}
		return true
	}
	return false
}

func parseDomain(name string, subdomains bool) (WorkspaceDomain, bool) {
	name = strings.TrimSpace(name)
	d := WorkspaceDomain{Apex: true, Subdomains: subdomains, Policies: map[string]string{}}
	if rest, ok := strings.CutPrefix(name, "*."); ok {
		name, d.Apex, d.Subdomains = rest, false, true
	}
	if d.Apex {
		d.Policies[coverageApex] = policyRestricted
	}
	if d.Subdomains {
		d.Policies[coverageDescendants] = policyRestricted
	}
	var ok bool
	d.Name, ok = canonicalHostname(name)
	return d, ok && (!d.Subdomains || len(d.Name) <= 251)
}

func (a *Server) checkDomainCoverage(tx *store.Tx, d WorkspaceDomain) error {
	if dashboard, ok := canonicalHostname(a.currentDashboardDomain()); ok && d.matches(dashboard) {
		return domainFailure(409, "that domain serves the Startship dashboard")
	}
	domains, err := readDomains(tx, "")
	if err != nil {
		return err
	}
	for _, existing := range domains {
		if existing.ID == d.ID {
			continue
		}
		if existing.WorkspaceID != d.WorkspaceID && existing.overlaps(d) {
			return domainFailure(409, d.Name+" overlaps a domain another workspace owns")
		}
		if existing.Name == d.Name {
			return domainFailure(409, d.Name+" is already in this workspace")
		}
	}
	return nil
}

func (a *Server) insertDomain(tx *store.Tx, d WorkspaceDomain) error {
	if err := a.checkDomainCoverage(tx, d); err != nil {
		return err
	}
	if d.VerificationToken == "" {
		d.VerificationToken = "startship-verify=" + randomID()[:24]
	}
	verified := 0
	if d.Verified {
		verified = 1
	}
	if _, err := tx.Exec("INSERT INTO workspace_domains(id,workspace_id,name,verified,verification_token,verified_at,created,created_by) VALUES(?,?,?,?,?,?,?,?)",
		d.ID, d.WorkspaceID, d.Name, verified, d.VerificationToken, d.VerifiedAt, d.Created, d.CreatedBy); err != nil {
		return err
	}
	for coverage, policy := range d.Policies {
		if _, err := tx.Exec("INSERT INTO domain_policies(domain_id,coverage,policy) VALUES(?,?,?)", d.ID, coverage, policy); err != nil {
			return err
		}
	}
	return nil
}

// addDomainCoverage adds the coverage zones a workspace does not have yet to an
// existing domain, so registering example.com after *.example.com (or the other
// way round) extends the same domain instead of failing.
func (a *Server) addDomainCoverage(tx *store.Tx, d WorkspaceDomain, policies map[string]string) (WorkspaceDomain, error) {
	merged := d
	merged.Policies = map[string]string{}
	for coverage, policy := range d.Policies {
		merged.Policies[coverage] = policy
	}
	var added bool
	for coverage, policy := range policies {
		if merged.policy(coverage) != "" {
			continue
		}
		merged.Policies[coverage], added = policy, true
	}
	if !added {
		return d, domainFailure(409, d.Name+" is already in this workspace")
	}
	merged.Apex, merged.Subdomains = merged.policy(coverageApex) != "", merged.policy(coverageDescendants) != ""
	if merged.Subdomains && len(merged.Name) > 251 {
		return d, domainFailure(400, "enter a domain like example.com or *.example.com")
	}
	if err := a.checkDomainCoverage(tx, merged); err != nil {
		return d, err
	}
	for coverage, policy := range merged.Policies {
		if d.policy(coverage) != "" {
			continue
		}
		if _, err := tx.Exec("INSERT INTO domain_policies(domain_id,coverage,policy) VALUES(?,?,?)", d.ID, coverage, policy); err != nil {
			return d, err
		}
	}
	return merged, nil
}

type hostnameClaim struct {
	host, workspace, kind, target string
	adminBypass                   bool
}

func domainClaims(q domainQuery, workspace string) ([]hostnameClaim, error) {
	rows, err := q.Query("SELECT host,workspace_id,target_kind,target_id,admin_bypass FROM host_claims WHERE (?='' OR workspace_id=?) ORDER BY host", workspace, workspace)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var claims []hostnameClaim
	for rows.Next() {
		var c hostnameClaim
		if err := rows.Scan(&c.host, &c.workspace, &c.kind, &c.target, &c.adminBypass); err != nil {
			return nil, err
		}
		claims = append(claims, c)
	}
	return claims, rows.Err()
}

func (a *Server) verifyDomainClaims(tx *store.Tx, ws string) ([]hostnameClaim, error) {
	claims, err := domainClaims(tx, ws)
	if err != nil {
		return nil, err
	}
	var affected []hostnameClaim
	for _, c := range claims {
		if _, err := a.authorizeHost(tx, ws, c.kind, c.target, c.host, c.adminBypass); err != nil {
			var problem domainError
			if !errors.As(err, &problem) {
				return nil, err
			}
			affected = append(affected, c)
		}
	}
	return affected, nil
}

func reportDomainError(w http.ResponseWriter, err error, fallback string) {
	var problem domainError
	if errors.As(err, &problem) {
		if len(problem.hosts) > 0 {
			reply(w, problem.status, map[string]any{"error": problem.message, "affected_hosts": problem.hosts})
		} else {
			fail(w, problem.status, problem.message)
		}
		return
	}
	fail(w, 500, fallback)
}

func (a *Server) workspaceDomains(ws Record, x *access, includeGrants bool) (map[string]any, error) {
	manage := x.at(ws.ID, "")["workspace.domains"]
	list, err := readDomains(a.store.DB, ws.ID)
	if err != nil {
		return nil, err
	}
	for _, route := range a.publicRouteRecords() {
		if route.WorkspaceID != ws.ID && projectWorkspace(x.project(route.ProjectID)) != ws.ID {
			continue
		}
		if route.ProjectID == "" && !x.at(ws.ID, "")["apps.manage"] || route.ProjectID != "" && !x.visible(route) {
			continue
		}
		d, _ := effectiveDomain(list, route.Host)
		for i := range list {
			if list[i].ID == d.ID {
				list[i].Routes++
			}
		}
	}
	result := map[string]any{"domains": list, "can_manage": manage}
	if manage && includeGrants {
		grants := map[string][]domainGrant{}
		for _, domain := range list {
			grants[domain.ID], err = domainGrants(a.store.DB, domain.ID, "")
			if err != nil {
				return nil, err
			}
		}
		result["grants"] = grants
	}
	return result, nil
}

func (a *Server) publishDomains(workspace string) {
	if workspace != "" {
		a.live.publish(liveEvent{changeKey: "domain_grants:" + workspace})
	}
}

func (a *Server) domainsAPI(w http.ResponseWriter, r *http.Request, p []string, uid string, ws Record, x *access) {
	manage := x.at(ws.ID, "")["workspace.domains"]
	if len(p) == 4 && r.Method == "GET" {
		data, err := a.workspaceDomains(ws, x, true)
		if err != nil {
			fail(w, 500, "could not load workspace domains")
			return
		}
		reply(w, 200, data)
		return
	}
	if !manage {
		forbidden(w)
		return
	}
	if len(p) == 6 && p[5] == "verify" && r.Method == "POST" {
		a.verifyDomainAPI(w, r, uid, ws, p[4], x)
		return
	}
	if len(p) == 6 && p[5] == "grants" && r.Method == "GET" {
		var id string
		if err := a.store.DB.QueryRow("SELECT id FROM workspace_domains WHERE id=? AND workspace_id=?", p[4], ws.ID).Scan(&id); err != nil {
			fail(w, 404, "domain not found")
			return
		}
		grants, err := domainGrants(a.store.DB, id, "")
		if err != nil {
			fail(w, 500, "could not load domain assignments")
			return
		}
		reply(w, 200, grants)
		return
	}
	scope := activityScope{kind: scopeWorkspace, id: ws.ID, workspace: ws.ID}
	var result any = map[string]bool{"ok": true}
	status := 200
	detach := r.URL.Query().Get("detach") == "true"
	var detachedApps []Record
	projectAccess := map[string]map[string]bool{}
	for _, project := range a.store.List("projects", "") {
		if projectWorkspace(project) == ws.ID {
			projectAccess[project.ID] = x.at(ws.ID, project.ID)
		}
	}
	lockedApps := map[string]*sync.Mutex{}
	defer func() {
		for _, lock := range lockedApps {
			lock.Unlock()
		}
	}()
	a.certMu.Lock()
	defer a.certMu.Unlock()
	err := a.store.Tx(func(tx *store.Tx) error {
		var d WorkspaceDomain
		if len(p) >= 5 {
			domains, err := readDomains(tx, ws.ID)
			if err != nil {
				return err
			}
			for _, domain := range domains {
				if domain.ID == p[4] {
					d = domain
					break
				}
			}
			if d.ID == "" {
				return domainFailure(404, "domain not found")
			}
		}
		var action string
		var detail any
		switch {
		case len(p) == 4 && r.Method == "POST":
			var input struct {
				Name       string            `json:"name"`
				Subdomains bool              `json:"subdomains"`
				Policies   map[string]string `json:"policies"`
			}
			if decode(w, r, &input) != nil {
				return domainFailure(400, "invalid domain")
			}
			var ok bool
			d, ok = parseDomain(input.Name, input.Subdomains)
			if !ok {
				return domainFailure(400, "enter a domain like example.com or *.example.com")
			}
			for coverage, policy := range input.Policies {
				if d.policy(coverage) == "" || !validPolicy(policy) {
					return domainFailure(400, "invalid coverage policy")
				}
				d.Policies[coverage] = policy
			}
			existing, err := readDomains(tx, ws.ID)
			if err != nil {
				return err
			}
			for _, current := range existing {
				if current.Name == d.Name {
					merged, err := a.addDomainCoverage(tx, current, d.Policies)
					if err != nil {
						return err
					}
					d, action, detail, result = merged, "domain.policy", merged.Policies, merged
					break
				}
			}
			if action != "" {
				break
			}
			d.ID, d.WorkspaceID, d.Created, d.CreatedBy = randomID(), ws.ID, nowStamp(), uid
			d.VerificationToken = "startship-verify=" + randomID()[:24]
			d.VerificationRecord = domainChallengePrefix + d.Name
			if x.admin && platformPoliciesFrom(tx).Domains.AdminBypass {
				d.Verified = true
				d.VerifiedAt = nowStamp()
			}
			if err := a.insertDomain(tx, d); err != nil {
				return err
			}
			action, detail, result, status = "domain.create", d.Policies, d, 201
		case len(p) == 5 && r.Method == "PATCH":
			var input struct {
				Policies map[string]string `json:"policies"`
			}
			if decode(w, r, &input) != nil || len(input.Policies) == 0 {
				return domainFailure(400, "provide coverage policies to update")
			}
			for coverage, policy := range input.Policies {
				if coverage != coverageApex && coverage != coverageDescendants || policy != "" && !validPolicy(policy) {
					return domainFailure(400, "invalid coverage policy")
				}
				if policy == d.policy(coverage) {
					continue
				}
				if _, err := tx.Exec("DELETE FROM domain_policies WHERE domain_id=? AND coverage=?", d.ID, coverage); err != nil {
					return err
				}
				if policy == "" {
					delete(d.Policies, coverage)
					continue
				}
				if _, err := tx.Exec("INSERT INTO domain_policies(domain_id,coverage,policy) VALUES(?,?,?)", d.ID, coverage, policy); err != nil {
					return err
				}
				d.Policies[coverage] = policy
			}
			d.Apex, d.Subdomains = d.policy(coverageApex) != "", d.policy(coverageDescendants) != ""
			if len(d.Policies) == 0 || d.Subdomains && len(d.Name) > 251 {
				return domainFailure(400, "keep at least one valid coverage zone")
			}
			if err := a.checkDomainCoverage(tx, d); err != nil {
				return err
			}
			action, detail, result = "domain.policy", d.Policies, d
		case len(p) == 5 && r.Method == "DELETE":
			if _, err := tx.Exec("DELETE FROM workspace_domains WHERE id=?", d.ID); err != nil {
				return err
			}
			action = "domain.delete"
		case len(p) == 6 && p[5] == "grants" && r.Method == "POST":
			var grant domainGrant
			if decode(w, r, &grant) != nil || !grant.validate(d) {
				return domainFailure(400, "assignment must match the coverage policy and stay inside its zone")
			}
			project, err := tx.Get(grant.ProjectID)
			if err != nil || project.Kind != "projects" || projectWorkspace(project) != ws.ID {
				return domainFailure(400, "project must belong to this workspace")
			}
			var environment any
			if grant.EnvironmentID != "" {
				env, err := tx.GetEnvironment(grant.ProjectID, grant.EnvironmentID)
				if err != nil || env.State != "enabled" {
					return domainFailure(400, "environment must be enabled and belong to the project")
				}
				environment = env.ID
			}
			grant.ID = randomID()
			inserted, err := tx.Exec(`INSERT INTO domain_grants(id,domain_id,coverage,workspace_id,project_id,environment_id,pattern_kind,pattern)
				VALUES(?,?,?,?,?,?,?,?) ON CONFLICT DO NOTHING`, grant.ID, d.ID, grant.Coverage, ws.ID, grant.ProjectID, environment, grant.PatternKind, grant.Pattern)
			if err != nil {
				return err
			}
			if n, err := inserted.RowsAffected(); err != nil || n == 0 {
				return domainFailure(409, "that assignment already exists")
			}
			action, detail, result, status = "domain.grant.add", grant, grant, 201
		case len(p) == 7 && p[5] == "grants" && r.Method == "DELETE":
			deleted, err := tx.Exec("DELETE FROM domain_grants WHERE id=? AND domain_id=?", p[6], d.ID)
			if err != nil {
				return err
			}
			if n, err := deleted.RowsAffected(); err != nil || n == 0 {
				return domainFailure(404, "assignment not found")
			}
			action, detail = "domain.grant.remove", map[string]string{"id": p[6]}
		default:
			return domainFailure(405, "method not allowed")
		}
		affected, err := a.verifyDomainClaims(tx, ws.ID)
		if err != nil {
			return err
		}
		if len(affected) != 0 {
			visible := []string{}
			canDetach := true
			for _, claim := range affected {
				if claim.kind == targetRecipeApp {
					if x.at(ws.ID, "")["apps.manage"] {
						visible = append(visible, claim.host)
					} else {
						canDetach = false
					}
					continue
				}
				var projectID string
				if err := tx.QueryRow("SELECT project_id FROM environments WHERE id=?", claim.target).Scan(&projectID); err != nil {
					return err
				}
				if projectAccess[projectID]["project.view"] {
					visible = append(visible, claim.host)
				}
				canDetach = canDetach && projectAccess[projectID]["domains.manage"]
			}
			if !detach || !canDetach {
				return domainError{status: 409, message: "this change would invalidate active hostname claims; detach the affected routes first", hosts: visible}
			}
			for _, claim := range affected {
				if claim.kind == targetRecipeApp {
					if lockedApps[claim.target] == nil {
						lock := serviceLock("recipe:" + claim.target)
						if !lock.TryLock() {
							return domainFailure(409, "an affected application is busy; try again when it is idle")
						}
						lockedApps[claim.target] = lock
					}
					var body string
					if err := tx.QueryRow("SELECT body FROM recipe_apps WHERE id=? AND workspace_id=?", claim.target, ws.ID).Scan(&body); err != nil {
						return err
					}
					var app recipeApp
					if err := json.Unmarshal([]byte(body), &app); err != nil {
						return err
					}
					if app.Action != "" {
						return domainFailure(409, "an affected application is busy; try again when it is idle")
					}
					kept := app.Domains[:0]
					for _, domain := range app.Domains {
						if domain.Host != claim.host {
							kept = append(kept, domain)
						}
					}
					app.Domains = kept
					raw, err := json.Marshal(app)
					if err != nil {
						return err
					}
					if _, err := tx.Exec("UPDATE recipe_apps SET body=? WHERE id=?", string(raw), app.ID); err != nil {
						return err
					}
					if _, err := tx.Exec("DELETE FROM host_claims WHERE host=?", claim.host); err != nil {
						return err
					}
					detachedApps = append(detachedApps, Record{ID: app.ID, Kind: "recipe_apps", WorkspaceID: ws.ID})
				} else {
					rows, err := tx.Query("SELECT id FROM environment_routes WHERE host=? AND environment_id=? AND id=source_route_id", claim.host, claim.target)
					if err != nil {
						return err
					}
					var routeIDs []string
					for rows.Next() {
						var id string
						if err := rows.Scan(&id); err != nil {
							rows.Close()
							return err
						}
						routeIDs = append(routeIDs, id)
					}
					err = rows.Err()
					rows.Close()
					if err != nil {
						return err
					}
					for _, id := range routeIDs {
						route, err := tx.Get(id)
						if err != nil {
							return err
						}
						if err := tx.Delete(route); err != nil {
							return err
						}
					}
					if _, err := tx.Exec("DELETE FROM environment_routes WHERE host=? AND environment_id=?", claim.host, claim.target); err != nil {
						return err
					}
					if _, err := tx.Exec("DELETE FROM host_claims WHERE host=? AND target_kind=? AND target_id=?", claim.host, targetEnvironment, claim.target); err != nil {
						return err
					}
				}
				if err := auditRouteRelease(r.Context(), tx, uid, claim.host, scope); err != nil {
					return err
				}
			}
		}
		return writeAudit(tx, requestSession(r.Context()), uid, action, d.Name, "system", scope, detail)
	})
	if err != nil {
		reportDomainError(w, err, "could not save workspace domains")
		return
	}
	a.publishActivity(uid, scope)
	a.publishDomains(ws.ID)
	a.store.Notify(detachedApps...)
	a.refresh()
	reply(w, status, result)
}

func (a *Server) verifyDomainAPI(w http.ResponseWriter, r *http.Request, uid string, ws Record, domainID string, x *access) {
	domains, err := readDomains(a.store.DB, ws.ID)
	if err != nil {
		fail(w, 500, "could not load workspace domains")
		return
	}
	var target WorkspaceDomain
	for _, d := range domains {
		if d.ID == domainID {
			target = d
			break
		}
	}
	if target.ID == "" {
		fail(w, 404, "domain not found")
		return
	}
	if target.Verified {
		reply(w, 200, target)
		return
	}
	policy := a.platformPolicies().Domains
	verified := false
	if x.admin && policy.AdminBypass {
		verified = true
	} else {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		records, err := a.lookupTXTRecords(ctx, target.VerificationRecord)
		if err != nil {
			fail(w, 422, fmt.Sprintf("DNS TXT lookup failed for %s; publish TXT value %q and retry", target.VerificationRecord, target.VerificationToken))
			return
		}
		for _, rec := range records {
			if strings.TrimSpace(rec) == target.VerificationToken {
				verified = true
				break
			}
		}
		if !verified {
			fail(w, 422, fmt.Sprintf("TXT record %s does not contain expected token %q", target.VerificationRecord, target.VerificationToken))
			return
		}
	}
	now := nowStamp()
	scope := activityScope{kind: scopeWorkspace, id: ws.ID, workspace: ws.ID}
	err = a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec("UPDATE workspace_domains SET verified=1, verified_at=? WHERE id=? AND workspace_id=?", now, target.ID, ws.ID); err != nil {
			return err
		}
		return writeAudit(tx, requestSession(r.Context()), uid, "domain.verify", target.Name, "system", scope, map[string]string{
			"record": target.VerificationRecord,
		})
	})
	if err != nil {
		fail(w, 500, "could not save domain verification")
		return
	}
	target.Verified = true
	target.VerifiedAt = now
	a.publishActivity(uid, scope)
	a.publishDomains(ws.ID)
	a.refresh()
	reply(w, 200, target)
}
