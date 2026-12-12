package server

import (
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/firewall"
)

const (
	loginAccountAttempts = 5
	loginAccountWindow   = 5 * time.Minute
	loginPeerAttempts    = 30
	loginPeerWindow      = time.Minute
	loginKeyLimit        = 4096
	loginWorkPerSecond   = 8
	loginConcurrentWork  = 2
)

type loginWindow struct {
	expires time.Time
	counts  map[string]int
}

func (w *loginWindow) wait(now time.Time, key string, limit int) time.Duration {
	if !now.Before(w.expires) {
		clear(w.counts)
		w.expires = time.Time{}
	}
	count := w.counts[key]
	if count >= limit || (count == 0 && len(w.counts) >= loginKeyLimit) {
		return w.expires.Sub(now)
	}
	return 0
}

func (w *loginWindow) take(now time.Time, key string, period time.Duration) {
	if w.expires.IsZero() {
		w.expires = now.Add(period)
	}
	if w.counts == nil {
		w.counts = make(map[string]int)
	}
	w.counts[key]++
}

type loginLimiter struct {
	mu       sync.Mutex
	now      func() time.Time
	accounts loginWindow
	peers    loginWindow
	workEnd  time.Time
	started  int
	inFlight int
}

func (l *loginLimiter) begin(username, peer string) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if l.now != nil {
		now = l.now()
	}
	wait := max(l.accounts.wait(now, username, loginAccountAttempts), l.peers.wait(now, peer, loginPeerAttempts))
	if !now.Before(l.workEnd) {
		l.started = 0
	}
	if l.started >= loginWorkPerSecond {
		wait = max(wait, l.workEnd.Sub(now))
	}
	if l.inFlight >= loginConcurrentWork {
		wait = max(wait, time.Second)
	}
	if wait > 0 {
		return wait
	}
	l.accounts.take(now, username, loginAccountWindow)
	l.peers.take(now, peer, loginPeerWindow)
	if l.started == 0 {
		l.workEnd = now.Add(time.Second)
	}
	l.started++
	l.inFlight++
	return 0
}

func (l *loginLimiter) done() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.inFlight--
}

func (l *loginLimiter) clearAccount(username string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.accounts.counts, username)
}

func (a *Server) loginPeer(r *http.Request) string {
	ip, _ := firewall.ResolveClient(r.RemoteAddr, r.Header, a.trustedProxies(), nil)
	peer, _, _ := strings.Cut(ip, "%")
	return peer
}
