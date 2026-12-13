package accounts

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/sammwyy/startship/internal/server/httpx"
)

var (
	ErrUsernameTaken     = errors.New("username is already in use")
	ErrLastPlatformAdmin = errors.New("the last Platform Admin cannot be deleted")
)

type User struct {
	ID                 string   `json:"id"`
	Username           string   `json:"username"`
	MustChangePassword bool     `json:"must_change_password,omitempty"`
	PlatformRoles      []string `json:"platform_roles,omitempty"`
}

type Actor struct {
	ID            string
	CanManage     bool
	PlatformAdmin bool
}

type Directory interface {
	ListUsers(includeAdminDetails bool) ([]User, error)
	CreateUser(username, password string) (string, error)
	LookupUser(id string) (username string, platformAdmin bool)
	RenameUser(id, username string) error
	ResetPassword(id, password string) error
	DeleteUser(id string, platformAdmin bool, afterCommit func()) error
}

type Events interface {
	AuditUser(ctx context.Context, actor, action, target string, detail any)
	PublishAccount(id string)
}

type Handler struct {
	directory Directory
	events    Events
}

func NewHandler(directory Directory, events Events) Handler {
	return Handler{directory: directory, events: events}
}

func (h Handler) Serve(w http.ResponseWriter, r *http.Request, path []string, actor Actor) {
	if r.Method == "GET" && len(path) == 0 {
		out, err := h.directory.ListUsers(actor.CanManage)
		if err != nil {
			httpx.Fail(w, 500, "users unavailable")
			return
		}
		httpx.Reply(w, 200, out)
		return
	}
	if !actor.CanManage {
		httpx.Forbidden(w)
		return
	}
	if r.Method == "POST" && len(path) == 0 {
		var v struct{ Username, Password string }
		if httpx.Decode(w, r, &v) != nil {
			httpx.Fail(w, 400, "invalid JSON")
			return
		}
		if len(v.Password) > 72 {
			httpx.Fail(w, 400, "password must be between 8 and 72 bytes")
			return
		}
		id, err := h.directory.CreateUser(v.Username, v.Password)
		if err != nil {
			status := 400
			if errors.Is(err, ErrUsernameTaken) {
				status = 409
			}
			httpx.Fail(w, status, err.Error())
			return
		}
		h.events.AuditUser(r.Context(), actor.ID, "user.create", strings.TrimSpace(v.Username), map[string]any{"user_id": id})
		httpx.Reply(w, 201, map[string]string{"id": id, "username": strings.TrimSpace(v.Username)})
		return
	}
	if len(path) != 1 {
		httpx.Fail(w, 404, "not found")
		return
	}
	target := path[0]
	name, targetAdmin := h.directory.LookupUser(target)
	if name == "" {
		httpx.Fail(w, 404, "user not found")
		return
	}
	if targetAdmin && !actor.PlatformAdmin {
		httpx.Fail(w, 403, "only a Platform Admin can change another Platform Admin")
		return
	}
	switch r.Method {
	case "PATCH":
		var v struct {
			Username *string `json:"username"`
			Password *string `json:"password"`
		}
		if httpx.Decode(w, r, &v) != nil || (v.Username == nil && v.Password == nil) {
			httpx.Fail(w, 400, "provide a username or password")
			return
		}
		changes := []string{}
		if v.Username != nil {
			next := strings.TrimSpace(*v.Username)
			if len(next) < 1 || len(next) > 100 {
				httpx.Fail(w, 400, "username must be between 1 and 100 bytes")
				return
			}
			if err := h.directory.RenameUser(target, next); err != nil {
				httpx.Fail(w, 409, ErrUsernameTaken.Error())
				return
			}
			changes = append(changes, "username")
			name = next
		}
		if v.Password != nil {
			if err := h.directory.ResetPassword(target, *v.Password); err != nil {
				httpx.Fail(w, 400, err.Error())
				return
			}
			changes = append(changes, "password")
		}
		h.events.AuditUser(r.Context(), actor.ID, "user.update", name, map[string]any{"user_id": target, "changed": changes})
		httpx.Reply(w, 200, map[string]string{"id": target, "username": name})
	case "DELETE":
		if target == actor.ID {
			httpx.Fail(w, 409, "you cannot delete your own account")
			return
		}
		err := h.directory.DeleteUser(target, targetAdmin, func() {
			h.events.AuditUser(r.Context(), actor.ID, "user.delete", name, map[string]any{"user_id": target})
			h.events.PublishAccount(target)
			httpx.Reply(w, 200, map[string]bool{"ok": true})
		})
		if err != nil {
			if errors.Is(err, ErrLastPlatformAdmin) {
				httpx.Fail(w, 409, ErrLastPlatformAdmin.Error())
			} else {
				httpx.Fail(w, 500, "delete failed")
			}
		}
	default:
		httpx.Fail(w, 405, "method not allowed")
	}
}
