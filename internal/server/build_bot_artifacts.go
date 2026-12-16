package server

import (
	"archive/tar"
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sammwyy/startship/internal/store"
)

const maxBuildBotArtifacts = 1000
const maxBuildBotArtifactBytes = 2 << 30
const buildBotChecksum = "checksum"
const buildBotChecksumCSV = "checksum.csv"

type buildBotPublication struct {
	stage string
	files map[string]store.BuildBotArtifact
	bytes int64
}

func (b *buildBotPublication) collect(r io.Reader, patterns []string, preserve bool) error {
	archive := tar.NewReader(r)
	for {
		h, err := archive.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		name := strings.TrimPrefix(h.Name, "./")
		if h.Typeflag != tar.TypeReg || strings.HasPrefix(name, ".git/") || !webhookMatches(patterns, name) {
			continue
		}
		if !buildBotPath(name) {
			return fmt.Errorf("unsafe artifact path %q", name)
		}
		if !preserve {
			name = path.Base(name)
		}
		if root, _, _ := strings.Cut(name, "/"); root == buildBotChecksum || root == buildBotChecksumCSV {
			return fmt.Errorf("artifact name %q is reserved", name)
		}
		if err := b.add(name, h.Size, archive); err != nil {
			return err
		}
	}
}

func (b *buildBotPublication) add(name string, size int64, r io.Reader) error {
	if _, exists := b.files[name]; exists {
		return fmt.Errorf("duplicate artifact %q; use distinct output names", name)
	}
	if size < 0 || size > maxBuildBotArtifactBytes-b.bytes || len(b.files) >= maxBuildBotArtifacts {
		return fmt.Errorf("artifact publication exceeds the file or byte limit")
	}
	dest := filepath.Join(b.stage, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(dest, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	sha, md := sha256.New(), md5.New()
	n, err := io.CopyN(io.MultiWriter(f, sha, md), r, size)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	b.files[name] = store.BuildBotArtifact{Path: name, Bytes: n, SHA256: fmt.Sprintf("%x", sha.Sum(nil)), MD5: fmt.Sprintf("%x", md.Sum(nil))}
	b.bytes += n
	return nil
}

func (b *buildBotPublication) manifest() []store.BuildBotArtifact {
	out := make([]store.BuildBotArtifact, 0, len(b.files))
	for _, artifact := range b.files {
		out = append(out, artifact)
	}
	slices.SortFunc(out, func(a, b store.BuildBotArtifact) int { return strings.Compare(a.Path, b.Path) })
	return out
}

func (b *buildBotPublication) addChecksums(c *store.BuildBotConfig) error {
	files := b.manifest()
	if len(files) == 0 {
		return nil
	}
	if c.SHA256Summary {
		var checksum strings.Builder
		for _, artifact := range files {
			fmt.Fprintf(&checksum, "%s  %s\n", artifact.SHA256, artifact.Path)
		}
		if err := b.add(buildBotChecksum, int64(checksum.Len()), strings.NewReader(checksum.String())); err != nil {
			return err
		}
	}
	if c.MD5Summary {
		var buf bytes.Buffer
		rows := [][]string{{"path", "sha256", "md5"}}
		for _, artifact := range files {
			rows = append(rows, []string{artifact.Path, artifact.SHA256, artifact.MD5})
		}
		if err := csv.NewWriter(&buf).WriteAll(rows); err != nil {
			return err
		}
		return b.add(buildBotChecksumCSV, int64(buf.Len()), &buf)
	}
	return nil
}

func (a *Server) buildBotRoot(workspace, project string) string {
	return filepath.Join(a.data, "artifacts", workspace, project)
}

func (a *Server) serveBuildBotArtifacts(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		fail(w, 405, "method not allowed")
		return
	}
	parts := strings.SplitN(strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/artifacts/"), "/"), "/", 4)
	if len(parts) < 2 || !buildBotSegment.MatchString(parts[0]) || !buildBotSegment.MatchString(parts[1]) {
		fail(w, 404, "artifact not found")
		return
	}
	if workspace, err := a.store.Get(parts[0]); err != nil || workspace.Kind != "workspaces" {
		fail(w, 404, "artifact not found")
		return
	}
	project, err := a.getBuildBot(parts[0], parts[1])
	if err != nil {
		fail(w, 404, "artifact not found")
		return
	}
	if !project.BuildBot.Public {
		s := a.authenticate(r)
		if s.totp != "" {
			failTOTP(w, s.totp)
			return
		}
		if s.userID == "" {
			w.Header().Set("WWW-Authenticate", `Bearer realm="startship"`)
			fail(w, 401, "authentication required")
			return
		}
		var pending bool
		if (!s.local && (a.store.DB.QueryRow("SELECT must_change_password FROM users WHERE id=?", s.userID).Scan(&pending) != nil || pending)) ||
			(s.token != nil && !s.token.api) || !a.accessFor(s).at(parts[0], "")["project.view"] {
			forbidden(w)
			return
		}
	}
	versions, err := a.buildBotVersions(project)
	if err != nil {
		fail(w, 500, "artifacts unavailable")
		return
	}
	if len(parts) == 2 {
		reply(w, 200, versions)
		return
	}
	for _, version := range versions {
		if version.Version != parts[2] {
			continue
		}
		if len(parts) == 3 {
			reply(w, 200, version)
			return
		}
		for _, file := range version.Artifacts {
			if file.Path != parts[3] {
				continue
			}
			root, err := os.OpenRoot(a.buildBotRoot(project.WorkspaceID, project.ID))
			if err != nil {
				break
			}
			defer root.Close()
			f, err := root.Open(filepath.Join(version.Version, filepath.FromSlash(file.Path)))
			if err != nil {
				break
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil || !info.Mode().IsRegular() {
				break
			}
			w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", path.Base(file.Path)))
			w.Header().Set("Content-Type", "application/octet-stream")
			http.ServeContent(w, r, path.Base(file.Path), info.ModTime(), f)
			return
		}
		break
	}
	fail(w, 404, "artifact not found")
}

func (a *Server) buildBotVersions(project Record) ([]store.BuildBotResult, error) {
	runs, err := a.store.BuildBotRecords(buildBotRunKind, project.ID)
	if err != nil {
		return nil, err
	}
	out := []store.BuildBotResult{}
	seen := map[string]bool{}
	for _, run := range runs {
		result := run.BuildResult
		if result == nil || len(result.Artifacts) == 0 || seen[result.Version] {
			continue
		}
		seen[result.Version] = true
		out = append(out, store.BuildBotResult{Version: result.Version, Artifacts: result.Artifacts})
	}
	return out, nil
}
