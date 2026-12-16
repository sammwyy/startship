package cli

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestTOTPLoginPrompt(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/login":
			http.SetCookie(w, &http.Cookie{Name: "startship_session", Value: "pending"})
			http.SetCookie(w, &http.Cookie{Name: "startship_refresh", Value: "pending-refresh"})
			w.Write([]byte(`{"id":"user","totp":"verify"}`))
		case "/api/totp/verify":
			var input map[string]string
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil || input["code"] != "012345" {
				t.Error("verification must send the entered code, including its leading zero")
			}
			if c, err := r.Cookie("startship_refresh"); err != nil || c.Value != "pending-refresh" {
				t.Error("verification must support the pending refresh credential")
			}
			http.SetCookie(w, &http.Cookie{Name: "startship_session", Value: "verified"})
			w.Write([]byte(`{"enabled":true}`))
		case "/api/me":
			if c, err := r.Cookie("startship_session"); err != nil || c.Value != "verified" {
				t.Error("must complete verification before requesting the account")
			}
			w.Write([]byte(`{"username":"fixture"}`))
		default:
			t.Errorf("unexpected request: %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{
		config: config{Server: s.URL}, path: filepath.Join(t.TempDir(), "config.json"),
		in: bufio.NewReader(strings.NewReader("fixture\nfixture-password\n012345\n")), out: &out, client: s.Client(),
	}
	if err := c.run([]string{"login"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Authenticator code") || strings.Contains(out.String(), "012345") {
		t.Fatal("expected a code prompt without echoing the entered value")
	}
}
