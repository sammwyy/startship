package accounts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

type deletionDirectory struct {
	Directory
	err   error
	calls *[]string
}

func (d deletionDirectory) LookupUser(string) (string, bool) {
	return "target", true
}

func (d deletionDirectory) DeleteUser(id string, admin bool, afterCommit func()) error {
	*d.calls = append(*d.calls, "delete:"+id)
	if d.err != nil {
		return d.err
	}
	afterCommit()
	return nil
}

type deletionEvents struct{ calls *[]string }

func (e deletionEvents) AuditUser(_ context.Context, actor, action, target string, _ any) {
	*e.calls = append(*e.calls, actor+":"+action+":"+target)
}

func (e deletionEvents) PublishAccount(id string) {
	*e.calls = append(*e.calls, "publish:"+id)
}

func TestDeleteUser(t *testing.T) {
	admin := Actor{ID: "admin", CanManage: true, PlatformAdmin: true}
	for _, tt := range []struct {
		name  string
		actor Actor
		err   error
		code  int
		calls []string
	}{
		{name: "delegated manager cannot delete an admin", actor: Actor{ID: "manager", CanManage: true}, code: http.StatusForbidden},
		{name: "admin cannot delete self", actor: Actor{ID: "id", CanManage: true, PlatformAdmin: true}, code: http.StatusConflict},
		{name: "last admin cannot be deleted", actor: admin, err: ErrLastPlatformAdmin, code: http.StatusConflict, calls: []string{"delete:id"}},
		{name: "audit and publish after successful deletion", actor: admin, code: http.StatusOK, calls: []string{"delete:id", "admin:user.delete:target", "publish:id"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var calls []string
			h := NewHandler(deletionDirectory{err: tt.err, calls: &calls}, deletionEvents{calls: &calls})
			w := httptest.NewRecorder()
			h.Serve(w, httptest.NewRequest(http.MethodDelete, "/api/users/id", nil), []string{"id"}, tt.actor)
			if w.Code != tt.code || !reflect.DeepEqual(calls, tt.calls) {
				t.Fatalf("got status %d and calls %v, want %d and %v", w.Code, calls, tt.code, tt.calls)
			}
		})
	}
}
