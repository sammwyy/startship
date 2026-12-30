package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/sammwyy/startship/internal/store"
)

func signedProjectWebhook(t *testing.T, h http.Handler, projectID, event, delivery, payload, secret string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/webhooks/github/"+projectID, strings.NewReader(payload))
	req.Header.Set("X-GitHub-Event", event)
	if delivery != "" {
		req.Header.Set("X-GitHub-Delivery", delivery)
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(payload))
	req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

func getProjectSourceStatus(t *testing.T, h http.Handler, projectID string, cookie *http.Cookie) (map[string]any, projectGitHubPushStatus, string) {
	t.Helper()
	w := accountRequest(t, h, "GET", "projects/"+projectID+"/source", "", cookie, 200)
	raw := w.Body.String()
	var body struct {
		PushStatus projectGitHubPushStatus `json:"push_status"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode source response: %v (%s)", err, raw)
	}
	var generic map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &generic); err != nil {
		t.Fatalf("decode generic source response: %v", err)
	}
	return generic, body.PushStatus, raw
}

func TestProjectSourceWebhookURL(t *testing.T) {
	f := newRBACFixture(t)
	f.a.setDashboardDomain("panel.example.com")
	data, _, _ := getProjectSourceStatus(t, f.h, f.project.ID, f.alice)
	if got, want := data["webhook_url"], "https://panel.example.com/api/webhooks/github/"+f.project.ID; got != want {
		t.Fatalf("legacy webhook URL = %q, want %q", got, want)
	}
	f.a.setPublicWebhookURL("https://hooks.example.com")
	data, _, _ = getProjectSourceStatus(t, f.h, f.project.ID, f.alice)
	if got, want := data["webhook_url"], "https://hooks.example.com/_public/webhooks/github/"+f.project.ID; got != want {
		t.Fatalf("public webhook URL = %q, want %q", got, want)
	}
}

func TestProjectGitHubPushStatusDecisionsAndNoPayloadExposure(t *testing.T) {
	f := newRBACFixture(t)
	project := f.project
	project.GitURL = "https://github.com/org/demo.git"
	project.Branch = "main"
	project.AutoDeploy = true
	project.WebhookSecret = "webhook-secret-123"
	project.WebhookFilters = &store.WebhookFilters{
		IncludePaths: []string{"apps/web/**"},
	}
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}

	queue := make(chan string, 8)
	deploymentChannels(f.a)["project:"+project.ID] = queue

	// 1. Before any push arrives, missing evidence is distinguished honestly.
	_, status, _ := getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Evidence != "none" || status.MissingReason != "no_recorded_push" || status.DeliveryChannel != "webhook" {
		t.Fatalf("expected honest no_recorded_push state, got %+v", status)
	}
	if status.Latest != nil || status.PendingDelivery != nil {
		t.Fatalf("expected nil latest and pending before any push, got %+v", status)
	}

	// 2. Branch mismatch explains why the push did not deploy and does not enqueue.
	secretNote := "TOP-SECRET-COMMIT-BODY-DO-NOT-LEAK"
	branchPayload := `{"ref":"refs/heads/feature/login","after":"1111111222222233333333444444445555555566","head_commit":{"id":"1111111222222233333333444444445555555566","message":"` + secretNote + `","modified":["apps/web/index.tsx"]},"commits":[{"id":"1111111222222233333333444444445555555566","message":"` + secretNote + `","modified":["apps/web/index.tsx"]}]}`
	w := signedProjectWebhook(t, f.h, project.ID, "push", "del-branch-1", branchPayload, project.WebhookSecret)
	if w.Code != 200 {
		t.Fatalf("branch mismatch webhook status = %d: %s", w.Code, w.Body.String())
	}
	if len(queue) != 0 {
		t.Fatal("branch mismatch should not enqueue a deployment")
	}
	_, status, raw := getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Evidence != "recorded" || status.Latest == nil {
		t.Fatalf("expected recorded decision, got %+v", status)
	}
	if status.Latest.Outcome != "skipped" || status.Latest.ReasonCode != "branch_mismatch" {
		t.Fatalf("expected skipped/branch_mismatch, got %+v", status.Latest)
	}
	if status.Latest.Branch != "feature/login" || !strings.Contains(status.Latest.Detail, "main") {
		t.Fatalf("expected branch mismatch detail mentioning main, got %+v", status.Latest)
	}
	if strings.Contains(raw, secretNote) || strings.Contains(raw, `"commits"`) || strings.Contains(raw, `"head_commit"`) || strings.Contains(raw, `"payload"`) {
		t.Fatalf("source status leaked raw webhook payload: %s", raw)
	}

	// 3. Path filter mismatch on the right branch explains which path filter skipped it.
	pathPayload := `{"ref":"refs/heads/main","after":"2222222333333344444444555555556666666677","head_commit":{"id":"2222222333333344444444555555556666666677","message":"docs update","modified":["docs/readme.md"]},"commits":[{"id":"2222222333333344444444555555556666666677","message":"docs update","modified":["docs/readme.md"]}]}`
	w = signedProjectWebhook(t, f.h, project.ID, "push", "del-path-1", pathPayload, project.WebhookSecret)
	if w.Code != 200 {
		t.Fatalf("path mismatch webhook status = %d: %s", w.Code, w.Body.String())
	}
	if len(queue) != 0 {
		t.Fatal("path filter mismatch should not enqueue a deployment")
	}
	_, status, raw = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Latest == nil || status.Latest.Outcome != "skipped" || status.Latest.ReasonCode != "path_filter" {
		t.Fatalf("expected skipped/path_filter, got %+v", status.Latest)
	}
	if !strings.Contains(status.Latest.Detail, "apps/web/**") {
		t.Fatalf("expected path filter detail mentioning apps/web/**, got %+v", status.Latest)
	}
	if strings.Contains(raw, "docs/readme.md") || strings.Contains(raw, "docs update") {
		t.Fatalf("source status leaked commit message or changed file list: %s", raw)
	}

	// 4. Commit skip marker explains the skip without exposing the full commit message.
	skipPayload := `{"ref":"refs/heads/main","after":"3333333444444455555555666666667777777788","head_commit":{"id":"3333333444444455555555666666667777777788","message":"chore: bump [skip ci] ` + secretNote + `","modified":["apps/web/app.tsx"]}}`
	w = signedProjectWebhook(t, f.h, project.ID, "push", "del-skip-1", skipPayload, project.WebhookSecret)
	if w.Code != 200 {
		t.Fatalf("skip marker webhook status = %d: %s", w.Code, w.Body.String())
	}
	_, status, raw = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Latest == nil || status.Latest.Outcome != "skipped" || status.Latest.ReasonCode != "skip_marker" {
		t.Fatalf("expected skipped/skip_marker, got %+v", status.Latest)
	}
	if strings.Contains(raw, secretNote) {
		t.Fatalf("skip marker status leaked commit message: %s", raw)
	}

	// 5. Auto-deploy disabled explains why an otherwise matching push did not deploy.
	project.AutoDeploy = false
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	matchPayload := `{"ref":"refs/heads/main","after":"4444444555555566666666777777778888888899","head_commit":{"id":"4444444555555566666666777777778888888899","message":"ship it","modified":["apps/web/app.tsx"]}}`
	w = signedProjectWebhook(t, f.h, project.ID, "push", "del-autodeploy-1", matchPayload, project.WebhookSecret)
	if w.Code != 200 {
		t.Fatalf("auto-deploy disabled webhook status = %d: %s", w.Code, w.Body.String())
	}
	_, status, _ = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Latest == nil || status.Latest.Outcome != "skipped" || status.Latest.ReasonCode != "auto_deploy_disabled" {
		t.Fatalf("expected skipped/auto_deploy_disabled, got %+v", status.Latest)
	}

	// 6. Re-enabling auto-deploy queues a deployment and records the queued decision.
	project.AutoDeploy = true
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}
	w = signedProjectWebhook(t, f.h, project.ID, "push", "del-queued-1", matchPayload, project.WebhookSecret)
	if w.Code != 202 {
		t.Fatalf("matching push webhook status = %d: %s", w.Code, w.Body.String())
	}
	var queuedID string
	select {
	case queuedID = <-queue:
	case <-time.After(time.Second):
		t.Fatal("matching push did not enqueue deployment")
	}
	_, status, _ = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Latest == nil || status.Latest.Outcome != "queued" || status.Latest.ReasonCode != "queued" {
		t.Fatalf("expected queued decision, got %+v", status.Latest)
	}
	if status.Latest.DeploymentID != queuedID || status.Latest.DeploymentsCount != 1 {
		t.Fatalf("expected deployment_id %q and count 1, got %+v", queuedID, status.Latest)
	}
	if status.Latest.CommitSHA != "4444444555555566666666777777778888888899" {
		t.Fatalf("unexpected commit sha: %+v", status.Latest)
	}
}

func TestProjectGitHubPushStatusGitHubAppPendingUnavailableAndPermissions(t *testing.T) {
	f := newRBACFixture(t)
	gh := newFakeGitHub(t, f.a)
	configureGitHubApp(t, f)
	ws := f.workspace.ID
	_, w := connectGitHub(t, f, ws, f.root)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("connect failed: %d %s", w.Code, w.Body.String())
	}
	integ := decodeBody[struct {
		Integrations []githubIntegration `json:"integrations"`
	}](t, accountRequest(t, f.h, "GET", "workspaces/"+ws+"/integrations", "", f.root, 200).Body.Bytes()).Integrations[0]

	// Bind project to the GitHub App repository.
	accountRequest(t, f.h, "PUT", "projects/"+f.project.ID+"/source",
		`{"integration_id":"`+integ.ID+`","repository_id":30}`, f.root, 200)
	project, err := f.a.store.Get(f.project.ID)
	if err != nil {
		t.Fatal(err)
	}
	project.Branch = "trunk"
	project.AutoDeploy = true
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}

	// Permissions: caller without project.view cannot read source status (hidden as 404).
	accountRequest(t, f.h, "GET", "projects/"+project.ID+"/source", "", f.bob, 404)

	// Ingest a signed GitHub App push delivery without running the dispatcher yet:
	// status must show pending_delivery (delivery arrived at GitHub App webhook, waiting to be processed).
	secret := "fixture-webhook-secret"
	payload := `{"ref":"refs/heads/feature/api","after":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","installation":{"id":20},"repository":{"id":30,"full_name":"my-org/private"}}`
	signedGitHubDelivery(t, f.h, "push", "gh-app-del-1", payload, secret)

	_, status, raw := getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.DeliveryChannel != "github_app" {
		t.Fatalf("expected github_app channel, got %+v", status)
	}
	if status.PendingDelivery == nil || status.PendingDelivery.State != "queued" || status.PendingDelivery.DeliveryID != "gh-app-del-1" {
		t.Fatalf("expected queued pending_delivery before dispatcher runs, got %+v", status)
	}
	if status.Evidence != "pending_delivery" {
		t.Fatalf("expected pending_delivery evidence before processing, got %+v", status)
	}
	if strings.Contains(raw, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa") || strings.Contains(raw, `"payload"`) {
		t.Fatalf("pending delivery leaked payload contents: %s", raw)
	}

	// Process deliveries: now the project-specific branch mismatch decision is recorded.
	f.a.processGitHubDeliveries(context.Background())
	_, status, _ = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Evidence != "recorded" || status.PendingDelivery != nil || status.Latest == nil {
		t.Fatalf("expected recorded decision after processing, got %+v", status)
	}
	if status.Latest.Source != "github_app" || status.Latest.Outcome != "skipped" || status.Latest.ReasonCode != "branch_mismatch" {
		t.Fatalf("expected github_app skipped/branch_mismatch, got %+v", status.Latest)
	}

	// Losing repository access marks source unavailable when no push is recorded (or clears stale evidence if source changes).
	gh.repos = nil
	signedGitHubDelivery(t, f.h, "installation_repositories", "gh-app-del-2", `{"action":"removed","installation":{"id":20}}`, secret)
	f.a.processGitHubDeliveries(context.Background())
	// Clear recorded push to verify unavailable missing_reason.
	if _, err := f.a.store.DB.Exec("DELETE FROM project_github_pushes WHERE project_id=?", project.ID); err != nil {
		t.Fatal(err)
	}
	_, status, _ = getProjectSourceStatus(t, f.h, project.ID, f.root)
	if status.Evidence != "none" || status.MissingReason != "source_unavailable" {
		t.Fatalf("expected source_unavailable missing reason, got %+v", status)
	}
}

func TestLiveProjectSourceTopicAndPermissions(t *testing.T) {
	f := newRBACFixture(t)
	project := f.project
	project.GitURL = "https://github.com/org/live-demo.git"
	project.Branch = "main"
	project.AutoDeploy = true
	project.WebhookSecret = "live-secret"
	if err := f.a.store.Save(project); err != nil {
		t.Fatal(err)
	}

	srv := httptest.NewServer(f.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	dial := func(cookie *http.Cookie) *websocket.Conn {
		headers := http.Header{"Origin": []string{srv.URL}, "Cookie": []string{cookie.String()}}
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/api/live", &websocket.DialOptions{HTTPHeader: headers})
		if err != nil {
			t.Fatal(err)
		}
		var ready map[string]any
		if err := wsjson.Read(ctx, c, &ready); err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Bob lacks project.view permission -> WS subscribe must return an error, not a snapshot.
	bobConn := dial(f.bob)
	defer bobConn.CloseNow()
	if err := wsjson.Write(ctx, bobConn, map[string]any{"type": "subscribe", "id": "s-bob", "topic": "project_source", "project_id": project.ID}); err != nil {
		t.Fatal(err)
	}
	var bobMsg map[string]any
	if err := wsjson.Read(ctx, bobConn, &bobMsg); err != nil {
		t.Fatal(err)
	}
	if bobMsg["type"] != "error" {
		t.Fatalf("expected error for unauthorized project_source subscribe, got %+v", bobMsg)
	}

	// Root has project.source -> receives initial snapshot, then receives live update when push arrives (no polling).
	rootConn := dial(f.root)
	defer rootConn.CloseNow()
	if err := wsjson.Write(ctx, rootConn, map[string]any{"type": "subscribe", "id": "s-root", "topic": "project_source", "project_id": project.ID}); err != nil {
		t.Fatal(err)
	}
	var snap struct {
		Type string `json:"type"`
		Data struct {
			PushStatus projectGitHubPushStatus `json:"push_status"`
		} `json:"data"`
	}
	if err := wsjson.Read(ctx, rootConn, &snap); err != nil {
		t.Fatal(err)
	}
	if snap.Type != "snapshot" || snap.Data.PushStatus.Evidence != "none" {
		t.Fatalf("expected initial none snapshot, got %+v", snap)
	}

	payload := `{"ref":"refs/heads/dev","after":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"}`
	w := signedProjectWebhook(t, f.h, project.ID, "push", "live-del-1", payload, project.WebhookSecret)
	if w.Code != 200 {
		t.Fatalf("webhook failed: %d %s", w.Code, w.Body.String())
	}

	var update struct {
		Type string `json:"type"`
		Data struct {
			PushStatus projectGitHubPushStatus `json:"push_status"`
		} `json:"data"`
	}
	if err := wsjson.Read(ctx, rootConn, &update); err != nil {
		t.Fatal(err)
	}
	if update.Type != "snapshot" || update.Data.PushStatus.Latest == nil || update.Data.PushStatus.Latest.ReasonCode != "branch_mismatch" {
		t.Fatalf("expected live project_source update with branch_mismatch, got %+v", update)
	}
}
