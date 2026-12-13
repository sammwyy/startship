package server

import (
	"context"

	"github.com/sammwyy/startship/internal/server/accounts"
	"github.com/sammwyy/startship/internal/store"
)

type accountAdmin struct{ server *Server }

func (d accountAdmin) ListUsers(includeAdminDetails bool) ([]accounts.User, error) {
	a := d.server
	rows, err := a.store.DB.Query("SELECT id,username,must_change_password FROM users ORDER BY username COLLATE NOCASE")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []accounts.User{}
	for rows.Next() {
		var u accounts.User
		if rows.Scan(&u.ID, &u.Username, &u.MustChangePassword) == nil {
			if !includeAdminDetails {
				u.MustChangePassword = false
			}
			out = append(out, u)
		}
	}
	rows.Close()
	if includeAdminDetails {
		for i := range out {
			for _, v := range a.assignments("a.user_id=? AND a.scope='platform'", out[i].ID) {
				out[i].PlatformRoles = append(out[i].PlatformRoles, v.RoleID)
			}
		}
	}
	return out, nil
}

func (d accountAdmin) CreateUser(username, password string) (string, error) {
	id, err := d.server.insertUser(username, password, true, false)
	if err != nil && store.IsUniqueViolation(err) {
		return id, accounts.ErrUsernameTaken
	}
	return id, err
}

func (d accountAdmin) LookupUser(id string) (string, bool) {
	name := d.server.username(id)
	return name, name != "" && d.server.access(id).admin
}

func (d accountAdmin) RenameUser(id, username string) error {
	_, err := d.server.store.DB.Exec("UPDATE users SET username=? WHERE id=?", username, id)
	return err
}

func (d accountAdmin) ResetPassword(id, password string) error {
	return d.server.resetPassword(id, password)
}

func (d accountAdmin) DeleteUser(id string, platformAdmin bool, afterCommit func()) error {
	a := d.server
	a.store.Lock()
	defer a.store.Unlock()
	if platformAdmin && a.platformAdmins() <= 1 {
		return accounts.ErrLastPlatformAdmin
	}
	tx, err := a.store.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, q := range []string{"DELETE FROM sessions WHERE user_id=?", "DELETE FROM role_assignments WHERE user_id=?", "DELETE FROM permission_overrides WHERE subject_type='user' AND subject_id=?", "DELETE FROM users WHERE id=?"} {
		if _, err = tx.Exec(q, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	afterCommit()
	return nil
}

func (d accountAdmin) AuditUser(ctx context.Context, actor, action, target string, detail any) {
	d.server.audit(ctx, actor, action, target, scopePlatform, "", detail)
}

func (d accountAdmin) PublishAccount(id string) {
	d.server.publishAccount(id)
}
