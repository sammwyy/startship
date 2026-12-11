package server

import (
	"database/sql"
	"fmt"
	"net"
	"strings"
	"time"

	"golang.org/x/net/idna"

	"github.com/sammwyy/startship/internal/store"
)

const (
	coverageApex        = "apex"
	coverageDescendants = "descendants"
	policyAll           = "all"
	policySelected      = "selected"
	policyRestricted    = "restricted"
	targetEnvironment   = "environment"
	targetRecipeApp     = "recipe_app"
)

type domainGrant struct {
	ID            string `json:"id"`
	Coverage      string `json:"coverage"`
	ProjectID     string `json:"project_id"`
	EnvironmentID string `json:"environment_id,omitempty"`
	PatternKind   string `json:"pattern_kind"`
	Pattern       string `json:"pattern"`
}

type domainQuery interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

type domainError struct {
	status  int
	message string
	hosts   []string
}

func (e domainError) Error() string { return e.message }

func domainFailure(status int, message string) domainError {
	return domainError{status: status, message: message}
}

func canonicalHostname(raw string) (string, bool) {
	name, err := idna.Lookup.ToASCII(strings.TrimSpace(raw))
	name = strings.TrimSuffix(strings.ToLower(name), ".")
	return name, err == nil && len(name) <= 253 && net.ParseIP(name) == nil && domainPattern.MatchString(name)
}

func descendant(host, base string) bool {
	return strings.HasSuffix(host, "."+base)
}

func validPolicy(p string) bool {
	return p == policyAll || p == policySelected || p == policyRestricted
}

func (g *domainGrant) validate(d WorkspaceDomain) bool {
	policy := d.policy(g.Coverage)
	if policy == policySelected {
		return g.PatternKind == "zone" && g.Pattern == ""
	}
	if policy != policyRestricted {
		return false
	}
	raw := g.Pattern
	if g.PatternKind == "wildcard" {
		var ok bool
		raw, ok = strings.CutPrefix(strings.TrimSpace(raw), "*.")
		if !ok {
			return false
		}
	}
	host, ok := canonicalHostname(raw)
	if !ok {
		return false
	}
	switch g.PatternKind {
	case "host":
		if g.Coverage == coverageApex && host != d.Name || g.Coverage == coverageDescendants && !descendant(host, d.Name) {
			return false
		}
		g.Pattern = host
	case "wildcard":
		if g.Coverage != coverageDescendants || host != d.Name && !descendant(host, d.Name) || len(host) > 251 {
			return false
		}
		g.Pattern = "*." + host
	case "namespace":
		if g.Coverage != coverageDescendants || !descendant(host, d.Name) || len(host) > 251 {
			return false
		}
		g.Pattern = host
	default:
		return false
	}
	return true
}

func (g domainGrant) matches(host string) bool {
	switch g.PatternKind {
	case "zone":
		return true
	case "host":
		return host == g.Pattern
	case "namespace":
		return descendant(host, g.Pattern)
	case "wildcard":
		_, base, found := strings.Cut(host, ".")
		return found && base == strings.TrimPrefix(g.Pattern, "*.")
	}
	return false
}

func domainGrants(q domainQuery, domainID, projectID string) ([]domainGrant, error) {
	rows, err := q.Query(`SELECT id,coverage,project_id,coalesce(environment_id,''),pattern_kind,pattern
		FROM domain_grants WHERE domain_id=? AND (?='' OR project_id=?) ORDER BY coverage,project_id,pattern,id`, domainID, projectID, projectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	grants := []domainGrant{}
	for rows.Next() {
		var g domainGrant
		if err := rows.Scan(&g.ID, &g.Coverage, &g.ProjectID, &g.EnvironmentID, &g.PatternKind, &g.Pattern); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func effectiveDomain(domains []WorkspaceDomain, host string) (WorkspaceDomain, string) {
	var best WorkspaceDomain
	var coverage string
	for _, d := range domains {
		if d.Apex && d.Name == host {
			return d, coverageApex
		}
		if d.Subdomains && descendant(host, d.Name) && len(d.Name) > len(best.Name) {
			best, coverage = d, coverageDescendants
		}
	}
	return best, coverage
}

func (a *Server) authorizeHost(q domainQuery, ws, kind, target, host string, adminBypass bool) error {
	var projectID string
	switch kind {
	case targetRecipeApp:
		var id string
		if err := q.QueryRow("SELECT id FROM recipe_apps WHERE id=? AND workspace_id=?", target, ws).Scan(&id); err != nil {
			if err == sql.ErrNoRows {
				return domainFailure(403, "invalid workspace application")
			}
			return err
		}
	case targetEnvironment:
		if err := q.QueryRow("SELECT project_id FROM environments WHERE id=? AND workspace_id=? AND state='enabled'", target, ws).Scan(&projectID); err != nil {
			if err == sql.ErrNoRows {
				return domainFailure(403, "invalid route environment")
			}
			return err
		}
	default:
		return fmt.Errorf("invalid hostname target kind %q", kind)
	}

	policy := platformPoliciesFrom(q).Domains
	if adminBypass && policy.AdminBypass {
		return nil
	}

	domains, err := readDomains(q, ws)
	if err != nil {
		return err
	}
	d, coverage := effectiveDomain(domains, host)
	if coverage == "" {
		if !policy.RestrictProjectDomains {
			allDomains, err := readDomains(q, "")
			if err != nil {
				return err
			}
			for _, other := range allDomains {
				if other.WorkspaceID != ws && other.matches(host) {
					return domainFailure(403, host+" is owned by another workspace")
				}
			}
			if policy.RequireDNSVerification {
				return domainFailure(403, host+" must be registered and DNS-verified in this workspace before use")
			}
			return nil
		}
		return domainFailure(403, host+" is not covered by a workspace domain")
	}
	if policy.RequireDNSVerification && !d.Verified {
		return domainFailure(403, d.Name+" must pass DNS verification before routing traffic")
	}
	if kind == targetRecipeApp {
		return nil
	}
	if !policy.RestrictProjectDomains {
		return nil
	}
	if d.policy(coverage) == policyAll {
		return nil
	}
	grants, err := domainGrants(q, d.ID, projectID)
	if err != nil {
		return err
	}
	for _, g := range grants {
		if g.Coverage == coverage && (g.EnvironmentID == "" || g.EnvironmentID == target) && g.validate(d) && g.matches(host) {
			return nil
		}
	}
	return domainFailure(403, host+" is not delegated to this project environment")
}

func (a *Server) claimHost(tx *store.Tx, ws, kind, target, host string, adminBypass bool) (bool, error) {
	if dashboard, ok := canonicalHostname(a.currentDashboardDomain()); ok && dashboard == host {
		return false, domainFailure(409, "that hostname serves the Startship dashboard")
	}
	if err := a.authorizeHost(tx, ws, kind, target, host, adminBypass); err != nil {
		return false, err
	}
	var claimedWorkspace, claimedKind, claimedTarget string
	err := tx.QueryRow("SELECT workspace_id,target_kind,target_id FROM host_claims WHERE host=?", host).Scan(&claimedWorkspace, &claimedKind, &claimedTarget)
	switch {
	case err == sql.ErrNoRows:
		_, err = tx.Exec("INSERT INTO host_claims(host,workspace_id,target_kind,target_id,created_at) VALUES(?,?,?,?,?)", host, ws, kind, target, time.Now().Unix())
		return err == nil, err
	case err != nil:
		return false, err
	case claimedWorkspace != ws || claimedKind != kind || claimedTarget != target:
		return false, domainFailure(409, host+" is already claimed by another route target")
	default:
		return false, nil
	}
}
