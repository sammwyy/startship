package github

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestInstallationTokenScopesRepository(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	privateKey := string(pem.EncodeToMemory(&pem.Block{
		Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key),
	}))
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/20/access_tokens" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
		}
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ey") ||
			r.Header.Get("Accept") != "application/vnd.github+json" ||
			r.Header.Get("X-GitHub-Api-Version") != "2022-11-28" {
			t.Error("missing GitHub API headers")
		}
		var body struct {
			RepositoryIDs []int64 `json:"repository_ids"`
			Permissions   map[string]string
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil ||
			!reflect.DeepEqual(body.RepositoryIDs, []int64{30}) ||
			!reflect.DeepEqual(body.Permissions, map[string]string{"contents": "read"}) {
			t.Errorf("unexpected token scope: %+v (%v)", body, err)
		}
		io.WriteString(w, `{"token":"fixture-token"}`)
	}))
	defer s.Close()

	client := NewClient(s.URL, NewHTTPClient())
	if token, err := client.InstallationToken(t.Context(), 10, privateKey, 20, 30); err != nil || token != "fixture-token" {
		t.Fatalf("installation token: %q, %v", token, err)
	}
}

func TestRequestDoesNotFollowRedirects(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			t.Errorf("followed redirect to %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		http.Redirect(w, r, "/unexpected", http.StatusFound)
	}))
	defer s.Close()

	var output any
	var response ResponseError
	err := NewClient(s.URL, NewHTTPClient()).Request(t.Context(), http.MethodGet, "/", "fixture-token", nil, &output)
	if !errors.As(err, &response) || response.Status != http.StatusFound {
		t.Fatalf("expected redirect status error, got %v", err)
	}
}
