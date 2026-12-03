package server

import (
	"fmt"
	"os/exec"
	"strings"
)

func (a *Server) sourceRevision(source Record, dir string) (string, error) {
	if source.SourceArchiveID != "" {
		return source.SourceArchiveID, nil
	}
	sha, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	return strings.TrimSpace(string(sha)), err
}

// A source belongs to a project. Apps only select a build root within it.
func (a *Server) projectSource(app Record) (Record, error) {
	p, err := a.store.Get(app.ProjectID)
	if err != nil || p.Kind != "projects" || p.Owner != app.Owner {
		return Record{}, fmt.Errorf("project source unavailable")
	}
	if p.GitURL == "" && p.SourceArchiveID == "" {
		return Record{}, fmt.Errorf("configure the project's shared source before deploying")
	}
	if p.Branch == "" && p.SourceArchiveID == "" {
		p.Branch = "main"
	}
	return p, nil
}
