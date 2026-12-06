package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/backup"
	"github.com/sammwyy/startship/internal/store"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

func isUniqueViolation(err error) bool {
	var e *sqlite.Error
	return errors.As(err, &e) && (e.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE || e.Code() == sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY)
}

const backupCredentialPurpose = "backup_destination.s3"

type backupDestination struct {
	ID             string          `json:"id"`
	WorkspaceID    string          `json:"workspace_id"`
	Name           string          `json:"name"`
	Kind           string          `json:"kind"`
	Config         json.RawMessage `json:"config"`
	HasCredentials bool            `json:"has_credentials"`
	Enabled        bool            `json:"enabled"`
	VerifiedAt     *time.Time      `json:"verified_at"`
	LastError      string          `json:"last_error"`
	CreatedAt      time.Time       `json:"created_at"`
	OffHost        bool            `json:"off_host"`
	Backups        int             `json:"backups"`
	credentialID   string
}

type localDestinationConfig struct {
	Path string `json:"path"`
}

type destinationInput struct {
	Name        *string               `json:"name"`
	Kind        string                `json:"kind"`
	Config      json.RawMessage       `json:"config"`
	Credentials *backup.S3Credentials `json:"credentials"`
	Enabled     *bool                 `json:"enabled"`
}

func unixPtr(v sql.NullInt64) *time.Time {
	if !v.Valid {
		return nil
	}
	t := time.Unix(v.Int64, 0).UTC()
	return &t
}

const destinationColumns = `d.id,d.workspace_id,d.name,d.kind,d.config,coalesce(d.credential_id,''),d.enabled,d.verified_at,d.last_error,d.created_at,
	(SELECT count(*) FROM backup_runs r WHERE r.destination_id=d.id AND r.state!='failed')`

func scanDestination(row scanner) (backupDestination, error) {
	var d backupDestination
	var config string
	var verified sql.NullInt64
	var created int64
	err := row.Scan(&d.ID, &d.WorkspaceID, &d.Name, &d.Kind, &config, &d.credentialID, &d.Enabled, &verified, &d.LastError, &created, &d.Backups)
	d.Config, d.VerifiedAt, d.CreatedAt = json.RawMessage(config), unixPtr(verified), time.Unix(created, 0).UTC()
	d.HasCredentials, d.OffHost = d.credentialID != "", d.Kind != "local"
	return d, err
}

type scanner interface{ Scan(...any) error }

func (a *Server) backupDestinations(ws string) ([]backupDestination, error) {
	rows, err := a.store.DB.Query("SELECT "+destinationColumns+" FROM backup_destinations d WHERE d.workspace_id=? ORDER BY d.name", ws)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []backupDestination{}
	for rows.Next() {
		d, err := scanDestination(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (a *Server) backupDestination(ws, id string) (backupDestination, error) {
	return scanDestination(a.store.DB.QueryRow("SELECT "+destinationColumns+" FROM backup_destinations d WHERE d.id=? AND d.workspace_id=?", id, ws))
}

func backupEndpointPolicy() backup.EndpointPolicy {
	return backup.EndpointPolicy{AllowPrivate: os.Getenv("STARTSHIP_BACKUP_PRIVATE_ENDPOINTS") == "1"}
}

// backupLocalRoots are the directories local destinations may live under.
// Operators point STARTSHIP_BACKUP_LOCAL_ROOTS at mounts that survive the host.
func (a *Server) backupLocalRoots() []string {
	roots := []string{}
	for _, root := range filepath.SplitList(os.Getenv("STARTSHIP_BACKUP_LOCAL_ROOTS")) {
		if filepath.IsAbs(root) {
			roots = append(roots, filepath.Clean(root))
		}
	}
	if len(roots) == 0 {
		roots = append(roots, filepath.Join(a.data, "backups"))
	}
	return roots
}

func within(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func (a *Server) validLocalConfig(ws, id string, raw json.RawMessage) (json.RawMessage, error) {
	return a.validateLocalDestination(a.store.DB, ws, id, raw, true)
}

func (a *Server) validateLocalDestination(q domainQuery, ws, id string, raw json.RawMessage, prepare bool) (json.RawMessage, error) {
	var c localDestinationConfig
	if len(raw) > 0 && string(raw) != "null" {
		d := json.NewDecoder(strings.NewReader(string(raw)))
		d.DisallowUnknownFields()
		if err := d.Decode(&c); err != nil {
			return nil, errors.New("invalid local destination config")
		}
	}
	roots := a.backupLocalRoots()
	if c.Path == "" {
		c.Path = filepath.Join(roots[0], ws)
	}
	if !filepath.IsAbs(c.Path) || filepath.Clean(c.Path) != c.Path {
		return nil, errors.New("path must be an absolute, clean directory path")
	}
	allowed := false
	for _, root := range roots {
		allowed = allowed || within(root, c.Path) && c.Path != root
	}
	if !allowed {
		return nil, fmt.Errorf("path must be inside %s", strings.Join(roots, " or "))
	}
	// Another destination's directory would expose its backups through import.
	rows, err := q.Query("SELECT id,config FROM backup_destinations WHERE kind='local' AND id!=?", id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var other, config string
		var oc localDestinationConfig
		if rows.Scan(&other, &config) != nil {
			continue
		}
		if json.Unmarshal([]byte(config), &oc) == nil && (within(oc.Path, c.Path) || within(c.Path, oc.Path)) {
			return nil, errors.New("path overlaps another backup destination")
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !prepare {
		return json.Marshal(c)
	}
	if err := os.MkdirAll(c.Path, 0o750); err != nil {
		return nil, fmt.Errorf("create %s: %w", c.Path, err)
	}
	if resolved, err := filepath.EvalSymlinks(c.Path); err != nil || resolved != c.Path {
		return nil, errors.New("path must not be or contain a symlink")
	}
	return json.Marshal(c)
}

func validS3Config(raw json.RawMessage) (json.RawMessage, backup.S3Config, error) {
	var c backup.S3Config
	d := json.NewDecoder(strings.NewReader(string(raw)))
	d.DisallowUnknownFields()
	if len(raw) == 0 || d.Decode(&c) != nil {
		return nil, c, errors.New("invalid S3 destination config")
	}
	if _, err := c.Normalize(backupEndpointPolicy()); err != nil {
		return nil, c, err
	}
	b, err := json.Marshal(c)
	return b, c, err
}

// destinationStore opens a destination's object store; credentials never leave the daemon.
func (a *Server) destinationStore(d backupDestination) (backup.Store, string, error) {
	switch d.Kind {
	case "local":
		var c localDestinationConfig
		if err := json.Unmarshal(d.Config, &c); err != nil {
			return nil, "", err
		}
		return backup.Local{Dir: c.Path}, "", nil
	case "s3":
		var c backup.S3Config
		if err := json.Unmarshal(d.Config, &c); err != nil {
			return nil, "", err
		}
		var creds backup.S3Credentials
		if d.credentialID != "" {
			plain, err := a.openSecret(d.credentialID)
			if err != nil {
				return nil, "", errors.New("destination credentials are unavailable")
			}
			if err := json.Unmarshal([]byte(plain), &creds); err != nil {
				return nil, "", errors.New("destination credentials are unavailable")
			}
		}
		st, err := backup.NewS3(c, creds, backupEndpointPolicy())
		return st, c.Prefix, err
	}
	return nil, "", fmt.Errorf("destination kind %s is not supported yet", d.Kind)
}

func validCredentials(c *backup.S3Credentials) error {
	if c == nil || strings.TrimSpace(c.AccessKeyID) == "" || strings.TrimSpace(c.SecretAccessKey) == "" || len(c.AccessKeyID) > 256 || len(c.SecretAccessKey) > 1024 {
		return errors.New("access key and secret are required")
	}
	return nil
}

func validDestinationName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return "", errors.New("name must be 1-64 characters")
	}
	return name, nil
}

func (a *Server) backupsChanged(ws string) {
	a.store.Notify(Record{ID: ws, Kind: "backup_runs", WorkspaceID: ws})
}

func (a *Server) restoresChanged(ws string) {
	a.store.Notify(Record{ID: ws, Kind: "restore_runs", WorkspaceID: ws})
}

func (a *Server) createDestination(ws string, in destinationInput) (backupDestination, int, error) {
	if in.Name == nil {
		return backupDestination{}, 400, errors.New("name is required")
	}
	name, err := validDestinationName(*in.Name)
	if err != nil {
		return backupDestination{}, 400, err
	}
	id := randomID()
	var config json.RawMessage
	var s3 backup.S3Config
	switch in.Kind {
	case "local":
		if in.Credentials != nil {
			return backupDestination{}, 400, errors.New("local destinations take no credentials")
		}
		config, err = a.validLocalConfig(ws, id, in.Config)
	case "s3":
		config, s3, err = validS3Config(in.Config)
		if err == nil && !s3.IAM {
			err = validCredentials(in.Credentials)
		}
	case "sftp":
		err = errors.New("SFTP destinations are not available yet")
	default:
		err = errors.New("kind must be local or s3")
	}
	if err != nil {
		return backupDestination{}, 400, err
	}
	enabled := in.Enabled == nil || *in.Enabled
	err = a.store.Tx(func(tx *store.Tx) error {
		var credential any
		if in.Kind == "s3" && !s3.IAM {
			b, _ := json.Marshal(in.Credentials)
			cid, err := a.sealSecret(tx, ws, backupCredentialPurpose, string(b))
			if err != nil {
				return err
			}
			credential = cid
		}
		_, err := tx.Exec(`INSERT INTO backup_destinations(id,workspace_id,name,kind,config,credential_id,enabled,created_at)
			SELECT ?,id,?,?,?,?,?,? FROM records WHERE id=? AND kind='workspaces'`, id, name, in.Kind, string(config), credential, enabled, time.Now().Unix(), ws)
		return err
	})
	if isUniqueViolation(err) {
		return backupDestination{}, 409, errors.New("a destination with that name already exists")
	}
	if err != nil {
		return backupDestination{}, 500, err
	}
	d, err := a.backupDestination(ws, id)
	return d, 201, err
}

func (a *Server) updateDestination(d backupDestination, in destinationInput) (backupDestination, int, error) {
	if in.Kind != "" && in.Kind != d.Kind {
		return d, 400, errors.New("a destination's kind cannot change")
	}
	name := d.Name
	if in.Name != nil {
		var err error
		if name, err = validDestinationName(*in.Name); err != nil {
			return d, 400, err
		}
	}
	config := d.Config
	if len(in.Config) > 0 {
		var err error
		var s3 backup.S3Config
		if d.Kind == "local" {
			config, err = a.validLocalConfig(d.WorkspaceID, d.ID, in.Config)
		} else {
			config, s3, err = validS3Config(in.Config)
			if err == nil && !s3.IAM && d.credentialID == "" && in.Credentials == nil {
				err = errors.New("access key and secret are required")
			}
		}
		if err != nil {
			return d, 400, err
		}
		if d.Backups > 0 && !jsonEqual(config, d.Config) {
			return d, 409, errors.New("this destination holds backups; add a new destination instead of moving it")
		}
	}
	if in.Credentials != nil {
		if d.Kind != "s3" {
			return d, 400, errors.New("local destinations take no credentials")
		}
		if err := validCredentials(in.Credentials); err != nil {
			return d, 400, err
		}
	}
	enabled := d.Enabled
	if in.Enabled != nil {
		enabled = *in.Enabled
	}
	err := a.store.Tx(func(tx *store.Tx) error {
		credential := any(nil)
		if d.credentialID != "" {
			credential = d.credentialID
		}
		if in.Credentials != nil {
			b, _ := json.Marshal(in.Credentials)
			cid, err := a.sealSecret(tx, d.WorkspaceID, backupCredentialPurpose, string(b))
			if err != nil {
				return err
			}
			if d.credentialID != "" {
				if _, err := tx.Exec("UPDATE secret_versions SET revoked_at=? WHERE id=?", time.Now().Unix(), d.credentialID); err != nil {
					return err
				}
			}
			credential = cid
		}
		verified := "verified_at"
		if in.Credentials != nil || len(in.Config) > 0 {
			verified = "NULL"
		}
		_, err := tx.Exec("UPDATE backup_destinations SET name=?,config=?,credential_id=?,enabled=?,verified_at="+verified+" WHERE id=? AND workspace_id=?", name, string(config), credential, enabled, d.ID, d.WorkspaceID)
		return err
	})
	if isUniqueViolation(err) {
		return d, 409, errors.New("a destination with that name already exists")
	}
	if err != nil {
		return d, 500, err
	}
	d, err = a.backupDestination(d.WorkspaceID, d.ID)
	return d, 200, err
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && fmt.Sprint(x) == fmt.Sprint(y)
}

func (a *Server) deleteDestination(d backupDestination) (int, error) {
	var used int
	a.store.DB.QueryRow("SELECT (SELECT count(*) FROM backup_runs WHERE destination_id=?)+(SELECT count(*) FROM backup_policies WHERE destination_id=?)", d.ID, d.ID).Scan(&used)
	if used > 0 {
		return 409, errors.New("delete this destination's backups and move its policies first")
	}
	return 200, a.store.Tx(func(tx *store.Tx) error {
		if _, err := tx.Exec("DELETE FROM backup_destinations WHERE id=? AND workspace_id=?", d.ID, d.WorkspaceID); err != nil {
			return err
		}
		if d.credentialID != "" {
			_, err := tx.Exec("UPDATE secret_versions SET revoked_at=? WHERE id=?", time.Now().Unix(), d.credentialID)
			return err
		}
		return nil
	})
}

// testDestination writes, reads back and removes a probe object.
func (a *Server) testDestination(d backupDestination) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, prefix, err := a.destinationStore(d)
	if err != nil {
		return err
	}
	key := ".startship-probe/" + randomID()
	if prefix != "" {
		key = prefix + "/" + key
	}
	probe := "startship destination probe " + d.ID
	if _, err := st.Put(ctx, key, strings.NewReader(probe)); err != nil {
		return err
	}
	defer st.Delete(context.WithoutCancel(ctx), key)
	r, err := st.Get(ctx, key)
	if err != nil {
		return err
	}
	defer r.Close()
	b, err := io.ReadAll(io.LimitReader(r, int64(len(probe))+1))
	if err != nil {
		return err
	}
	if string(b) != probe {
		return errors.New("destination returned different data than was written")
	}
	return st.Delete(ctx, key)
}

func (a *Server) recordDestinationTest(d backupDestination, err error) {
	if err != nil {
		a.store.DB.Exec("UPDATE backup_destinations SET verified_at=NULL,last_error=? WHERE id=?", err.Error(), d.ID)
	} else {
		a.store.DB.Exec("UPDATE backup_destinations SET verified_at=?,last_error='' WHERE id=?", time.Now().Unix(), d.ID)
	}
	a.backupsChanged(d.WorkspaceID)
}

func (a *Server) destinationsAPI(w http.ResponseWriter, r *http.Request, ws Record, p []string, uid string, x *access) {
	perms := x.at(ws.ID, "")
	if len(p) == 4 {
		switch r.Method {
		case "GET":
			if !perms["backups.view"] {
				forbidden(w)
				return
			}
			list, err := a.backupDestinations(ws.ID)
			if err != nil {
				fail(w, 500, "backup storage unavailable")
				return
			}
			reply(w, 200, map[string]any{"destinations": list})
		case "POST":
			if !perms["backup_destinations.manage"] {
				forbidden(w)
				return
			}
			var in destinationInput
			if decode(w, r, &in) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			d, status, err := a.createDestination(ws.ID, in)
			if err != nil {
				fail(w, status, err.Error())
				return
			}
			a.audit(r.Context(), uid, "backup_destination.create", d.Name, scopeWorkspace, ws.ID, map[string]string{"id": d.ID, "kind": d.Kind})
			a.backupsChanged(ws.ID)
			reply(w, 201, d)
		default:
			fail(w, 405, "method not allowed")
		}
		return
	}
	d, err := a.backupDestination(ws.ID, p[4])
	if err != nil || !perms["backups.view"] {
		if err == nil {
			forbidden(w)
		} else {
			fail(w, 404, "not found")
		}
		return
	}
	if len(p) == 5 && r.Method == "GET" {
		reply(w, 200, d)
		return
	}
	if !perms["backup_destinations.manage"] {
		forbidden(w)
		return
	}
	switch {
	case len(p) == 5 && r.Method == "PATCH":
		var in destinationInput
		if decode(w, r, &in) != nil {
			fail(w, 400, "invalid JSON")
			return
		}
		next, status, err := a.updateDestination(d, in)
		if err != nil {
			fail(w, status, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup_destination.update", next.Name, scopeWorkspace, ws.ID, map[string]any{"id": d.ID, "enabled": next.Enabled, "credentials_rotated": in.Credentials != nil})
		a.backupsChanged(ws.ID)
		reply(w, 200, next)
	case len(p) == 5 && r.Method == "DELETE":
		if status, err := a.deleteDestination(d); err != nil {
			fail(w, status, err.Error())
			return
		}
		a.audit(r.Context(), uid, "backup_destination.delete", d.Name, scopeWorkspace, ws.ID, map[string]string{"id": d.ID})
		a.backupsChanged(ws.ID)
		reply(w, 200, map[string]bool{"ok": true})
	case len(p) == 6 && p[5] == "test" && r.Method == "POST":
		a.audit(r.Context(), uid, "backup_destination.test", d.Name, scopeWorkspace, ws.ID, map[string]string{"id": d.ID})
		go func() { a.recordDestinationTest(d, a.testDestination(d)) }()
		reply(w, 202, map[string]string{"id": d.ID})
	default:
		fail(w, 405, "method not allowed")
	}
}
