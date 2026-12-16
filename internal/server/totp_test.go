package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pquerna/otp/totp"
)

func TestTOTPEnforcementAndLogin(t *testing.T) {
	a := testServer(t)
	if _, err := a.createUser("admin", "fixture-password"); err != nil {
		t.Fatal(err)
	}
	h := a.api()
	call := func(method, path, body string, c *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		return accountRequest(t, h, method, path, body, c, status)
	}
	login := func(want string) []*http.Cookie {
		t.Helper()
		w := call("POST", "login", `{"username":"admin","password":"fixture-password"}`, nil, 200)
		var data struct{ TOTP string }
		if json.Unmarshal(w.Body.Bytes(), &data) != nil || data.TOTP != want {
			t.Fatalf("login TOTP state = %q, want %q", data.TOTP, want)
		}
		return w.Result().Cookies()
	}
	old := login("")
	_, token := mintToken(t, h, old[0], `{"name":"fixture","all_workspaces":true,"api":true,"mcp":true}`)
	bearerCall(t, h, "GET", "me", "", token, 200)

	srv := httptest.NewServer(h)
	defer srv.Close()
	dial := func(cookie *http.Cookie) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live",
			&websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {cookie.String()}, "Origin": {srv.URL}}})
	}
	live, _, err := dial(old[0])
	if err != nil {
		t.Fatal("initial live session unavailable", err)
	}
	defer live.CloseNow()

	call("PUT", "system/policies", `{"security":{"require_totp":true}}`, old[0], 200)
	call("GET", "me", "", old[0], 403)
	call("POST", "me/tokens", `{"name":"second"}`, old[0], 403)
	call("POST", "refresh", "", old[1], 403)
	call("GET", "deployment-protection-login", "", old[0], 403)
	bearerCall(t, h, "POST", "mcp", `{}`, token, 403)
	if conn, res, err := dial(old[0]); err == nil || res == nil || res.StatusCode != 403 {
		if conn != nil {
			conn.CloseNow()
		}
		t.Fatal("pending session was not denied at the websocket handshake")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		_, _, err := live.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) != 4408 {
				t.Fatalf("open websocket did not close for reauthentication: %v", err)
			}
			break
		}
	}
	newSession := login("enroll")
	call("POST", "totp/confirm", `{"code":"123456"}`, newSession[0], 409)
	enrollment := call("POST", "totp/enroll", `{"password":"fixture-password"}`, old[1], 200)
	var data struct{ Secret, URI string }
	if json.Unmarshal(enrollment.Body.Bytes(), &data) != nil || data.Secret == "" || !strings.HasPrefix(data.URI, "otpauth://totp/") {
		t.Fatal("invalid enrollment payload")
	}
	body := func(at time.Time) string {
		t.Helper()
		code, err := totp.GenerateCode(data.Secret, at)
		if err != nil {
			t.Fatal("could not generate a fixture code")
		}
		b, _ := json.Marshal(map[string]string{"code": code, "password": "fixture-password"})
		return string(b)
	}
	now := time.Now()
	code := body(now)
	confirmed := call("POST", "totp/confirm", code, old[0], 200).Result().Cookies()
	call("GET", "me", "", old[0], 401)
	call("POST", "refresh", "", old[1], 401)
	call("GET", "me", "", confirmed[0], 200)
	call("POST", "totp/disable", code, confirmed[0], 403)
	call("PUT", "system/policies", `{"security":{"require_totp":false}}`, confirmed[0], 200)
	bearerCall(t, h, "GET", "me", "", token, 403)

	pending := login("verify")
	call("GET", "workspaces", "", pending[0], 403)
	call("POST", "totp/verify", code, pending[0], 400)
	verified := call("POST", "totp/verify", body(now.Add(30*time.Second)), pending[1], 200).Result().Cookies()
	call("GET", "me", "", verified[0], 200)
	call("POST", "refresh", "", pending[1], 401)
	call("POST", "refresh", "", verified[1], 200)
	call("POST", "logout", "", login("verify")[0], 200)
}
