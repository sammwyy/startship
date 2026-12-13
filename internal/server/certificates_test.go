package server

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"golang.org/x/crypto/acme"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sammwyy/startship/internal/config"
)

type finalizeStub struct {
	status    string
	submitted bool
}

func (f *finalizeStub) CreateOrderCert(context.Context, string, []byte, bool) ([][]byte, string, error) {
	f.submitted = true
	return nil, "", fmt.Errorf("missing Location")
}
func (f *finalizeStub) GetOrder(context.Context, string) (*acme.Order, error) {
	return &acme.Order{Status: f.status, CertURL: "certificate"}, nil
}
func (f *finalizeStub) WaitOrder(context.Context, string) (*acme.Order, error) {
	return &acme.Order{Status: acme.StatusValid, CertURL: "certificate"}, nil
}
func (f *finalizeStub) FetchCert(context.Context, string, bool) ([][]byte, error) {
	return [][]byte{[]byte("chain")}, nil
}
func TestFinalizeWithoutLocation(t *testing.T) {
	for _, status := range []string{acme.StatusProcessing, acme.StatusValid, acme.StatusReady, acme.StatusInvalid} {
		f := &finalizeStub{status: status}
		chain, err := finalizeCertificate(context.Background(), f, "order", "finalize", nil)
		want := status == acme.StatusProcessing || status == acme.StatusValid
		if (err == nil) != want || !f.submitted || want && string(chain[0]) != "chain" {
			t.Fatal(status, err)
		}
	}
}

func TestDashboardIssuanceSuperseded(t *testing.T) {
	const initialHost = "admin.example.com"
	for _, tc := range []struct {
		name          string
		clear         bool
		newHost       string
		staleSucceeds bool
	}{
		{name: "hostname change", newHost: "new.example.com", staleSucceeds: true},
		{name: "clear and recreate", clear: true, newHost: initialHost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("STARTSHIP_ACME_EMAIL", "admin@example.com")
			synctest.Test(t, func(t *testing.T) {
				a := testServer(t)
				type attempt struct {
					ctx     context.Context
					release chan struct{}
				}
				started := make(chan attempt, 2)
				stop := make(chan struct{})
				defer close(stop)
				a.acmeIssuer = func(ctx context.Context, c Certificate) (Certificate, error) {
					release := make(chan struct{})
					started <- attempt{ctx: ctx, release: release}
					select {
					case <-release:
					case <-stop:
					}
					c.Status, c.Issuer = "active", "replacement issuer"
					if ctx.Err() != nil {
						if !tc.staleSucceeds {
							return c, ctx.Err()
						}
						c.Issuer = "superseded issuer"
					}
					return c, nil
				}
				nextAttempt := func() attempt {
					t.Helper()
					synctest.Wait()
					select {
					case entry := <-started:
						return entry
					default:
						t.Fatal("issuance did not start")
						return attempt{}
					}
				}

				a.setDashboardDomain(initialHost)
				a.ensureDashboardCertificate()
				old := nextAttempt()

				if tc.clear {
					a.setDashboardDomain("")
					a.ensureDashboardCertificate()
					if _, ok := a.dashboardCertificate(); ok {
						t.Fatal("dashboard certificate was not cleared")
					}
				}
				a.setDashboardDomain(tc.newHost)
				a.ensureDashboardCertificate()
				replacement := nextAttempt()
				if old.ctx.Err() != context.Canceled {
					t.Fatal("superseded issuance was not canceled")
				}
				wantJob, busy := a.issuing.Load(dashboardCertificateID)
				before, ok := a.dashboardCertificate()
				if !busy || !ok || before.Status != "issuing" || !reflect.DeepEqual(before.Domains, []string{tc.newHost}) {
					t.Fatalf("replacement was not registered: %+v, busy=%v", before, busy)
				}

				close(old.release)
				synctest.Wait()
				if after, ok := a.dashboardCertificate(); !ok || !reflect.DeepEqual(after, before) {
					t.Fatalf("superseded issuance changed replacement: before=%+v after=%+v", before, after)
				}
				if job, busy := a.issuing.Load(dashboardCertificateID); !busy || job != wantJob {
					t.Fatal("superseded issuance removed replacement tracking")
				}

				close(replacement.release)
				synctest.Wait()
				if c, ok := a.dashboardCertificate(); !ok || c.Status != "active" || c.Issuer != "replacement issuer" || !reflect.DeepEqual(c.Domains, []string{tc.newHost}) {
					t.Fatalf("replacement issuance did not persist: %+v", c)
				}
				if _, busy := a.issuing.Load(dashboardCertificateID); busy {
					t.Fatal("replacement issuance did not clear its tracking")
				}
			})
		})
	}
}

func testPEM(t *testing.T, names []string, before, after time.Time) (string, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names, NotBefore: before, NotAfter: after, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	k, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: k}))
}
func TestCertificateUploadValidation(t *testing.T) {
	now := time.Now()
	cert, key := testPEM(t, []string{"example.com", "*.example.com"}, now.Add(-time.Hour), now.Add(time.Hour))
	c, err := parseCertificate(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Domains) != 2 || c.Issuer == "" || c.Status != "active" {
		t.Fatal(c)
	}
	_, other := testPEM(t, []string{"example.com"}, now.Add(-time.Hour), now.Add(time.Hour))
	expired, expiredKey := testPEM(t, []string{"example.com"}, now.Add(-2*time.Hour), now.Add(-time.Hour))
	future, futureKey := testPEM(t, []string{"example.com"}, now.Add(time.Hour), now.Add(2*time.Hour))
	for _, v := range [][2]string{{"", ""}, {"garbage", key}, {cert, other}, {expired, expiredKey}, {future, futureKey}} {
		if _, err := parseCertificate(v[0], v[1]); err == nil {
			t.Fatal("accepted invalid upload")
		}
	}
	for host, want := range map[string]bool{"example.com": true, "www.example.com": true, "deep.www.example.com": false, "badexample.com": false, "": false} {
		if c.covers(host) != want {
			t.Fatal(host, want)
		}
	}
}
func TestCertificateAPIAndLive(t *testing.T) {
	f := newRBACFixture(t)
	base := "workspaces/" + f.workspace.ID + "/certificates"
	cert, key := testPEM(t, []string{"example.com", "*.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	body, _ := json.Marshal(map[string]any{"source": "upload", "cert_pem": cert, "key_pem": key, "auto_renew": true})
	accountRequest(t, f.h, "GET", base, "", f.bob, 404)
	f.assign(t, f.alice, f.bobID, "contributor", scopeWorkspace, f.workspace.ID, 201)
	accountRequest(t, f.h, "GET", base, "", f.bob, 403)
	accountRequest(t, f.h, "POST", base, string(body), f.alice, 403)
	accountRequest(t, f.h, "POST", "workspaces/"+f.workspace.ID+"/domains", `{"name":"example.com","subdomains":true,"policies":{"descendants":"all"}}`, f.alice, 201)
	f.a.initLive()
	w := accountRequest(t, f.h, "POST", base, string(body), f.alice, 201)
	if strings.Contains(w.Body.String(), "PRIVATE KEY") || strings.Contains(w.Body.String(), "key_pem") {
		t.Fatal("private key leaked")
	}
	c := decodeBody[Certificate](t, w.Body.Bytes())
	if c.AutoRenew || c.Source != "upload" {
		t.Fatal(c)
	}
	stored, err := f.a.certificate(c.ID)
	if err != nil || stored.KeyPEM != key {
		t.Fatal(err)
	}
	accountRequest(t, f.h, "GET", base+"/"+c.ID, "", f.alice, 200)
	accountRequest(t, f.h, "POST", base+"/"+c.ID+"/renew", "{}", f.alice, 400)
	accountRequest(t, f.h, "POST", base, `{"source":"acme","domains":["*.example.com"]}`, f.root, 400)
	accountRequest(t, f.h, "POST", base, `{"source":"unknown"}`, f.root, 400)
	accountRequest(t, f.h, "GET", "system/acme", "", f.alice, 403)
	before := accountRequest(t, f.h, "GET", "system/acme", "", f.root, 200)
	accountRequest(t, f.h, "PUT", "system/acme", `{"email":"admin@example.com","directory_url":"https://acme.example.com/directory"}`, f.root, 200)
	accountRequest(t, f.h, "PUT", "system/acme", `{"email":"bad","directory_url":"http://bad"}`, f.root, 400)
	accountRequest(t, f.h, "DELETE", "system/acme", "", f.alice, 403)
	accountRequest(t, f.h, "DELETE", "system/acme", "", f.root, 200)
	after := accountRequest(t, f.h, "GET", "system/acme", "", f.root, 200)
	if before.Body.String() != after.Body.String() {
		t.Fatalf("ACME reset did not restore startup settings: before %s, after %s", before.Body, after.Body)
	}
	data, _, _, why := f.a.liveData(context.Background(), f.aliceID, &liveSub{Topic: "certificates", WorkspaceID: f.workspace.ID})
	if why != "" || len(data.(map[string]any)["certificates"].([]Certificate)) != 1 {
		t.Fatal(why, data)
	}
	_, _, _, why = f.a.liveData(context.Background(), f.bobID, &liveSub{Topic: "certificates", WorkspaceID: f.workspace.ID})
	if why != "forbidden" {
		t.Fatal(why)
	}
	f.a.store.Save(Record{ID: "web", Kind: "apps", Owner: f.aliceID, ProjectID: f.project.ID})
	route := decodeBody[Record](t, accountRequest(t, f.h, "POST", "routes", `{"project_id":"`+f.project.ID+`","app_id":"web","host":"www.example.com","certificate_id":"`+c.ID+`"}`, f.alice, 200).Body.Bytes())
	accountRequest(t, f.h, "DELETE", base+"/"+c.ID, "", f.alice, 409)
	accountRequest(t, f.h, "PATCH", "routes/"+route.ID, `{"host":"elsewhere.com"}`, f.root, 400)
	accountRequest(t, f.h, "DELETE", "routes/"+route.ID, "", f.alice, 200)
	accountRequest(t, f.h, "DELETE", base+"/"+c.ID, "", f.alice, 200)
	accountRequest(t, f.h, "GET", base+"/"+c.ID, "", f.alice, 404)
}
func TestCertificateSelection(t *testing.T) {
	a := testServer(t)
	if _, err := a.tlsCertificate(&tls.ClientHelloInfo{ServerName: "example.com"}); err == nil {
		t.Fatal("missing certificate accepted")
	}
	cert, key := testPEM(t, []string{"*.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	c, err := parseCertificate(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	c.ID = "a"
	c.WorkspaceID = "ws"
	a.saveCertificate(c)
	cert, key = testPEM(t, []string{"www.example.com"}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	bound, _ := parseCertificate(cert, key)
	bound.ID = "b"
	bound.WorkspaceID = "ws"
	a.saveCertificate(bound)
	a.store.Save(Record{ID: "ws", Kind: "workspaces"})
	a.store.Save(Record{ID: "project", Kind: "projects", Parent: "ws", WorkspaceID: "ws"})
	seedProduction(t, a, "project")
	seedCoverage(t, a, "ws", "www.example.com", false)
	seedClaimedRoute(t, a, Record{ID: "route", Kind: "routes", ProjectID: "project", Host: "www.example.com", PathPrefix: "/", CertificateID: "b"})
	a.refreshTLSCertificates()
	if got := a.storedCertificate("WWW.EXAMPLE.COM."); got == nil || got.ID != "b" {
		t.Fatal(got)
	}
	hello := &tls.ClientHelloInfo{ServerName: "WWW.EXAMPLE.COM."}
	pair, err := a.tlsCertificate(hello)
	if err != nil || pair.Leaf.DNSNames[0] != "www.example.com" {
		t.Fatalf("route certificate not selected: %v", err)
	}
	if got, err := a.tlsCertificate(hello); err != nil || got != pair {
		t.Fatal("certificate was not reused from the snapshot")
	}
	if _, err := a.tlsCertificate(&tls.ClientHelloInfo{ServerName: "other.example.com"}); err != nil {
		t.Fatal(err)
	}
	if a.storedCertificate("deep.other.example.com") != nil {
		t.Fatal("wildcard overmatched")
	}
	if _, err := a.tlsCertificate(&tls.ClientHelloInfo{ServerName: "deep.other.example.com"}); err == nil {
		t.Fatal("snapshot wildcard overmatched")
	}
	bound.NotAfter = time.Now().Add(-time.Hour)
	a.saveCertificate(bound)
	if got := a.storedCertificate("www.example.com"); got == nil || got.ID != "a" {
		t.Fatal(got)
	}
	if got, err := a.tlsCertificate(hello); err != nil || got.Leaf.DNSNames[0] != "*.example.com" {
		t.Fatalf("snapshot did not fall back after certificate update: %v", err)
	}
	called := false
	a.legacyCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { called = true; return &tls.Certificate{}, nil }
	a.tlsCertificate(&tls.ClientHelloInfo{ServerName: "legacy.test"})
	if !called {
		t.Fatal("legacy fallback not used")
	}
}

func TestTLSCertificateSnapshotRefresh(t *testing.T) {
	f := newRBACFixture(t)
	a := f.a
	const host = "www.example.com"
	ws := "workspaces/" + f.workspace.ID
	accountRequest(t, f.h, "POST", ws+"/domains", `{"name":"example.com","subdomains":true,"policies":{"descendants":"all"}}`, f.alice, 201)
	hello := &tls.ClientHelloInfo{ServerName: host}
	assertName := func(want string) {
		t.Helper()
		got, err := a.tlsCertificate(hello)
		if want == "" {
			if err == nil {
				t.Fatal("unexpected certificate")
			}
		} else if err != nil || got.Leaf.DNSNames[0] != want {
			t.Fatalf("want certificate for %q; got %v", want, err)
		}
	}
	upload := func(id, name string) {
		t.Helper()
		cert, key := testPEM(t, []string{name}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
		c, err := parseCertificate(cert, key)
		if err != nil {
			t.Fatal(err)
		}
		c.ID, c.WorkspaceID = id, f.workspace.ID
		if err := a.saveCertificate(c); err != nil {
			t.Fatal(err)
		}
	}
	assertName("")
	upload("a", "*.example.com")
	upload("b", host)
	assertName("*.example.com")

	if err := a.store.Save(Record{ID: "web", Kind: "apps", Owner: f.aliceID, ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	route := decodeBody[Record](t, accountRequest(t, f.h, "POST", "routes", `{"project_id":"`+f.project.ID+`","app_id":"web","host":"`+host+`","certificate_id":"b"}`, f.alice, 200).Body.Bytes())
	assertName(host)
	accountRequest(t, f.h, "PUT", "system/policies", `{"domains":{"require_dns_verification":true}}`, f.root, 200)
	assertName("*.example.com")
	accountRequest(t, f.h, "PUT", "system/policies", `{"domains":{"require_dns_verification":false}}`, f.root, 200)
	assertName(host)
	accountRequest(t, f.h, "DELETE", "routes/"+route.ID, "", f.alice, 200)
	assertName("*.example.com")
	accountRequest(t, f.h, "DELETE", ws+"/certificates/a", "", f.alice, 200)
	assertName(host)
	accountRequest(t, f.h, "DELETE", ws+"/certificates/b", "", f.alice, 200)
	assertName("")
}

func TestTLSHandshakesDoNotQueryDatabase(t *testing.T) {
	a := testServer(t)
	const host = "www.example.com"
	cert, key := testPEM(t, []string{host}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	c, err := parseCertificate(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	c.ID = "test-cert"
	if err := a.saveCertificate(c); err != nil {
		t.Fatal(err)
	}
	t.Setenv("STARTSHIP_ACME_EMAIL", "test@example.com")
	a.configureRouterProxy(config.Daemon{})
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	server.TLS = &tls.Config{GetCertificate: a.tlsCertificate}
	server.StartTLS()
	defer server.Close()

	// Any query must wait for this connection because the store limits SQLite to one.
	db, err := a.store.DB.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	before := a.store.DB.Stats().WaitCount
	for _, name := range []string{host, host, "unknown.example.net"} {
		client, err := tls.DialWithDialer(&net.Dialer{Timeout: time.Second}, "tcp", server.Listener.Addr().String(),
			&tls.Config{ServerName: name, InsecureSkipVerify: true})
		if client != nil {
			peer := client.ConnectionState().PeerCertificates[0]
			client.Close()
			want, _ := pem.Decode([]byte(cert))
			if !bytes.Equal(peer.Raw, want.Bytes) {
				t.Errorf("%s: wrong certificate", name)
			}
		}
		if (err == nil) != (name == host) {
			t.Errorf("%s: unexpected TLS result: %v", name, err)
		}
	}
	if waits := a.store.DB.Stats().WaitCount - before; waits != 0 {
		t.Fatalf("TLS handshakes attempted %d database connection acquisitions", waits)
	}
}
func TestChallengeAndHTTPSRedirect(t *testing.T) {
	a := testServer(t)
	a.challenges.Store("/.well-known/acme-challenge/token", httpChallenge{Host: "example.com", Response: "proof"})
	setTestTargets(a, []Target{{Route: Record{Host: "example.com", PathPrefix: "/", ForceHTTPS: true}}})
	for _, v := range []struct {
		path, host string
		status     int
		body       string
	}{{"/.well-known/acme-challenge/token", "example.com", 200, "proof"}, {"/.well-known/acme-challenge/token", "wrong.com", 404, "404"}, {"/.well-known/acme-challenge/missing", "example.com", 404, "404"}, {"/hello?x=1", "example.com", 301, ""}, {"/", "unknown.com", 404, "no route"}} {
		r := httptest.NewRequest("GET", "http://"+v.host+v.path, nil)
		w := httptest.NewRecorder()
		a.ServeHTTP(w, r)
		if w.Code != v.status || !strings.Contains(w.Body.String(), v.body) {
			t.Fatal(w.Code, w.Body.String())
		}
		if v.status == 301 && w.Header().Get("Location") != "https://example.com/hello?x=1" {
			t.Fatal(w.Header())
		}
	}
}
func TestRenewalSelection(t *testing.T) {
	now := time.Now()
	c := Certificate{Source: "acme", AutoRenew: true, Status: "active", NotAfter: now.Add(29 * 24 * time.Hour)}
	if !renewalDue(c, now) {
		t.Fatal("due certificate missed")
	}
	c.NotAfter = now.Add(31 * 24 * time.Hour)
	if renewalDue(c, now) {
		t.Fatal("early renewal")
	}
	c.NotAfter = now.Add(-time.Hour)
	c.Source = "upload"
	if renewalDue(c, now) {
		t.Fatal("upload renewal")
	}
	c.Source = "acme"
	c.Status = "issuing"
	if renewalDue(c, now) {
		t.Fatal("duplicate renewal")
	}
	c.Status = "failed"
	if !renewalDue(c, now) {
		t.Fatal("failure not retried")
	}
	c.AutoRenew = false
	if renewalDue(c, now) {
		t.Fatal("disabled renewal")
	}
	a := testServer(t)
	c.ID = "expired"
	c.WorkspaceID = "ws"
	a.saveCertificate(c)
	a.renewCertificates(now)
	got, _ := a.certificate(c.ID)
	if got.Status != "expired" {
		t.Fatal(got)
	}
}

func TestInterruptedRenewalKeepsCertificateOnIssuerFailure(t *testing.T) {
	a := testServer(t)
	host := "dashboard.example.com"
	cert, key := testPEM(t, []string{host}, time.Now().Add(-time.Hour), time.Now().Add(time.Hour))
	original, err := parseCertificate(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	original.ID, original.Source, original.Status, original.AutoRenew = dashboardCertificateID, "acme", "issuing", true
	if err := a.saveCertificate(original); err != nil {
		t.Fatal(err)
	}
	failed := make(chan struct{})
	a.acmeIssuer = func(_ context.Context, c Certificate) (Certificate, error) {
		close(failed)
		return c, fmt.Errorf("ACME challenge rejected")
	}
	a.recoverCertificateIssuance(false)
	select {
	case <-failed:
	case <-time.After(time.Second):
		t.Fatal("interrupted issuance was not retried")
	}
	waitFor(t, func() bool {
		c, err := a.certificate(original.ID)
		return err == nil && c.LastError == "ACME challenge rejected"
	})
	c, err := a.certificate(original.ID)
	if err != nil || c.Status != "failed" || c.CertPEM != cert || !a.hasUsableDashboardCertificate(host) {
		t.Fatalf("renewal status=%s serves existing certificate=%t err=%v", c.Status, a.hasUsableDashboardCertificate(host), err)
	}
}
