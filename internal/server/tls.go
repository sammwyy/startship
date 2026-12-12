package server

import (
	"crypto/tls"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sammwyy/startship/internal/routing"
)

type tlsCertificateEntry struct {
	pair                *tls.Certificate
	err                 error
	notBefore, notAfter time.Time
	order               int
}

type tlsCertificateSnapshot struct {
	routes map[string][]*tlsCertificateEntry
	names  map[string][]*tlsCertificateEntry
}

type tlsCertificateIndex struct {
	mu       sync.Mutex
	snapshot atomic.Pointer[tlsCertificateSnapshot]
}

func (a *Server) refreshTLSCertificates() {
	a.tlsCertificates.mu.Lock()
	defer a.tlsCertificates.mu.Unlock()

	next := &tlsCertificateSnapshot{
		routes: make(map[string][]*tlsCertificateEntry),
		names:  make(map[string][]*tlsCertificateEntry),
	}
	certificates := a.certificates("")
	type parsedCertificate struct {
		source *Certificate
		entry  *tlsCertificateEntry
	}
	byID := make(map[string]parsedCertificate, len(certificates))
	for i, c := range certificates {
		if !c.eligibleForTLS() {
			continue
		}
		pair, err := tls.X509KeyPair([]byte(c.CertPEM), []byte(c.KeyPEM))
		entry := &tlsCertificateEntry{&pair, err, c.NotBefore, c.NotAfter, i}
		byID[c.ID] = parsedCertificate{&certificates[i], entry}
		for _, domain := range c.Domains {
			name := routing.NormalizeHost(domain)
			next.names[name] = append(next.names[name], entry)
		}
	}
	for _, route := range a.publicRouteRecords() {
		host := routing.NormalizeHost(route.Host)
		entries := next.routes[host]
		if binding, ok := byID[route.CertificateID]; route.CertificateID != "" && ok && binding.source.covers(host) {
			entries = append(entries, binding.entry)
		}
		next.routes[host] = entries
	}
	a.tlsCertificates.snapshot.Store(next)
}

func wildcardName(host string) string {
	if i := strings.IndexByte(host, '.'); i > 0 {
		return "*" + host[i:]
	}
	return ""
}

func validTLSCertificate(entries []*tlsCertificateEntry, now time.Time) *tlsCertificateEntry {
	// A certificate can expire or become valid without a snapshot refresh.
	for _, entry := range entries {
		if !now.Before(entry.notBefore) && now.Before(entry.notAfter) {
			return entry
		}
	}
	return nil
}

func (s *tlsCertificateSnapshot) lookup(host string, now time.Time) *tlsCertificateEntry {
	if entry := validTLSCertificate(s.routes[host], now); entry != nil {
		return entry
	}
	exact := validTLSCertificate(s.names[host], now)
	// Fallback follows certificate store order, not exact-before-wildcard order.
	if wildcard := wildcardName(host); wildcard != "" {
		if entry := validTLSCertificate(s.names[wildcard], now); entry != nil && (exact == nil || entry.order < exact.order) {
			return entry
		}
	}
	return exact
}

func (a *Server) storedCertificate(host string) *Certificate {
	host = routing.NormalizeHost(host)
	for _, r := range a.publicRouteRecords() {
		if routing.NormalizeHost(r.Host) == host && r.CertificateID != "" {
			if c, err := a.certificate(r.CertificateID); err == nil && c.usable() && c.covers(host) {
				return &c
			}
		}
	}
	for _, c := range a.certificates("") {
		if c.usable() && c.covers(host) {
			return &c
		}
	}
	return nil
}
func (a *Server) tlsCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if snapshot := a.tlsCertificates.snapshot.Load(); snapshot != nil {
		if entry := snapshot.lookup(routing.NormalizeHost(hello.ServerName), time.Now()); entry != nil {
			return entry.pair, entry.err
		}
	}
	if a.legacyCertificate != nil {
		return a.legacyCertificate(hello)
	}
	return nil, fmt.Errorf("no certificate for %q", hello.ServerName)
}

func (a *Server) certAllowed(host string) bool {
	host = routing.NormalizeHost(host)
	if host == "" {
		return false
	}
	if dashboard := a.currentDashboardDomain(); dashboard != "" && host == routing.NormalizeHost(dashboard) {
		return true
	}
	if snapshot := a.tlsCertificates.snapshot.Load(); snapshot != nil {
		_, ok := snapshot.routes[host]
		return ok
	}
	return false
}
