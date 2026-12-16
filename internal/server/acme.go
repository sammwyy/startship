package server

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"database/sql"
	"encoding/pem"
	"errors"
	"fmt"
	"golang.org/x/crypto/acme"
	"log"
	"net/http"
	"strings"
	"time"
)

const dashboardCertificateID = "system:dashboard"
const publicWebhookCertificateID = "system:public-webhooks"

type httpChallenge struct{ Host, Response string }

func (a *Server) serveChallenge(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") {
		return false
	}
	if r.TLS == nil {
		if v, ok := a.challenges.Load(r.URL.Path); ok {
			c := v.(httpChallenge)
			if strings.EqualFold(strings.TrimSuffix(strings.Split(r.Host, ":")[0], "."), c.Host) {
				w.Header().Set("Content-Type", "text/plain")
				fmt.Fprint(w, c.Response)
				return true
			}
		}
	}
	http.NotFound(w, r)
	return true
}
func (a *Server) accountKey(directory string) (*ecdsa.PrivateKey, error) {
	a.certMu.Lock()
	defer a.certMu.Unlock()
	var raw string
	err := a.store.DB.QueryRow("SELECT private_key FROM acme_accounts WHERE directory=?", directory).Scan(&raw)
	if err == nil {
		b, _ := pem.Decode([]byte(raw))
		if b == nil {
			return nil, fmt.Errorf("invalid stored account key")
		}
		return x509.ParseECPrivateKey(b.Bytes)
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	_, err = a.store.DB.Exec("INSERT INTO acme_accounts VALUES(?,?)", directory, string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})))
	return key, err
}
func (a *Server) issue(ctx context.Context, c Certificate) (Certificate, error) {
	s := a.acmeSettings()
	if s.Email == "" {
		return c, fmt.Errorf("ACME email is not configured")
	}
	key, err := a.accountKey(s.DirectoryURL)
	if err != nil {
		return c, err
	}
	client := &acme.Client{Key: key, DirectoryURL: s.DirectoryURL}
	_, err = client.Register(ctx, &acme.Account{Contact: []string{"mailto:" + s.Email}}, acme.AcceptTOS)
	if err != nil && !errors.Is(err, acme.ErrAccountAlreadyExists) {
		return c, err
	}
	order, err := client.AuthorizeOrder(ctx, acme.DomainIDs(c.Domains...))
	if err != nil {
		return c, err
	}
	orderURL := order.URI
	for _, u := range order.AuthzURLs {
		auth, err := client.GetAuthorization(ctx, u)
		if err != nil {
			return c, err
		}
		if auth.Status == acme.StatusValid {
			continue
		}
		var challenge *acme.Challenge
		for _, ch := range auth.Challenges {
			if ch.Type == "http-01" {
				challenge = ch
				break
			}
		}
		if challenge == nil {
			return c, fmt.Errorf("CA did not offer HTTP-01")
		}
		response, err := client.HTTP01ChallengeResponse(challenge.Token)
		if err != nil {
			return c, err
		}
		path := client.HTTP01ChallengePath(challenge.Token)
		a.challenges.Store(path, httpChallenge{Host: auth.Identifier.Value, Response: response})
		defer a.challenges.Delete(path)
		if _, err = client.Accept(ctx, challenge); err != nil {
			return c, err
		}
		if _, err = client.WaitAuthorization(ctx, u); err != nil {
			return c, err
		}
	}
	order, err = client.WaitOrder(ctx, order.URI)
	if err != nil {
		return c, err
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return c, err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{DNSNames: c.Domains}, leafKey)
	if err != nil {
		return c, err
	}
	chain, err := finalizeCertificate(ctx, client, orderURL, order.FinalizeURL, csr)
	if err != nil {
		return c, err
	}
	var certPEM []byte
	for _, der := range chain {
		certPEM = append(certPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	}
	der, err := x509.MarshalECPrivateKey(leafKey)
	if err != nil {
		return c, err
	}
	parsed, err := parseCertificate(string(certPEM), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der})))
	if err != nil {
		return c, err
	}
	for _, name := range c.Domains {
		if !parsed.covers(name) {
			return c, fmt.Errorf("issued certificate does not cover %s", name)
		}
	}
	c.CertPEM, c.KeyPEM, c.Issuer, c.NotBefore, c.NotAfter = parsed.CertPEM, parsed.KeyPEM, parsed.Issuer, parsed.NotBefore, parsed.NotAfter
	c.Status, c.LastError = "active", ""
	return c, nil
}

type orderClient interface {
	CreateOrderCert(context.Context, string, []byte, bool) ([][]byte, string, error)
	GetOrder(context.Context, string) (*acme.Order, error)
	WaitOrder(context.Context, string) (*acme.Order, error)
	FetchCert(context.Context, string, bool) ([][]byte, error)
}

func finalizeCertificate(ctx context.Context, client orderClient, orderURL, finalizeURL string, csr []byte) ([][]byte, error) {
	chain, _, err := client.CreateOrderCert(ctx, finalizeURL, csr, true)
	if err == nil {
		return chain, nil
	}
	// Some CAs omit Location on finalize; x/crypto then loses the order URL.
	order, lookupErr := client.GetOrder(ctx, orderURL)
	if lookupErr != nil || order.Status != acme.StatusProcessing && order.Status != acme.StatusValid {
		return nil, err
	}
	if order.Status == acme.StatusProcessing {
		order, lookupErr = client.WaitOrder(ctx, orderURL)
		if lookupErr != nil {
			return nil, lookupErr
		}
	}
	if order.Status != acme.StatusValid {
		return nil, err
	}
	return client.FetchCert(ctx, order.CertURL, true)
}

type issuanceJob struct {
	cancel context.CancelFunc
}

func (a *Server) startIssuance(id string) bool {
	a.certMu.Lock()
	defer a.certMu.Unlock()
	if _, busy := a.issuing.Load(id); busy {
		return false
	}
	c, err := a.certificate(id)
	if err != nil {
		return false
	}
	c.Status = "issuing"
	c.LastError = ""
	if a.saveCertificate(c) != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	job := &issuanceJob{cancel: cancel}
	a.issuing.Store(id, job)
	issue := a.issue
	if a.acmeIssuer != nil {
		issue = a.acmeIssuer
	}
	go func() {
		defer cancel()
		updated, err := issue(ctx, c)
		a.certMu.Lock()
		if current, _ := a.issuing.Load(id); current != job {
			a.certMu.Unlock()
			return
		}
		_, lookupErr := a.certificate(id)
		if lookupErr == nil {
			if err != nil {
				c.Status = "failed"
				c.LastError = err.Error()
				updated = c
			}
			if err := a.saveCertificate(updated); err != nil {
				log.Printf("Persist certificate issuance result for %s: %v", id, err)
			}
		}
		a.issuing.Delete(id)
		a.certMu.Unlock()
		if lookupErr == nil {
			a.refresh()
		}
	}()
	return true
}

func (a *Server) ensurePreviewCertificate(previewID, workspace, host string) {
	if !domainPattern.MatchString(host) {
		return
	}
	id := "preview:" + previewID + ":" + host
	a.certMu.Lock()
	p, err := a.store.Get(previewID)
	if err != nil || p.Kind != "previews" || p.Active == "" {
		a.certMu.Unlock()
		return
	}
	if project, err := a.store.Get(p.ProjectID); err == nil && project.Kind == "projects" {
		workspace = projectWorkspace(project)
	}
	if _, err := a.certificate(id); err == nil {
		a.certMu.Unlock()
		return
	}
	now := time.Now().UTC()
	c := Certificate{ID: id, PreviewID: previewID, WorkspaceID: workspace, Domains: []string{host}, Source: "acme", Status: "pending", AutoRenew: true, Created: now}
	err = a.saveCertificate(c)
	a.certMu.Unlock()
	if err == nil {
		a.startIssuance(id)
	}
}
func renewalDue(c Certificate, now time.Time) bool {
	return c.Source == "acme" && c.AutoRenew && c.Status != "issuing" && (c.NotAfter.IsZero() || !c.NotAfter.After(now.Add(30*24*time.Hour)))
}
func (a *Server) renewCertificates(now time.Time) {
	for _, c := range a.certificates("") {
		a.certMu.Lock()
		current, err := a.certificate(c.ID)
		if err != nil {
			a.certMu.Unlock()
			continue
		}
		c = current
		if !c.NotAfter.IsZero() && !now.Before(c.NotAfter) && c.Status != "issuing" {
			c.Status = "expired"
			a.saveCertificate(c)
		}
		a.certMu.Unlock()
		if renewalDue(c, now) {
			a.startIssuance(c.ID)
		}
	}
	a.refresh()
}
func (a *Server) dashboardCertificate() (Certificate, bool) {
	if a.store == nil || a.store.DB == nil {
		return Certificate{}, false
	}
	c, err := a.certificate(dashboardCertificateID)
	if err != nil {
		return Certificate{}, false
	}
	return c, true
}

func (a *Server) hasUsableDashboardCertificate(host string) bool {
	if host == "" {
		return false
	}
	c, ok := a.dashboardCertificate()
	return ok && c.usable() && c.covers(host)
}

func (a *Server) cancelSystemIssuanceLocked(id string) {
	if job, ok := a.issuing.LoadAndDelete(id); ok {
		job.(*issuanceJob).cancel()
	}
}

func (a *Server) ensureDashboardCertificate() {
	host, _ := canonicalHostname(a.currentDashboardDomain())
	a.ensureSystemCertificate(dashboardCertificateID, host)
}

func (a *Server) ensurePublicWebhookCertificate() {
	u := publicWebhookOrigin(a.publicWebhookURL())
	host := ""
	if u.Scheme == "https" {
		host = u.Hostname()
	}
	a.ensureSystemCertificate(publicWebhookCertificateID, host)
}

func (a *Server) ensureSystemCertificate(id, host string) {
	if a.store == nil || a.store.DB == nil {
		return
	}
	if host == "" {
		a.certMu.Lock()
		a.cancelSystemIssuanceLocked(id)
		_ = a.deleteCertificate(id)
		a.certMu.Unlock()
		return
	}
	if a.acmeSettings().Email == "" {
		return
	}
	a.certMu.Lock()
	existing, err := a.certificate(id)
	needsCreate := err != nil || len(existing.Domains) != 1 || existing.Domains[0] != host
	if needsCreate {
		a.cancelSystemIssuanceLocked(id)
		now := time.Now().UTC()
		c := Certificate{
			ID:        id,
			Domains:   []string{host},
			Source:    "acme",
			Status:    "pending",
			AutoRenew: true,
			Created:   now,
		}
		err = a.saveCertificate(c)
		a.certMu.Unlock()
		if err == nil {
			a.startIssuance(id)
		}
		return
	}
	shouldIssue := renewalDue(existing, time.Now()) || existing.Status == "pending" || existing.Status == "failed"
	a.certMu.Unlock()
	if shouldIssue {
		a.startIssuance(id)
	}
}

func (a *Server) recoverCertificateIssuance(includePending bool) {
	for _, c := range a.certificates("") {
		if c.Status != "issuing" && !(includePending && c.Status == "pending") {
			continue
		}
		a.certMu.Lock()
		current, err := a.certificate(c.ID)
		_, busy := a.issuing.Load(c.ID)
		if err != nil || busy || current.Status != c.Status {
			a.certMu.Unlock()
			continue
		}
		current.Status = "failed"
		current.LastError = "issuance interrupted before the result was recorded"
		err = a.saveCertificate(current)
		a.certMu.Unlock()
		if err != nil {
			log.Printf("Recover interrupted certificate issuance for %s: %v", c.ID, err)
			continue
		}
		if current.Source == "acme" {
			a.startIssuance(c.ID)
		}
	}
}

func (a *Server) watchCertificates(ctx context.Context) {
	a.ensurePublicWebhookCertificate()
	a.recoverCertificateIssuance(true)
	a.ensureDashboardCertificate()
	a.renewCertificates(time.Now())
	ticker := time.NewTicker(time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.recoverCertificateIssuance(false)
			a.renewCertificates(now)
		}
	}
}
