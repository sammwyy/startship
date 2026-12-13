package server

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fakeGitLookup(a *Server, addrs ...string) *int {
	calls := 0
	a.lookupNetIP = func(context.Context, string) ([]netip.Addr, error) {
		calls++
		out := make([]netip.Addr, len(addrs))
		for i, s := range addrs {
			out[i] = netip.MustParseAddr(s)
		}
		return out, nil
	}
	return &calls
}

func TestGitSourceConnectionPinsValidatedAddresses(t *testing.T) {
	t.Setenv("GIT_SSH_COMMAND", "")
	a := testServer(t)
	calls := fakeGitLookup(a, "203.0.113.7", "::ffff:198.51.100.8", "2001:db8::7")
	cases := []struct {
		raw    string
		config []string
		env    []string
	}{
		{"https://git.example.com/org/repo.git", []string{"http.followRedirects=false", "http.curloptResolve=git.example.com:443:203.0.113.7,198.51.100.8,[2001:db8::7]"}, nil},
		{"http://git.example.com:8080/org/repo.git", []string{"http.followRedirects=false", "http.curloptResolve=git.example.com:8080:203.0.113.7,198.51.100.8,[2001:db8::7]"}, nil},
		{"ssh://git@git.example.com/org/repo.git", nil, []string{"GIT_SSH_COMMAND=ssh -o HostName=203.0.113.7 -o HostKeyAlias='git.example.com'"}},
		{"ssh://git@git.example.com:2222/org/repo.git", nil, []string{"GIT_SSH_COMMAND=ssh -o HostName=203.0.113.7 -o HostKeyAlias='[git.example.com]:2222'"}},
	}
	for _, tc := range cases {
		conn, err := a.gitSourceConnection(tc.raw)
		if err != nil {
			t.Fatalf("%s: %v", tc.raw, err)
		}
		var config []string
		for _, e := range conn.config {
			config = append(config, e.key+"="+e.value)
		}
		if !slices.Equal(config, tc.config) || !slices.Equal(conn.env, tc.env) {
			t.Fatalf("%s: config=%q env=%q, want config=%q env=%q", tc.raw, config, conn.env, tc.config, tc.env)
		}
	}
	if *calls != len(cases) {
		t.Fatalf("expected one DNS lookup per connection, got %d", *calls)
	}

	*calls = 0
	conn, err := a.gitSourceConnection("https://203.0.113.9/org/repo.git")
	if err != nil || *calls != 0 || len(conn.config) != 1 || conn.config[0] != (gitConfigEntry{"http.followRedirects", "false"}) {
		t.Fatalf("IP literal: conn=%+v err=%v lookups=%d", conn, err, *calls)
	}
}

func TestGitSourceConnectionRejectsBlockedOrMissingAddresses(t *testing.T) {
	a := testServer(t)
	fakeGitLookup(a, "203.0.113.7", "10.0.0.5")
	if _, err := a.gitSourceConnection("https://git.example.com/org/repo.git"); err == nil {
		t.Fatal("expected a host with any private address to be rejected")
	}
	fakeGitLookup(a)
	if _, err := a.gitSourceConnection("https://git.example.com/org/repo.git"); err == nil {
		t.Fatal("expected a host without addresses to be rejected")
	}
	const translatedRange = "64:ff9b::1"
	fakeGitLookup(a, translatedRange)
	for _, source := range []string{"https://git.example.com/org/repo.git", "https://[" + translatedRange + "]/org/repo.git"} {
		if _, err := a.gitSourceConnection(source); err == nil {
			t.Fatalf("expected reserved translation range to be rejected for %s", source)
		}
	}
}

func TestGitSourceConnectionKeepsPermissivePolicyUnpinned(t *testing.T) {
	a := testServer(t)
	if err := a.savePlatformPolicies(PlatformPolicies{GitSource: GitSourcePolicy{AllowLocal: true, AllowPrivateNetwork: true}}); err != nil {
		t.Fatal(err)
	}
	calls := fakeGitLookup(a, "10.0.0.5")
	for _, raw := range []string{"https://git.internal/org/repo.git", "https://10.0.0.5/org/repo.git", "file:///srv/repos/app.git"} {
		conn, err := a.gitSourceConnection(raw)
		if err != nil || len(conn.config) != 0 || len(conn.env) != 0 {
			t.Fatalf("%s: conn=%+v err=%v", raw, conn, err)
		}
	}
	if *calls != 0 {
		t.Fatalf("permissive policy should not resolve hosts, got %d lookups", *calls)
	}
}

// A rebinding resolver answers the policy check with a public address and any
// later lookup with a metadata address; the clone must use the first answer.
func TestCloneConnectsOnlyToValidatedAddress(t *testing.T) {
	bin, logFile := t.TempDir(), filepath.Join(t.TempDir(), "git-args")
	stub := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$STARTSHIP_GIT_STUB_LOG\"\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("STARTSHIP_GIT_STUB_LOG", logFile)

	a := testServer(t)
	calls := 0
	a.lookupNetIP = func(context.Context, string) ([]netip.Addr, error) {
		calls++
		if calls == 1 {
			return []netip.Addr{netip.MustParseAddr("203.0.113.7")}, nil
		}
		return []netip.Addr{netip.MustParseAddr("169.254.169.254")}, nil
	}
	app := Record{GitURL: "https://rebind.example.com/org/repo.git", Branch: "main"}
	if err := a.clone(app, filepath.Join(t.TempDir(), "checkout"), nil); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(logFile)
	if err != nil {
		t.Fatal(err)
	}
	args := strings.Split(strings.TrimSpace(string(raw)), "\n")
	for _, want := range []string{"http.followRedirects=false", "http.curloptResolve=rebind.example.com:443:203.0.113.7", "protocol.file.allow=never"} {
		if i := slices.Index(args, want); i < 1 || args[i-1] != "-c" {
			t.Fatalf("git args %q missing -c %s", args, want)
		}
	}
	if calls != 1 {
		t.Fatalf("expected exactly one DNS lookup, got %d", calls)
	}
}

func TestGitHonorsPinnedConnection(t *testing.T) {
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git not installed")
	}
	execPath, err := exec.Command(gitBin, "--exec-path").Output()
	if err != nil {
		t.Skip("git exec path unavailable")
	}
	backend := filepath.Join(strings.TrimSpace(string(execPath)), "git-http-backend")
	if _, err := os.Stat(backend); err != nil {
		t.Skip("git-http-backend not installed")
	}
	for _, k := range []string{"http_proxy", "https_proxy", "HTTP_PROXY", "HTTPS_PROXY", "all_proxy", "ALL_PROXY"} {
		t.Setenv(k, "")
	}
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	git := func(args ...string) error {
		out, err := exec.Command(gitBin, args...).CombinedOutput()
		if err != nil {
			t.Logf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return err
	}

	root, work := t.TempDir(), t.TempDir()
	if git("init", "-q", "--bare", "-b", "main", filepath.Join(root, "repo.git")) != nil ||
		git("init", "-q", "-b", "main", work) != nil ||
		git("-C", work, "-c", "user.name=t", "-c", "user.email=t@example.test", "commit", "-q", "--allow-empty", "-m", "init") != nil ||
		git("-C", work, "push", "-q", filepath.Join(root, "repo.git"), "main") != nil {
		t.Fatal("prepare repository")
	}
	srv := httptest.NewServer(&cgi.Handler{Path: backend, Env: []string{"GIT_PROJECT_ROOT=" + root, "GIT_HTTP_EXPORT_ALL=1"}})
	defer srv.Close()
	port := srv.Listener.Addr().(*net.TCPAddr).Port

	// The unresolvable .test name only succeeds through the pinned address.
	pinned, _ := url.Parse(fmt.Sprintf("http://git.startship.test:%d/repo.git", port))
	conn := pinnedGitConnection(pinned, []netip.Addr{netip.MustParseAddr("127.0.0.1")})
	if git(append(conn.args(), "clone", "-q", "--", pinned.String(), filepath.Join(t.TempDir(), "pinned"))...) != nil {
		t.Fatal("expected clone through pinned address to succeed")
	}

	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+r.URL.RequestURI(), http.StatusFound)
	}))
	defer redirect.Close()
	redirected, _ := url.Parse(redirect.URL + "/repo.git")
	if git("clone", "-q", "--", redirected.String(), filepath.Join(t.TempDir(), "default")) != nil {
		t.Fatal("control: expected git to follow the redirect by default")
	}
	conn = pinnedGitConnection(redirected, nil)
	if git(append(conn.args(), "clone", "-q", "--", redirected.String(), filepath.Join(t.TempDir(), "redirected"))...) == nil {
		t.Fatal("expected redirected clone to be rejected")
	}
}
