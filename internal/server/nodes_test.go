package server

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/catalog"
	"github.com/sammwyy/startship/internal/store"
	"github.com/sammwyy/startship/internal/version"
)

func TestLocalNodeCapacityAndVersion(t *testing.T) {
	a := testServer(t)
	a.telemetry.root = t.TempDir()
	page, err := a.nodePage("")
	if err != nil || len(page.Nodes) != 1 || page.EnrollmentEnabled {
		t.Fatalf("unexpected local inventory: %+v, %v", page, err)
	}
	node := page.Nodes[0]
	var capacity map[string]uint64
	if err := json.Unmarshal(node.Capacity, &capacity); err != nil {
		t.Fatal(err)
	}
	if node.Kind != "local" || node.Protocol != 0 || node.Version != version.Version ||
		capacity["cpus"] != uint64(runtime.NumCPU()) || capacity["memory_bytes"] == 0 || capacity["disk_free_bytes"] == 0 {
		t.Fatalf("unexpected local node version or capacity: %+v, %v", node, capacity)
	}
}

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
	a.agents = &nodeTransport{}
	a.agents.authority.Store(ca)
	a.agents.listener.Store(&agentListener{endpoint: "https://" + srv.Listener.Addr().String()})
	srv.StartTLS()
	t.Cleanup(srv.Close)
	host, _, _ := net.SplitHostPort(srv.Listener.Addr().String())
	if host != "127.0.0.1" {
		t.Fatal("expected a loopback IPv4 test listener")
	}

	plan := httptest.NewRecorder()
	a.planNode(plan, httptest.NewRequest("POST", "/", bytes.NewBufferString(`{"name":"Remote worker"}`)), "", false)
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

func TestNodeServicePinAndDelivery(t *testing.T) {
	a := testServer(t)
	a.agents = &nodeTransport{}
	a.agents.listener.Store(&agentListener{})
	ws, other, nodeID := store.RandomID(), store.RandomID(), store.RandomID()
	now := time.Now()
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: nodeID}, RawSubjectPublicKeyInfo: []byte("worker key"), NotAfter: now.Add(time.Hour)}
	if err := a.store.Tx(func(tx *store.Tx) error {
		for _, id := range []string{ws, other} {
			if err := tx.Save(Record{ID: id, Kind: "workspaces"}); err != nil {
				return err
			}
		}
		node := store.Node{ID: nodeID, Name: "worker", Labels: json.RawMessage("{}"), Generation: 1}
		if err := tx.PlanNode(node, "digest", "", 1, 10); err != nil {
			return err
		}
		if err := tx.SetNodeWorkspaces(nodeID, []string{ws}); err != nil {
			return err
		}
		if err := tx.EnrollNode(nodeID, "digest", agent.Digest(cert.RawSubjectPublicKeyInfo), 2, cert.NotAfter.Unix()); err != nil {
			return err
		}
		return tx.ObserveNode(node, now.Unix(), agent.Protocol, "test", `{"docker":true}`, "{}")
	}); err != nil {
		t.Fatal(err)
	}
	invoke := func(body any, handle func(http.ResponseWriter, *http.Request, *x509.Certificate), status int) []byte {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		handle(out, httptest.NewRequest("POST", "/", bytes.NewReader(raw)), cert)
		if out.Code != status {
			t.Fatalf("HTTP %d, want %d: %s", out.Code, status, out.Body)
		}
		return out.Body.Bytes()
	}
	engine, _ := catalog.Lookup("redis")
	s := Service{ID: store.RandomID(), WorkspaceID: ws, NodeID: nodeID, Engine: engine.ID, Definition: &engine,
		Version: engine.Versions[0], VolumeID: store.RandomID(), Config: map[string]string{"password": "fixture-secret"}}
	v := Volume{ID: s.VolumeID, WorkspaceID: ws, NodeID: nodeID, ServiceID: s.ID}
	if err := a.createRemoteService(s, v); err != store.ErrConflict {
		t.Fatalf("agent without service capability was eligible: %v", err)
	}
	invoke(agent.Inventory{Entries: []agent.InventoryEntry{}, Services: true, Archives: true}, a.observeNodeInventory, 204)
	foreign := s
	foreign.WorkspaceID = other
	if err := a.createRemoteService(foreign, v); err != store.ErrInvalidScope {
		t.Fatalf("foreign workspace could reserve service: %v", err)
	}
	if err := a.createRemoteService(s, v); err != nil {
		t.Fatal(err)
	}
	x := &access{a: a, admin: true, cache: map[string]map[string]bool{}}
	out := httptest.NewRecorder()
	a.placementAPI(out, httptest.NewRequest("GET", "/", nil), []string{"api", "services", s.ID, "placement"}, "", x)
	var placement struct {
		NodeName string `json:"node_name"`
	}
	if err := json.Unmarshal(out.Body.Bytes(), &placement); out.Code != 200 || err != nil || placement.NodeName != "worker" {
		t.Fatalf("service placement did not identify its node: HTTP %d, %v, %+v", out.Code, err, placement)
	}
	put := func(body string, status int) {
		t.Helper()
		out := httptest.NewRecorder()
		a.placementAPI(out, httptest.NewRequest("PUT", "/", bytes.NewBufferString(body)),
			[]string{"api", "services", s.ID, "placement"}, "", x)
		if out.Code != status {
			t.Fatalf("placement HTTP %d, want %d: %s", out.Code, status, out.Body)
		}
	}
	put(`{"revision":1,"preferred_node_id":"local"}`, 409)
	put(`{"revision":1,"preferred_node_id":"`+nodeID+`"}`, 200)
	put(`{"revision":1,"preferred_node_id":"`+nodeID+`"}`, 409)
	cmd, err := a.enqueueRemoteService(s, "recreate")
	if err != nil {
		t.Fatal(err)
	}
	var saved string
	if err := a.store.DB.QueryRow("SELECT payload FROM node_commands WHERE id=?", cmd.ID).Scan(&saved); err != nil || bytes.Contains([]byte(saved), []byte("fixture-secret")) {
		t.Fatalf("unexpected durable command: %v", err)
	}
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.SetNodeWorkspaces(nodeID, nil) }); err != nil {
		t.Fatal(err)
	}
	work := agent.WorkRequest{Protocol: agent.Protocol}
	if raw := invoke(work, a.nodeWork, 200); bytes.Contains(raw, []byte(cmd.ID)) {
		t.Fatal("unassigned agent received a service command")
	}
	if err := a.store.Tx(func(tx *store.Tx) error { return tx.SetNodeWorkspaces(nodeID, []string{ws}) }); err != nil {
		t.Fatal(err)
	}
	raw := invoke(work, a.nodeWork, 200)
	var received agent.Command
	if err := json.Unmarshal(raw, &received); err != nil || received.ID != cmd.ID || received.Service == nil ||
		!received.Service.CreateVolume || received.Service.VolumeID != v.ID || received.Service.Config["password"] != "fixture-secret" {
		t.Errorf("invalid service command: %v", err)
	}
	invoke(agent.Result{ID: cmd.ID, Generation: cmd.Generation, OK: true}, a.nodeResult, 204)
	if err := a.store.Tx(func(tx *store.Tx) error {
		p, err := tx.WorkloadPlacement("volume", v.ID)
		if err == nil && (p.State != "assigned" || p.NodeID != nodeID || p.WorkspaceID != ws) {
			t.Errorf("volume assignment: %+v", p)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var archive bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- a.runVolumeArchive(ctx, s, v.ID, agent.ArchiveCommand{Action: "capture"}, nil, &archive)
	}()
	for deadline := time.Now().Add(3 * time.Second); ; {
		raw := invoke(work, a.nodeWork, 200)
		if err := json.Unmarshal(raw, &received); err != nil {
			t.Fatal(err)
		}
		if received.Operation == "volume_archive" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("archive command not dispatched")
		}
		time.Sleep(10 * time.Millisecond)
	}
	result := agent.Result{ID: received.ID, Generation: received.Generation, OK: true}
	invoke(result, a.nodeResult, 409)
	upload := func(identity *x509.Certificate, status int) {
		t.Helper()
		out := httptest.NewRecorder()
		a.serveVolumeArchive(out, httptest.NewRequest("POST", "/", bytes.NewBufferString("archive bytes")), identity, received.ID+"/capture")
		if out.Code != status {
			t.Fatalf("archive HTTP %d, want %d: %s", out.Code, status, out.Body)
		}
	}
	expired := *cert
	expired.NotAfter = now.Add(-time.Second)
	upload(&expired, 403)
	upload(cert, 204)
	upload(cert, 403)
	invoke(result, a.nodeResult, 204)
	select {
	case err := <-done:
		if err != nil || archive.String() != "archive bytes" {
			t.Fatalf("archive transfer: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("archive command did not complete")
	}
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

func TestNodeUpgradeAuthorizationAndDelivery(t *testing.T) {
	a := testServer(t)
	a.agents = &nodeTransport{}
	a.agents.listener.Store(&agentListener{})
	pub, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(agent.UpgradeKeyEnv, base64.StdEncoding.EncodeToString(pub))
	nodeID := store.RandomID()
	now := time.Now()
	cert := &x509.Certificate{Subject: pkix.Name{CommonName: nodeID}, RawSubjectPublicKeyInfo: pub, NotAfter: now.Add(time.Hour)}
	manifest := agent.UpgradeManifest{FromVersion: "v0.18.0", FromProtocol: agent.OldestProtocol, Version: "v0.19.0", Protocol: agent.Protocol,
		Architecture: "amd64", URL: "https://downloads.example.com/agent", SHA256: agent.Digest([]byte("agent")), Size: 5}
	if err := a.store.Tx(func(tx *store.Tx) error {
		node := store.Node{ID: nodeID, Name: "worker", Labels: json.RawMessage("{}"), Generation: 1}
		if err := tx.PlanNode(node, "digest", "", 1, 10); err != nil {
			return err
		}
		if err := tx.EnrollNode(node.ID, "digest", agent.Digest(pub), 2, cert.NotAfter.Unix()); err != nil {
			return err
		}
		return tx.ObserveNode(node, now.Unix(), manifest.FromProtocol, manifest.FromVersion, `{"os":"linux","architecture":"amd64"}`, "{}")
	}); err != nil {
		t.Fatal(err)
	}
	post := func(value any) (*httptest.ResponseRecorder, *http.Request) {
		t.Helper()
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return httptest.NewRecorder(), httptest.NewRequest("POST", "/", bytes.NewReader(raw))
	}
	send := func(upgrade bool, status int) *httptest.ResponseRecorder {
		t.Helper()
		raw, _ := json.Marshal(manifest)
		out, req := post(agent.UpgradeEnvelope{Manifest: raw, Signature: ed25519.Sign(private, raw)})
		x := &access{a: a, cache: map[string]map[string]bool{"/": {"nodes.upgrade": upgrade}}}
		a.nodesAPI(out, req, []string{"api", "system", "nodes", nodeID, "upgrade"}, "", x)
		if out.Code != status {
			t.Fatalf("upgrade HTTP %d, want %d: %s", out.Code, status, out.Body)
		}
		return out
	}
	send(false, 403)
	send(true, 409)
	out, req := post(agent.Inventory{Entries: []agent.InventoryEntry{}, UpgradeKeyID: agent.Digest(pub)})
	a.observeNodeInventory(out, req, cert)
	if out.Code != 204 {
		t.Fatalf("inventory HTTP %d: %s", out.Code, out.Body)
	}
	send(true, 202)
	send(true, 409)
	out, req = post(agent.WorkRequest{Protocol: agent.Protocol})
	a.nodeWork(out, req, cert)
	var command agent.Command
	if err := json.Unmarshal(out.Body.Bytes(), &command); err != nil || command.ID != "" {
		t.Fatalf("mismatched protocol received command: %s", out.Body)
	}
	out, req = post(agent.WorkRequest{Protocol: agent.OldestProtocol})
	a.nodeWork(out, req, cert)
	if err := json.Unmarshal(out.Body.Bytes(), &command); err != nil || command.Operation != "upgrade" || command.Upgrade == nil {
		t.Fatalf("compatible worker did not receive upgrade: %s", out.Body)
	}
	for range 2 {
		out, req = post(agent.Result{ID: command.ID, Generation: command.Generation, OK: true})
		a.nodeResult(out, req, cert)
		if out.Code != 204 {
			t.Fatalf("result HTTP %d: %s", out.Code, out.Body)
		}
	}
}
