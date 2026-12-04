package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/metrics"
	"github.com/sammwyy/startship/internal/store"
)

func TestObservabilityEnvironmentAccessExportsAndDenies(t *testing.T) {
	f := newRBACFixture(t)
	f.assign(t, f.alice, f.bobID, "member", scopeProject, f.project.ID, 201)
	call := func(method, url, body string, user *http.Cookie, status int) string {
		t.Helper()
		return accountRequest(t, f.h, method, url, body, user, status).Body.String()
	}
	project := "projects/" + f.project.ID
	env := decodeBody[[]environmentRead](t, []byte(call("GET", project+"/environments", "", f.bob, 200)))[0]
	if !env.TrafficView {
		t.Fatal("environment omitted allowed traffic access")
	}
	path := project + "/environments/" + env.ID
	other := decodeBody[environmentRead](t, []byte(call("POST", project+"/environments", `{"name":"Staging"}`, f.root, 200)))
	now := time.Now()
	scope := metrics.Scope{Kind: "production", ID: f.project.ID, Workspace: projectWorkspace(f.project)}
	if err := f.a.store.WriteBatch(now, metrics.Producer{}, []metrics.Sample{
		{Scope: scope, Metric: metrics.Requests, Label: "2xx", At: now.Unix(), Value: 1},
	}); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-5 * time.Minute)
	if err := f.a.store.WriteBatch(old, metrics.Producer{}, []metrics.Sample{
		{Scope: scope, Metric: metrics.CPU, At: old.Unix(), Value: 12},
	}); err != nil {
		t.Fatal(err)
	}
	result := decodeBody[metricHistory](t, []byte(call("GET", path+"/metrics", "", f.bob, 200)))
	if len(result.Points) != 2 || result.Points[1].Sum != 1 || !result.Points[1].Partial {
		t.Fatalf("history=%+v", result)
	}
	if csv := call("GET", path+"/metrics/export?format=csv", "", f.bob, 200); strings.Contains(csv, "http.requests") || !strings.Contains(csv, metrics.CPU) || !strings.HasPrefix(csv, "start_utc,") {
		t.Fatalf("export: %s", csv)
	}
	exported := decodeBody[metricHistory](t, []byte(call("GET", path+"/metrics/export?format=json", "", f.bob, 200)))
	if len(exported.Points) != 1 || exported.Points[0].Metric != metrics.CPU || exported.Points[0].Partial {
		t.Fatalf("exported history=%+v", exported)
	}
	call("GET", path+"/metrics?step=5", "", f.bob, 400)
	call("GET", project+"/environments/foreign/metrics/export", "", f.bob, 404)
	call("GET", path+"/log-streams/unknown/entries", "", f.bob, 404)
	call("GET", "system/nodes/local/metrics", "", f.bob, 403)
	call("GET", "system/observability", "", f.bob, 403)
	ver := decodeBody[environmentAccessPolicy](t, []byte(call("GET", path+"/access", "", f.root, 200))).Version
	call("PUT", path+"/access", fmt.Sprintf(`{"version":%d,"denies":[{"subject_type":"user","subject_id":%q,"permission":"traffic.view"},{"subject_type":"user","subject_id":%q,"permission":"logs.view"}]}`, ver, f.bobID, f.bobID), f.root, 200)
	call("GET", path+"/metrics/export", "", f.bob, 403)
	call("GET", path+"/log-streams", "", f.bob, 403)
	if denied := decodeBody[environmentRead](t, []byte(call("GET", path, "", f.bob, 200))); denied.TrafficView {
		t.Fatal("environment advertised denied traffic access")
	}
	call("GET", project+"/environments/"+other.ID+"/metrics", "", f.bob, 200)
	sub := &liveSub{Topic: "metrics", ProjectID: f.project.ID, EnvironmentID: env.ID}
	if _, _, why := f.a.liveAccess(f.bobID, sub); why != "forbidden" {
		t.Fatalf("live metrics after deny: %s", why)
	}
}

func TestRetainedRootLogUsesContainerName(t *testing.T) {
	f := newRBACFixture(t)
	now := time.Now()
	workspace := projectWorkspace(f.project)
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.ProductionEnvironment(f.project.ID)
		if err != nil {
			return err
		}
		if _, err := tx.SetObservabilityPolicy("workspace", workspace, store.ObservabilityPolicy{LogDays: 1, LogBytes: 4096}); err != nil {
			return err
		}
		d, err := tx.InsertDeployment(store.Deployment{ID: "release", ProjectID: f.project.ID, EnvironmentID: env.ID, Actor: f.rootID, Trigger: "manual"})
		if err != nil {
			return err
		}
		if err := tx.Save(Record{ID: "output", Kind: "deployments", Name: "API container"}); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO log_streams(id,workspace_id,environment_id,deployment_id,source,logical_key,created_at) VALUES(?,?,?,?,'runtime','.',?)", "output", workspace, env.ID, d.ID, now.Unix()); err != nil {
			return err
		}
		if _, err := tx.Exec("INSERT INTO log_chunks VALUES(?,1,?,?,2,?,0)", "output", now.UnixMilli(), now.UnixMilli(), []byte("ok")); err != nil {
			return err
		}
		streams, err := tx.LogStreams(workspace, env.ID, "", "", now, 10)
		if err != nil || len(streams) != 1 || streams[0].LogicalKey != "API container" {
			t.Fatalf("streams=%+v err=%v", streams, err)
		}
		tail, err := tx.LogTail(workspace, env.ID, "", now)
		if err != nil || len(tail) != 1 || tail[0].Output != "API container" {
			t.Fatalf("tail=%+v err=%v", tail, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestObservabilityExportSecretsAndLogRedaction(t *testing.T) {
	f := newRBACFixture(t)
	s := "system/observability"
	const token = "test-observability-token"
	payload := fmt.Sprintf(`{"minute_days":7,"hour_days":30,"log_days":7,"log_bytes":16384,"version":0,
		"export":{"endpoint":"https://collector.example","enabled":true,"include_node":true},"export_credential":%q}`, token)
	result := accountRequest(t, f.h, "PUT", s, payload, f.root, 200).Body.String()
	if strings.Contains(result, token) || !strings.Contains(result, `"has_credential":true`) {
		t.Fatalf("masked settings: %s", result)
	}
	var audit, id string
	if err := f.a.store.DB.QueryRow("SELECT detail FROM audit_log WHERE action='observability.policy.update'").Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(audit, token) || strings.Contains(audit, "collector.example") || !json.Valid([]byte(audit)) {
		t.Fatalf("unsafe audit record: %s", audit)
	}
	if err := f.a.store.DB.QueryRow("SELECT export_secret_id FROM observability_policies WHERE scope_kind='platform'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if decrypted, err := f.a.openSecret(id); err != nil || decrypted != token {
		t.Fatal("could not reopen encrypted credential")
	}
	accountRequest(t, f.h, "PUT", s, strings.ReplaceAll(payload, "https://collector", "http://collector"), f.root, 400)
	text := redactArchivedLog("Authorization: Bearer never-show password='private value' https://user:pass@example.invalid runtime-secret ordinary",
		Record{}, map[string]string{"secret": "runtime-secret"})
	for _, sensitive := range []string{"never-show", "private value", "user:pass", "runtime-secret"} {
		if strings.Contains(text, sensitive) {
			t.Fatalf("failed to redact %q", sensitive)
		}
	}
	if !strings.Contains(text, "ordinary") {
		t.Fatal("dropped non-sensitive output")
	}
}
