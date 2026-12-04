package server

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

func previewSlug(branch string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(branch) {
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			b.WriteRune(c)
		} else {
			b.WriteByte('-')
		}
	}
	slug := strings.Trim(b.String(), "-")
	if len(slug) > 40 {
		slug = strings.TrimRight(slug[:40], "-")
	}
	if slug == "" {
		slug = "branch"
	}
	return slug
}

func shortHash(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))[:6]
}

func previewHost(slug, host string) string {
	label, rest, dotted := strings.Cut(host, ".")
	if !dotted {
		return slug + "." + host
	}
	label = slug + "--" + label
	if len(label) > 63 {
		label = strings.TrimRight(label[:56], "-") + "-" + shortHash(label)
	}
	return label + "." + rest
}

func (a *Server) previews(project string) []Record {
	result := []Record{}
	for _, p := range a.store.List("previews", "") {
		if p.ProjectID == project {
			result = append(result, p)
		}
	}
	return result
}

func (a *Server) previewSleepAfter(p Record) int {
	project, _ := a.store.Get(p.ProjectID)
	if project.SleepAfter > 0 {
		return project.SleepAfter
	}
	return 5
}

func (a *Server) previewForBranch(project Record, branch string) (Record, error) {
	var preview Record
	err := a.store.Tx(func(tx *store.Tx) error {
		records, err := tx.List("previews", "")
		if err != nil {
			return err
		}
		used := map[string]bool{}
		for _, p := range records {
			if p.ProjectID != project.ID {
				continue
			}
			if p.Branch == branch {
				preview = p
				return nil
			}
			used[p.HostSlug] = true
		}
		slug := previewSlug(branch)
		if used[slug] {
			base := slug
			slug = base + "-" + shortHash(branch)
			for n := 1; used[slug]; n++ {
				slug = base + "-" + shortHash(fmt.Sprintf("%s:%d", branch, n))
			}
		}
		now := time.Now().UTC()
		preview = Record{ID: randomID(), Kind: "previews", Owner: project.Owner, Parent: project.ID, ProjectID: project.ID, Name: project.Name + ":" + branch, Branch: branch, HostSlug: slug, Status: "queued", Created: now}
		if err := tx.Save(preview); err != nil {
			return err
		}
		expires := now.Add(30 * 24 * time.Hour).Unix()
		return tx.CreateEnvironment(store.Environment{
			ID: preview.ID, ProjectID: project.ID, WorkspaceID: project.Parent, Name: "preview/" + slug,
			Kind: "preview", RefKind: "branch", SourceRef: &branch, AutoDeploy: project.AutoDeploy,
			State: "enabled", CreatedAt: now.Unix(), ExpiresAt: &expires,
		})
	})
	return preview, err
}

func (a *Server) removePreview(p Record) error {
	state := a.projectSleepState(p.ID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var retired []Record
	if err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.DeletePreviewTarget(p.ProjectID, p.ID); err != nil {
			return err
		}
		for _, kind := range []string{"deployments", "releases"} {
			records, err := tx.List(kind, "")
			if err != nil {
				return err
			}
			for _, d := range records {
				if d.PreviewID == p.ID {
					if err := tx.Delete(d); err != nil {
						return err
					}
					retired = append(retired, d)
				}
			}
		}
		return tx.Delete(p)
	}); err != nil {
		return err
	}
	a.certMu.Lock()
	for _, c := range a.certificates("") {
		if c.PreviewID == p.ID {
			if cancel, ok := a.issuing.Load(c.ID); ok {
				if cancel, ok := cancel.(context.CancelFunc); ok {
					cancel()
				}
			}
			if _, err := a.store.DB.Exec("DELETE FROM certificates WHERE id=?", c.ID); err != nil {
				a.certMu.Unlock()
				return err
			}
			a.store.Notify(Record{ID: c.ID, Kind: "certificates", WorkspaceID: c.WorkspaceID})
		}
	}
	a.certMu.Unlock()
	for _, d := range retired {
		if d.Container != "" {
			command("", nil, "docker", "rm", "-f", d.Container)
		}
	}
	a.refresh()
	return nil
}

func (a *Server) activatePreview(job Record, revisions []string) error {
	state := a.projectSleepState(job.PreviewID)
	state.mu.Lock()
	defer state.mu.Unlock()
	var retired []Record
	err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.Get(job.PreviewID)
		if err != nil {
			return fmt.Errorf("preview no longer exists")
		}
		previous, _ := tx.Get(p.Active)
		changes := []Record{}
		now := time.Now().UTC()
		for _, id := range revisions {
			d, e := tx.Get(id)
			if e != nil || d.Status != "ready" || d.ReleaseID != job.ID || d.PreviewID != p.ID {
				return fmt.Errorf("preview container is not ready")
			}
			d.Status, d.Finished = "running", &now
			changes = append(changes, d)
		}
		p.Active, p.Sleeping, p.Status = job.ID, false, "running"
		current, err := tx.Get(job.ID)
		if err != nil {
			return err
		}
		p.Commit = current.Commit
		p.Addresses = nil
		current.Status, current.Finished = "running", &now
		changes = append(changes, p, current)
		if previous.ID != "" {
			previous.Status = "superseded"
			changes = append(changes, previous)
			for _, id := range previous.ContainerReleases {
				d, err := tx.Get(id)
				if err != nil {
					continue
				}
				d.Status = "superseded"
				changes = append(changes, d)
				retired = append(retired, d)
			}
		}
		for _, r := range changes {
			if err = tx.Save(r); err != nil {
				return err
			}
		}
		return activateProjectIntent(tx, current)
	})
	if err != nil {
		return err
	}
	a.publishActivity("", a.auditScope(scopeProject, job.ProjectID))
	a.projectActivity(job.PreviewID)
	a.refresh()
	for _, d := range retired {
		if d.Container != "" {
			command("", nil, "docker", "rm", "-f", d.Container)
		}
	}
	return nil
}
