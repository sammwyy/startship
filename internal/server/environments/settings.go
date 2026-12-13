package environments

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

type Patch struct {
	Name       *string                  `json:"name"`
	SourceRef  *string                  `json:"source_ref"`
	RefKind    *string                  `json:"ref_kind"`
	AutoDeploy *bool                    `json:"auto_deploy"`
	State      *string                  `json:"state"`
	Limits     *store.EnvironmentLimits `json:"limits"`
	Version    int64                    `json:"version"`
}

func (p Patch) Apply(e *store.Environment) error {
	if p.Name != nil {
		e.Name = strings.TrimSpace(*p.Name)
	}
	if e.Name == "" || len(e.Name) > 80 || strings.ContainsAny(e.Name, "/\r\n\t\x00") {
		return fmt.Errorf("environment name must contain 1–80 characters and no slashes")
	}
	if p.State != nil {
		e.State = *p.State
	}
	if e.State != "enabled" && e.State != "disabled" {
		return fmt.Errorf("environment state must be enabled or disabled")
	}
	if p.RefKind != nil {
		e.RefKind = *p.RefKind
	}
	if p.SourceRef != nil {
		e.SourceRef = p.SourceRef
	}
	switch e.RefKind {
	case "default":
		e.SourceRef = nil
	case "branch", "tag":
		if e.SourceRef == nil || !validEnvironmentRef(*e.SourceRef) {
			return fmt.Errorf("enter a valid Git %s name", e.RefKind)
		}
	default:
		return fmt.Errorf("ref kind must be default, branch or tag")
	}
	if p.AutoDeploy != nil {
		e.AutoDeploy = *p.AutoDeploy
	}
	if e.AutoDeploy && e.RefKind == "tag" {
		return fmt.Errorf("auto deploy is only supported for branches")
	}
	if p.Limits != nil {
		l := *p.Limits
		if err := ValidateLimits(l); err != nil {
			return err
		}
		body, err := json.Marshal(l)
		if err != nil {
			return err
		}
		e.Limits = string(body)
	}
	return nil
}

func validEnvironmentRef(ref string) bool {
	if ref == "" || ref == "@" || len(ref) > 255 || strings.HasPrefix(ref, "-") ||
		strings.ContainsAny(ref, " ~^:?*[\\") || strings.Contains(ref, "..") || strings.Contains(ref, "@{") ||
		strings.HasSuffix(ref, ".") {
		return false
	}
	for _, part := range strings.Split(ref, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".lock") {
			return false
		}
	}
	for _, char := range ref {
		if char < 32 || char == 127 {
			return false
		}
	}
	return true
}

const maxEnvironmentPids = 4194304

func ValidateLimits(l store.EnvironmentLimits) error {
	if l.MemoryMB < 0 || l.MemoryMB > 1048576 || l.MemoryMB > 0 && l.MemoryMB < 6 ||
		l.CPUs < 0 || l.CPUs > 1024 || math.IsNaN(l.CPUs) || math.IsInf(l.CPUs, 0) ||
		l.PidsLimit < 0 || l.PidsLimit > maxEnvironmentPids || l.PidsLimit > 0 && l.PidsLimit < 16 {
		return fmt.Errorf("invalid environment resource limits")
	}
	return nil
}
