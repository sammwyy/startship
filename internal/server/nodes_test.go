package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/store"
)

func TestNodeEnrollmentAndRevocation(t *testing.T) {
	a := testServer(t)
	ca, err := agent.OpenAuthority(a.data)
	if err != nil {
		t.Fatal(err)
	}
	tlsConfig, err := ca.ServerTLS("127.0.0.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(a.nodeTransportAPI))
	srv.TLS = tlsConfig
	a.agents = &nodeTransport{url: "https://" + srv.Listener.Addr().String(), ca: ca}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	host, _, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if host != "127.0.0.1" {
		t.Fatal("expected a loopback IPv4 test listener")
	}

	plan := httptest.NewRecorder()
	a.planNode(plan, httptest.NewRequest("POST", "/", bytes.NewBufferString(`{"name":"Remote worker"}`)), "")
	if plan.Code != 201 {
		t.Fatalf("plan: %d %s", plan.Code, plan.Body)
	}
	var enrollment struct {
		NodeID string `json:"node_id"`
	}
	if err := json.Unmarshal(plan.Body.Bytes(), &enrollment); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "enroll.json")
	if err := os.WriteFile(file, plan.Body.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := agent.Enroll(ctx, dir, file); err != nil {
		t.Fatal(err)
	}
	if err := agent.Enroll(ctx, t.TempDir(), file); err == nil {
		t.Fatal("replayed enrollment succeeded")
	}
	raw, err := os.ReadFile(filepath.Join(dir, "identity.json"))
	if err != nil {
		t.Fatal(err)
	}
	var identity struct{ Certificate, Key []byte }
	if err := json.Unmarshal(raw, &identity); err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca.PEM())
	cfg := &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}
	heartbeat := func(client *http.Client, status int) {
		t.Helper()
		body := `{"protocol":1,"version":"test","os":"linux","architecture":"amd64","cpus":2,"docker":true}`
		res, err := client.Post(srv.URL+"/heartbeat", "application/json", bytes.NewBufferString(body))
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != status {
			t.Fatalf("heartbeat: %d, want %d", res.StatusCode, status)
		}
	}
	anonymous := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg.Clone()}}
	defer anonymous.CloseIdleConnections()
	heartbeat(anonymous, 401)
	cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{identity.Certificate}, PrivateKey: ed25519.PrivateKey(identity.Key)}}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	defer client.CloseIdleConnections()
	heartbeat(client, 204)
	err = a.store.Tx(func(tx *store.Tx) error {
		node, err := tx.Node(enrollment.NodeID)
		if err != nil {
			return err
		}
		if node.State != "ready" || node.Protocol != 1 {
			t.Fatalf("unexpected node: %+v", node)
		}
		return tx.RevokeNode(node.ID)
	})
	if err != nil {
		t.Fatal(err)
	}
	heartbeat(client, 401)
}

func TestPlacementPolicyScopeAndConcurrentRevision(t *testing.T) {
	a := testServer(t)
	ws := Record{ID: "workspace", Kind: "workspaces"}
	project := Record{ID: "project", Kind: "projects", WorkspaceID: ws.ID, Parent: ws.ID}
	if err := a.store.Save(ws); err != nil {
		t.Fatal(err)
	}
	if err := a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	var env store.Environment
	id := store.RandomID()
	err := a.store.Tx(func(tx *store.Tx) error {
		if err := store.CreateProductionEnvironment(tx, project); err != nil {
			return err
		}
		var err error
		env, err = tx.ProductionEnvironment(project.ID)
		if err != nil {
			return err
		}
		n := store.Node{ID: id, Name: "worker", Labels: json.RawMessage("{}")}
		if err := tx.PlanNode(n, "digest", "", 1, 100); err != nil {
			return err
		}
		return tx.EnrollNode(id, "digest", "fingerprint", 2, 100)
	})
	if err != nil {
		t.Fatal(err)
	}
	x := &access{a: a, admin: true, cache: map[string]map[string]bool{}}
	path := []string{"api", "projects", project.ID, "environments", env.ID, "placement"}
	put := func(body string, status int) {
		t.Helper()
		out := httptest.NewRecorder()
		a.placementAPI(out, httptest.NewRequest("PUT", "/", bytes.NewBufferString(body)), path, "", x)
		if out.Code != status {
			t.Fatalf("returned %d, want %d: %s", out.Code, status, out.Body)
		}
	}
	put(`{"revision":0,"preferred_node_id":"`+id+`"}`, 404)
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.SetNodeWorkspaces(id, []string{ws.ID}) }); err != nil {
		t.Fatal(err)
	}
	put(`{"revision":0,"preferred_node_id":"`+id+`"}`, 200)
	put(`{"revision":0,"preferred_node_id":"local"}`, 409)
	put(`{"revision":1,"preferred_node_id":"local"}`, 200)
}

func TestNodeInventoryFencesMissingAndForeignGenerations(t *testing.T) {
	a := testServer(t)
	workspace, other := store.RandomID(), store.RandomID()
	nodeID, target, volume := store.RandomID(), store.RandomID(), store.RandomID()
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: nodeID}, RawSubjectPublicKeyInfo: []byte("test public key"),
		NotAfter: time.Now().Add(time.Hour)}
	deployment := store.WorkloadPlacement{ID: store.RandomID(), TargetKind: "deployment", TargetID: target, WorkspaceID: workspace, Generation: 2, NodeID: nodeID}
	disk := store.WorkloadPlacement{ID: store.RandomID(), TargetKind: "volume", TargetID: volume, WorkspaceID: workspace, Generation: 1, NodeID: nodeID}
	if err := a.store.Tx(func(tx *store.Tx) error {
		if err := tx.Save(Record{ID: workspace, Kind: "workspaces"}); err != nil {
			return err
		}
		if err := tx.PlanNode(store.Node{ID: nodeID, Name: "worker", Labels: json.RawMessage("{}")}, "digest", "", 1, 10); err != nil {
			return err
		}
		if err := tx.EnrollNode(nodeID, "digest", agent.Digest(cert.RawSubjectPublicKeyInfo), 2, cert.NotAfter.Unix()); err != nil {
			return err
		}
		for _, placement := range []store.WorkloadPlacement{deployment, disk} {
			if _, err := tx.Exec(`INSERT INTO workload_placements(id,workspace_id,target_kind,target_id,node_id,generation,state,last_observed_at)
				VALUES(?,?,?,?,?,?,'assigned',1)`, placement.ID, workspace, placement.TargetKind, placement.TargetID, nodeID, placement.Generation); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	report := func(entries []agent.InventoryEntry, status int) {
		t.Helper()
		raw, err := json.Marshal(agent.Inventory{Entries: entries})
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		a.observeNodeInventory(out, httptest.NewRequest("POST", "/inventory", bytes.NewReader(raw)), cert)
		if out.Code != status {
			t.Fatalf("inventory HTTP %d, want %d: %s", out.Code, status, out.Body)
		}
	}
	assert := func(expectedDeployment, expectedVolume bool, unexpected int) {
		t.Helper()
		if err := a.store.Tx(func(tx *store.Tx) error {
			node, err := tx.Node(nodeID)
			if err != nil {
				return err
			}
			d, err := inventoryAllowsPlacement(tx, deployment, node)
			if err != nil {
				return err
			}
			v, err := inventoryAllowsPlacement(tx, disk, node)
			if err != nil {
				return err
			}
			if d != expectedDeployment || v != expectedVolume || node.UnexpectedRuntimes != unexpected {
				t.Fatalf("deployment=%v volume=%v unexpected=%d", d, v, node.UnexpectedRuntimes)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	d := agent.InventoryEntry{Kind: "deployment", ID: target, WorkspaceID: workspace, Generation: 2, Running: true}
	v := agent.InventoryEntry{Kind: "volume", ID: volume, WorkspaceID: workspace, Generation: 1}
	assert(true, true, 0)
	report([]agent.InventoryEntry{d, v}, 204)
	assert(true, true, 0)
	report([]agent.InventoryEntry{d, d}, 400)
	d.Generation--
	v.WorkspaceID = other
	report([]agent.InventoryEntry{d, v}, 204)
	assert(false, false, 2)
	report([]agent.InventoryEntry{}, 204)
	assert(false, false, 0)
	cert.NotAfter = time.Now().Add(-time.Second)
	report([]agent.InventoryEntry{d}, 401)
}
