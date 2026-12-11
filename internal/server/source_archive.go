package server

import (
	"archive/tar"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

func projectSourceBody(w http.ResponseWriter, r *http.Request) ([]byte, *multipart.Reader, error) {
	r.Body = http.MaxBytesReader(w, r.Body, maxFileTransfer+2*mutationBodyLimit)
	m, err := r.MultipartReader()
	if err != nil {
		return nil, nil, err
	}
	part, err := m.NextPart()
	if err != nil || part.FormName() != "project" {
		return nil, nil, errors.New("project JSON must precede the ZIP file")
	}
	b, err := io.ReadAll(io.LimitReader(part, mutationBodyLimit+1))
	if len(b) > mutationBodyLimit {
		return nil, nil, errors.New("project JSON exceeds the size limit")
	}
	return b, m, err
}

func (a *Server) stageProjectSource(w http.ResponseWriter, r *http.Request, x *access, path []string) ([]byte, string, string, bool) {
	if len(path) != 0 {
		p, err := a.store.Get(path[0])
		if err != nil || p.Kind != "projects" || !x.visible(p) {
			fail(w, 404, "not found")
			return nil, "", "", false
		}
		if !x.canUpdate(p, map[string]json.RawMessage{"source_archive": nil}) {
			forbidden(w)
			return nil, "", "", false
		}
	}
	clearDeadline := bodyReadDeadline(w, 2*time.Minute)
	body, archive, err := projectSourceBody(w, r)
	var in struct {
		WorkspaceID string `json:"workspace_id"`
	}
	if err != nil || json.Unmarshal(body, &in) != nil {
		fail(w, 400, "invalid JSON")
		return nil, "", "", false
	}
	if len(path) == 0 {
		ws, err := a.store.Get(in.WorkspaceID)
		if err != nil || ws.Kind != "workspaces" || !x.visible(ws) {
			fail(w, 400, "invalid parent")
			return nil, "", "", false
		}
		if !x.can(ws, "projects.create") {
			forbidden(w)
			return nil, "", "", false
		}
	}
	id, name, err := a.saveSourceArchive(archive, r.Body)
	if err != nil {
		fail(w, 400, err.Error())
		return nil, "", "", false
	}
	clearDeadline()
	return body, id, name, true
}

func (a *Server) sourceArchivePath(id string) string {
	return filepath.Join(a.data, "source-archives", id+".tar")
}

func (a *Server) saveSourceArchive(m *multipart.Reader, body io.Reader) (id, name string, err error) {
	part, err := m.NextPart()
	if err != nil || part.FormName() != "archive" {
		return "", "", errors.New("a ZIP file is required")
	}
	name = part.FileName()
	if !strings.HasSuffix(strings.ToLower(name), ".zip") || len(name) > 255 || strings.ContainsAny(name, "\\\x00\r\n") {
		return "", "", errors.New("choose a ZIP file")
	}
	in, err := os.CreateTemp(a.data, ".source-zip-*")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(in.Name())
	defer in.Close()
	n, err := io.Copy(in, io.LimitReader(part, maxFileTransfer+1))
	if n > maxFileTransfer {
		return "", "", errArchiveLimit
	}
	if err != nil {
		return "", "", err
	}
	if _, err := m.NextPart(); err != io.EOF {
		return "", "", errors.New("only one ZIP file is allowed")
	}
	if _, err := io.Copy(io.Discard, body); err != nil {
		return "", "", err
	}
	id = randomID()
	target := a.sourceArchivePath(id)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return "", "", err
	}
	out, err := os.CreateTemp(filepath.Dir(target), ".source-*")
	if err != nil {
		return "", "", err
	}
	defer os.Remove(out.Name())
	if err := normalizeFileArchive(in, name, out, func(n string) error {
		for _, part := range strings.Split(n, "/") {
			if strings.EqualFold(part, ".git") {
				return errors.New("ZIP files cannot contain Git metadata")
			}
		}
		return nil
	}); err != nil {
		out.Close()
		return "", "", fmt.Errorf("invalid project ZIP: %w", err)
	}
	if err := out.Close(); err != nil {
		return "", "", err
	}
	if err := os.Rename(out.Name(), target); err != nil {
		return "", "", err
	}
	return id, name, nil
}

func (a *Server) unpackSourceArchive(id, dir string) error {
	in, err := os.Open(a.sourceArchivePath(id))
	if err != nil {
		return errors.New("project ZIP is unavailable; upload it again")
	}
	defer in.Close()
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	t := tar.NewReader(in)
	for {
		h, err := t.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			if err := root.MkdirAll(h.Name, 0755); err != nil {
				return err
			}
			continue
		}
		if !regularFile(h) {
			return errors.New("unsupported project ZIP entry")
		}
		if err := root.MkdirAll(path.Dir(h.Name), 0755); err != nil {
			return err
		}
		out, err := root.OpenFile(h.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644|os.FileMode(h.Mode)&0111)
		if err != nil {
			return err
		}
		_, err = io.Copy(out, t)
		if err := errors.Join(err, out.Close()); err != nil {
			return err
		}
	}
}
