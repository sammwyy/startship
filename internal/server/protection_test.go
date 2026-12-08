package server

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/router"
	"github.com/sammwyy/startship/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func TestProtectionAPIAndProjectAccess(t *testing.T) {
	t.Setenv("STARTSHIP_PROTECTION_DASHBOARD_URL", "https://dashboard.example")
	f := newRBACFixture(t)
	projectPath := "projects/" + f.project.ID
	envs := decodeBody[[]environmentRead](t, accountRequest(t, f.h, "GET", projectPath+"/environments", "", f.alice, 200).Body.Bytes())
	endpoint := projectPath + "/environments/" + envs[0].ID + "/protection"
	call := func(method, path, body string, cookie *http.Cookie, status int) string {
		return accountRequest(t, f.h, method, path, body, cookie, status).Body.String()
	}
	call("PUT", endpoint, `{"mode":"password"}`, f.alice, 400)
	call("PUT", endpoint, `{"mode":"off","public_paths":["/../*"]}`, f.alice, 400)
	result := call("PUT", endpoint, `{"version":"","mode":"password","password":"test-password","bypass_token":"test-bypass-token","public_paths":["/health"]}`, f.alice, 200)
	if strings.Contains(result, "test-password") || strings.Contains(result, "test-bypass-token") {
		t.Fatal("API returned a secret")
	}
	policy := decodeBody[protectionView](t, []byte(result))
	if !policy.PasswordConfigured || !policy.BypassTokenConfigured {
		t.Fatalf("wrong policy response: %+v", policy)
	}
	stored, err := store.ReadProtection(f.a.store.DB, f.project.ID, envs[0].ID)
	if err != nil || stored.BypassHash != digestToken("test-bypass-token") ||
		bcrypt.CompareHashAndPassword([]byte(stored.PasswordHash), []byte("test-password")) != nil {
		t.Fatal("secrets were not stored as expected")
	}
	call("PUT", endpoint, `{"mode":"off","version":""}`, f.alice, 409)
	call("PUT", endpoint, fmt.Sprintf(`{"mode":"off","version":%q,"bypass_token":""}`, policy.Version), f.alice, 200)
	preview := decodeBody[protectionView](t, []byte(call("PUT", projectPath+"/previews/protection", `{"mode":"login"}`, f.alice, 200)))
	if preview.Mode != "login" {
		t.Fatalf("preview mode: %q", preview.Mode)
	}
	r, _ := http.NewRequest("GET", "/", nil)
	r.AddCookie(f.alice)
	s := f.a.authenticate(r)
	scope := router.ProtectionScope{Project: f.project.ID, Environment: envs[0].ID}
	if !f.a.protectionAccess(scope, s.sessionID) || f.a.protectionAccess(router.ProtectionScope{Project: "missing"}, s.sessionID) {
		t.Fatal("session was not scoped to an accessible project")
	}
	if _, err := f.a.store.DB.Exec("DELETE FROM sessions WHERE id=?", s.sessionID); err != nil {
		t.Fatal(err)
	}
	if f.a.protectionAccess(scope, s.sessionID) {
		t.Fatal("revoked dashboard session remains authorized")
	}
}
