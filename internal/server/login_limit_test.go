package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func TestLoginFailuresAndAccountLimit(t *testing.T) {
	a := testServer(t)
	if _, err := a.createUser("alice", "password123"); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	a.loginLimits.now = func() time.Time { return now }
	h := a.api()
	login := func(name, peer string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]string{"username": name, "password": "wrong-password"})
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(string(body)))
		r.RemoteAddr = peer
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	for i := 0; i <= loginAccountAttempts; i++ {
		known := login(" alice ", "192.0.2.1:54321")
		unknown := login("unknown", "192.0.2.2:54321")
		want := http.StatusUnauthorized
		if i == loginAccountAttempts {
			want = http.StatusTooManyRequests
			if retry := known.Header().Get("Retry-After"); retry != "295" {
				t.Errorf("Retry-After = %q, want 295 seconds", retry)
			}
		}
		if known.Code != want || unknown.Code != want || known.Body.String() != unknown.Body.String() ||
			known.Header().Get("Retry-After") != unknown.Header().Get("Retry-After") ||
			len(known.Result().Cookies()) != 0 || len(unknown.Result().Cookies()) != 0 {
			t.Fatalf("attempt %d: known = %d %s, unknown = %d %s; want uniform %d", i, known.Code, known.Body, unknown.Code, unknown.Body, want)
		}
		now = now.Add(time.Second)
	}
	if w := login("alice", "192.0.2.3:54321"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("changing peer bypassed account limit: %d", w.Code)
	}
	now = time.Unix(100, 0).Add(loginAccountWindow)
	accountLogin(t, h, "alice", "password123")
}

func TestLoginPeerLimit(t *testing.T) {
	a := testServer(t)
	a.setTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	if got := a.loginPeer(&http.Request{RemoteAddr: "[::ffff:192.0.2.1]:12345"}); got != a.loginPeer(&http.Request{RemoteAddr: "192.0.2.1:54321"}) || got != "192.0.2.1" {
		t.Fatalf("peer not normalized: %q", got)
	}
	now := time.Unix(100, 0)
	a.loginLimits.now = func() time.Time { return now }
	h := a.api()
	// Preload all but one attempt so both requests exercise the HTTP peer key.
	for i := 1; i < loginPeerAttempts; i++ {
		if wait := a.loginLimits.begin(strconv.Itoa(i), "192.0.2.1"); wait != 0 {
			t.Fatalf("peer attempt %d rejected: %s", i, wait)
		}
		a.loginLimits.done()
		now = now.Add(time.Second)
	}
	for i := 0; i < 2; i++ {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"unknown-`+strconv.Itoa(i)+`","password":"wrong"}`))
		r.RemoteAddr = "192.0.2.1:" + strconv.Itoa(12345+i)
		r.Header.Set("X-Forwarded-For", "198.51.100."+strconv.Itoa(i+1))
		r.Header.Set("X-Real-IP", r.Header.Get("X-Forwarded-For"))
		r.Header.Set("CF-Connecting-IP", r.Header.Get("X-Forwarded-For"))
		r.Header.Set("Forwarded", "for="+r.Header.Get("X-Forwarded-For"))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		want := http.StatusUnauthorized
		if i == 1 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("attempt %d: got %d, want %d", i, w.Code, want)
		}
		now = now.Add(time.Second)
	}
}

func TestLoginPeerLimitBehindTrustedProxy(t *testing.T) {
	a := testServer(t)
	a.setTrustedProxies([]netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")})
	for _, name := range []string{"alice", "bob"} {
		if _, err := a.createUser(name, "password123"); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Unix(100, 0)
	a.loginLimits.now = func() time.Time { return now }
	h := a.api()
	const firstClient = "198.51.100.1"
	for i := 1; i < loginPeerAttempts; i++ {
		if wait := a.loginLimits.begin(strconv.Itoa(i), firstClient); wait != 0 {
			t.Fatalf("peer attempt %d rejected: %s", i, wait)
		}
		a.loginLimits.done()
		now = now.Add(time.Second)
	}
	for _, tc := range []struct {
		name, ip string
		want     int
	}{
		{"alice", firstClient, http.StatusOK},
		{"alice", firstClient, http.StatusTooManyRequests},
		{"bob", "198.51.100.2", http.StatusOK},
	} {
		r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"username":"`+tc.name+`","password":"password123"}`))
		r.RemoteAddr = "10.0.0.1:12345"
		r.Header.Set("X-Forwarded-For", tc.ip)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("%s (%s): got %d, want %d: %s", tc.name, tc.ip, w.Code, tc.want, w.Body)
		}
	}
}

func TestLoginGlobalWorkBudget(t *testing.T) {
	now := time.Unix(100, 0)
	l := loginLimiter{now: func() time.Time { return now }}
	for i := 0; i < loginConcurrentWork; i++ {
		if wait := l.begin(strconv.Itoa(i), "peer"); wait != 0 {
			t.Fatalf("work slot %d rejected: %s", i, wait)
		}
	}
	now = now.Add(time.Second)
	if wait := l.begin("extra", "new-peer"); wait != time.Second {
		t.Fatalf("in-flight limit did not survive window rollover: %s", wait)
	}
	for i := 0; i < loginConcurrentWork; i++ {
		l.done()
	}
	for i := 0; i < loginWorkPerSecond; i++ {
		if wait := l.begin(strconv.Itoa(i), "peer"); wait != 0 {
			t.Fatalf("work start %d rejected: %s", i, wait)
		}
		l.done()
	}
	if wait := l.begin("extra", "new-peer"); wait != time.Second || l.accounts.counts["extra"] != 0 || l.peers.counts["new-peer"] != 0 {
		t.Fatalf("global limit did not reject without charging account and peer: %s", wait)
	}
	now = now.Add(time.Second)
	if wait := l.begin("extra", "new-peer"); wait != 0 {
		t.Fatalf("work budget did not renew: %s", wait)
	}
	l.done()
}

func TestLoginLimitCleanup(t *testing.T) {
	now := time.Unix(100, 0)
	l := loginLimiter{now: func() time.Time { return now }}
	for i := 0; i < loginKeyLimit; i++ {
		key := strconv.Itoa(i)
		l.accounts.take(now, key, loginAccountWindow)
		l.peers.take(now, key, loginPeerWindow)
	}
	if wait := l.begin("extra", "extra"); wait != loginAccountWindow ||
		len(l.accounts.counts) != loginKeyLimit || len(l.peers.counts) != loginKeyLimit {
		t.Fatalf("entries were admitted over the key cap: %s", wait)
	}
	now = now.Add(loginPeerWindow)
	if wait := l.begin("0", "new-peer"); wait != 0 || len(l.peers.counts) != 1 || l.peers.counts["new-peer"] != 1 ||
		len(l.accounts.counts) != loginKeyLimit {
		t.Fatalf("only stale peer entries should have been cleared: %s", wait)
	}
	l.done()
	now = time.Unix(100, 0).Add(loginAccountWindow)
	if wait := l.begin("new-account", "new-peer"); wait != 0 || len(l.accounts.counts) != 1 || l.accounts.counts["new-account"] != 1 {
		t.Fatalf("stale account entries were not cleared: %s", wait)
	}
	l.done()
}

func TestLoginDummyPasswordWork(t *testing.T) {
	if cost, err := bcrypt.Cost([]byte(dummyLoginHash)); err != nil || cost != bcrypt.DefaultCost {
		t.Fatalf("dummy hash cost = %d, error = %v", cost, err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(dummyLoginHash), []byte("allmine")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		hash string
		want []string
	}{
		{"", []string{dummyLoginHash}},
		{"broken-hash", []string{"broken-hash", dummyLoginHash}},
		{"stored-hash", []string{"stored-hash"}},
	} {
		var calls []string
		matched := loginPasswordMatches(tc.hash, "allmine", func(hash, _ []byte) error {
			calls = append(calls, string(hash))
			switch string(hash) {
			case "stored-hash":
				return bcrypt.ErrMismatchedHashAndPassword
			case "broken-hash":
				return bcrypt.ErrHashTooShort
			default:
				return nil
			}
		})
		if matched || !slices.Equal(calls, tc.want) {
			t.Errorf("hash %q: matched = %t, compared against %v", tc.hash, matched, calls)
		}
	}
}

func TestPasswordChangesClearLoginAccountLimit(t *testing.T) {
	a := testServer(t)
	if _, err := a.createUser("alice", "password123"); err != nil {
		t.Fatal(err)
	}
	uid, err := a.createUser("bob", "password123")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(100, 0)
	a.loginLimits.now = func() time.Time { return now }
	h := a.api()
	admin := accountLogin(t, h, "alice", "password123")
	for i := 0; i < loginAccountAttempts; i++ {
		if i > 0 {
			accountRequest(t, h, "POST", "login", `{"username":"alice","password":"wrong"}`, nil, 401)
		}
		accountRequest(t, h, "POST", "login", `{"username":"bob","password":"wrong"}`, nil, 401)
		now = now.Add(time.Second)
	}
	accountRequest(t, h, "POST", "login", `{"username":"alice","password":"password123"}`, nil, 429)
	accountRequest(t, h, "POST", "login", `{"username":"bob","password":"password123"}`, nil, 429)
	accountRequest(t, h, "PATCH", "users/"+uid, `{"password":"short"}`, admin, 400)
	accountRequest(t, h, "POST", "login", `{"username":"bob","password":"password123"}`, nil, 429)
	peer := a.loginPeer(&http.Request{RemoteAddr: httptest.DefaultRemoteAddr})
	peerCount := a.loginLimits.peers.counts[peer]
	accountRequest(t, h, "PATCH", "users/"+uid, `{"password":"temporary-password"}`, admin, 200)
	accountRequest(t, h, "POST", "login", `{"username":"alice","password":"password123"}`, nil, 429)
	accountRequest(t, h, "PATCH", "me", `{"current_password":"password123","new_password":"replacement-password"}`, admin, 200)
	if got := a.loginLimits.peers.counts[peer]; got != peerCount {
		t.Fatalf("password changes modified peer budget: %d, want %d", got, peerCount)
	}
	accountRequest(t, h, "POST", "login", `{"username":"bob","password":"password123"}`, nil, 401)
	accountLogin(t, h, "bob", "temporary-password")
	accountLogin(t, h, "alice", "replacement-password")
}
