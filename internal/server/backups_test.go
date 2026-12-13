package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/backup"
)

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}

func volumeTar(files map[string]string) []byte {
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	tw.WriteHeader(&tar.Header{Name: "./", Typeflag: tar.TypeDir, Mode: 0o755})
	for name, body := range files {
		tw.WriteHeader(&tar.Header{Name: "./" + name, Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(body))})
		io.WriteString(tw, body)
	}
	tw.Close()
	return b.Bytes()
}

type backupFixture struct {
	rbacFixture
	root     string
	calls    func() string
	restored func() map[string]string
	data     map[string]string
}

func newBackupFixture(t *testing.T) *backupFixture {
	f := &backupFixture{rbacFixture: newRBACFixture(t), root: t.TempDir(), data: map[string]string{"PG_VERSION": "17\n", "base/1": "rows"}}
	t.Setenv("STARTSHIP_BACKUP_LOCAL_ROOTS", f.root)
	var calls []string
	restored := map[string]string{}
	f.a.dockerService = func(args ...string) (string, error) {
		f.a.mu.Lock()
		calls = append(calls, strings.Join(args, " "))
		f.a.mu.Unlock()
		if args[0] == "inspect" {
			return "true \n", nil
		}
		if args[0] == "container" && len(args) > 2 && args[2] == "--format" {
			return "\"\"\n[]", nil
		}
		return "ok", nil
	}
	f.a.dockerStream = func(w io.Writer, args ...string) error {
		f.a.mu.Lock()
		calls = append(calls, strings.Join(args, " "))
		data := volumeTar(f.data)
		f.a.mu.Unlock()
		_, err := w.Write(data)
		return err
	}
	f.a.dockerInput = func(r io.Reader, args ...string) error {
		gz, err := gzip.NewReader(r)
		if err != nil {
			return err
		}
		tr := tar.NewReader(gz)
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		calls = append(calls, strings.Join(args, " "))
		for {
			h, err := tr.Next()
			if err == io.EOF {
				return nil
			}
			if err != nil {
				return err
			}
			b, _ := io.ReadAll(tr)
			if h.Typeflag == tar.TypeReg {
				restored[strings.TrimPrefix(h.Name, "./")] = string(b)
			}
		}
	}
	f.calls = func() string { f.a.mu.Lock(); defer f.a.mu.Unlock(); return strings.Join(calls, "\n") }
	f.restored = func() map[string]string {
		f.a.mu.Lock()
		defer f.a.mu.Unlock()
		out := map[string]string{}
		for k, v := range restored {
			out[k] = v
		}
		return out
	}
	return f
}

func (f *backupFixture) ws(path string) string { return "workspaces/" + f.workspace.ID + "/" + path }

func (f *backupFixture) run(t *testing.T, id string) backupRun {
	t.Helper()
	run, err := f.a.backupRun(f.workspace.ID, id)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func (f *backupFixture) service(t *testing.T, body string) Service {
	t.Helper()
	s := decodeBody[Service](t, accountRequest(t, f.h, "POST", f.ws("services"), body, f.alice, 201).Body.Bytes())
	waitFor(t, func() bool { cur, _ := getResource[Service](f.a, "services", s.ID); return cur.Status == "running" })
	return s
}

func TestBackupDestinationsValidateAndRedact(t *testing.T) {
	f := newBackupFixture(t)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)
	accountRequest(t, f.h, "GET", f.ws("backup-destinations"), "", f.bob, 403)
	accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"x","kind":"local","config":{"path":"/etc"}}`, f.alice, 400)
	accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"x","kind":"local","config":{"path":"`+f.root+`/a/../b"}}`, f.alice, 400)
	local := decodeBody[backupDestination](t, accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"Disk","kind":"local"}`, f.alice, 201).Body.Bytes())
	if local.OffHost || !strings.Contains(string(local.Config), filepath.Join(f.root, f.workspace.ID)) {
		t.Fatalf("local destination %+v", local)
	}
	accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"disk","kind":"local","config":{"path":"`+f.root+`/other"}}`, f.alice, 409)
	accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"Nested","kind":"local","config":{"path":"`+filepath.Join(f.root, f.workspace.ID, "inner")+`"}}`, f.alice, 400)
	for _, endpoint := range []string{"http://s3.example.com", "https://127.0.0.1:9000", "https://10.1.2.3", "https://localhost"} {
		accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"S3","kind":"s3","config":{"endpoint":"`+endpoint+`","bucket":"team-backups"},"credentials":{"access_key_id":"AKID","secret_access_key":"very-secret"}}`, f.alice, 400)
	}
	accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"S3","kind":"s3","config":{"endpoint":"s3.example.com","bucket":"team-backups"}}`, f.alice, 400)
	w := accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"S3","kind":"s3","config":{"endpoint":"s3.example.com","bucket":"team-backups","prefix":"/team/"},"credentials":{"access_key_id":"AKID","secret_access_key":"very-secret"}}`, f.alice, 201)
	list := accountRequest(t, f.h, "GET", f.ws("backup-destinations"), "", f.alice, 200).Body.String()
	if strings.Contains(w.Body.String()+list, "very-secret") || strings.Contains(list, "AKID") || !strings.Contains(list, `"has_credentials":true`) || !strings.Contains(list, `"prefix":"team"`) {
		t.Fatalf("credentials leaked or config not normalized: %s", list)
	}
	var sealed string
	f.a.store.DB.QueryRow("SELECT encode(ciphertext,'hex') FROM secret_versions WHERE purpose=?", backupCredentialPurpose).Scan(&sealed)
	if sealed == "" || strings.Contains(sealed, "very-secret") {
		t.Fatal("credentials not sealed")
	}
	s3 := decodeBody[backupDestination](t, w.Body.Bytes())
	accountRequest(t, f.h, "PATCH", f.ws("backup-destinations/"+s3.ID), `{"credentials":{"access_key_id":"AKID2","secret_access_key":"rotated"}}`, f.alice, 200)
	var revoked int
	f.a.store.DB.QueryRow("SELECT count(*) FROM secret_versions WHERE purpose=? AND revoked_at IS NOT NULL", backupCredentialPurpose).Scan(&revoked)
	if revoked != 1 {
		t.Fatalf("rotated credentials not revoked: %d", revoked)
	}
	accountRequest(t, f.h, "POST", f.ws("backup-destinations/"+local.ID+"/test"), "", f.alice, 202)
	waitFor(t, func() bool { d, _ := f.a.backupDestination(f.workspace.ID, local.ID); return d.VerifiedAt != nil })
	accountRequest(t, f.h, "DELETE", f.ws("backup-destinations/"+s3.ID), "", f.bob, 403)
	accountRequest(t, f.h, "DELETE", f.ws("backup-destinations/"+s3.ID), "", f.alice, 200)
}

func TestStageRestoreArchiveVerifiesExtractionInput(t *testing.T) {
	var compressed bytes.Buffer
	stats, err := backup.Compress(&compressed, bytes.NewReader(volumeTar(map[string]string{"data": "test data"})), backup.DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	raw := compressed.Bytes()
	m := backup.Manifest{
		Format: backup.Format, Version: backup.ManifestVersion, BackupID: "backup",
		Target: backup.Target{Kind: "volume"}, Adapter: "test", Consistency: backup.ConsistencyPaused,
		Archive: backup.Archive{Object: backup.ArchiveName, Format: "tar", Compression: "gzip",
			SizeBytes: int64(len(raw)), Digest: fmt.Sprintf("sha256:%x", sha256.Sum256(raw)),
			Entries: stats.Entries, UncompressedBytes: stats.UncompressedBytes},
		Encryption: backup.Encryption{Mode: "none"},
	}
	dir := t.TempDir()
	changed := bytes.Clone(raw)
	changed[4] ^= 1
	if f, err := stageRestoreArchive(dir, m, bytes.NewReader(changed)); err == nil {
		f.Close()
		t.Fatal("staged archive did not match its manifest")
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("rejected archive left staging files: %v, %v", entries, err)
	}
	f, err := stageRestoreArchive(dir, m, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if b, err := io.ReadAll(f); err != nil || !bytes.Equal(b, raw) {
		t.Fatalf("verified archive was not rewound: %v", err)
	}
}

func TestBackupRunRestoreAndImport(t *testing.T) {
	f := newBackupFixture(t)
	s := f.service(t, `{"name":"db","engine":"postgresql"}`)
	cache := f.service(t, `{"name":"cache","engine":"redis"}`)
	dest := decodeBody[backupDestination](t, accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"Disk","kind":"local"}`, f.alice, 201).Body.Bytes())
	target := decodeBody[backupTarget](t, accountRequest(t, f.h, "POST", f.ws("backup-targets"), `{"kind":"managed_service","resource_id":"`+s.ID+`"}`, f.alice, 200).Body.Bytes())
	again := decodeBody[backupTarget](t, accountRequest(t, f.h, "POST", f.ws("backup-targets"), `{"resource_id":"`+s.ID+`"}`, f.alice, 200).Body.Bytes())
	if target.ID != again.ID || !target.Available || target.Engine != "postgresql" {
		t.Fatalf("target %+v %+v", target, again)
	}
	accountRequest(t, f.h, "PUT", f.ws("backup-targets/"+target.ID+"/policy"), `{"destination_id":"`+dest.ID+`","schedule":"not cron","keep_count":3,"keep_days":7}`, f.alice, 400)
	accountRequest(t, f.h, "PUT", f.ws("backup-targets/"+target.ID+"/policy"), `{"destination_id":"`+dest.ID+`","schedule":"0 3 * * *","timezone":"Mars/Base","keep_count":3,"keep_days":7}`, f.alice, 400)
	policy := decodeBody[backupPolicy](t, accountRequest(t, f.h, "PUT", f.ws("backup-targets/"+target.ID+"/policy"), `{"destination_id":"`+dest.ID+`","schedule":"0 3 * * *","timezone":"America/Buenos_Aires","keep_count":3,"keep_days":7}`, f.alice, 200).Body.Bytes())
	if policy.NextDue == nil || policy.NextDue.In(time.FixedZone("ART", -3*3600)).Hour() != 3 || policy.Consistency != "paused" || policy.VerifyMode != "full" {
		t.Fatalf("policy %+v", policy)
	}

	start := func() string {
		r := httptest.NewRequest("POST", "/api/"+f.ws("backup-targets/"+target.ID+"/runs"), nil)
		r.Header.Set("X-Forwarded-Proto", "https")
		r.Header.Set("Idempotency-Key", "first")
		r.AddCookie(f.alice)
		w := httptest.NewRecorder()
		f.h.ServeHTTP(w, r)
		if w.Code != 202 {
			t.Fatal(w.Code, w.Body.String())
		}
		return decodeBody[map[string]string](t, w.Body.Bytes())["id"]
	}
	id := start()
	if again := start(); again != id {
		t.Fatalf("idempotency key started a second run: %s %s", id, again)
	}
	waitFor(t, func() bool { return f.run(t, id).State == "completed" })
	run := f.run(t, id)
	if run.Manifest == nil || run.Consistency != "paused" || run.VerifiedAt == nil || run.Manifest.Target.Engine != "postgresql" {
		t.Fatalf("run %+v", run)
	}
	calls := f.calls()
	if !strings.Contains(calls, "pause "+serviceContainer(s.ID)) || !strings.Contains(calls, "unpause "+serviceContainer(s.ID)) || !strings.Contains(calls, volumeName(s.VolumeID)+":/data:ro") {
		t.Fatalf("capture did not quiesce the service: %s", calls)
	}
	dir := filepath.Join(f.root, f.workspace.ID, id)
	if _, err := os.Stat(filepath.Join(dir, backup.ManifestName)); err != nil {
		t.Fatal("manifest not published", err)
	}
	m, data, closer, err := backup.OpenArtifact(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.VerifyArchive(m, data, backup.DefaultLimits); err != nil {
		t.Fatal("stored artifact does not verify offline:", err)
	}
	closer.Close()

	// Downloads need their own permission and verify offline.
	f.assign(t, f.alice, f.bobID, "contributor", scopeWorkspace, f.workspace.ID, 201)
	accountRequest(t, f.h, "GET", f.ws("backup-runs/"+id+"/download"), "", f.bob, 403)
	accountRequest(t, f.h, "POST", f.ws("restores"), `{"backup_id":"`+id+`"}`, f.bob, 403)
	bundle := accountRequest(t, f.h, "GET", f.ws("backup-runs/"+id+"/download"), "", f.alice, 200)
	bm, archive, err := backup.OpenBundle(bundle.Body)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := backup.VerifyArchive(bm, archive, backup.DefaultLimits); err != nil {
		t.Fatal(err)
	}
	data2, _, _, why := f.a.liveData(context.Background(), f.bobID, &liveSub{Topic: "backup_runs", WorkspaceID: f.workspace.ID})
	if why != "" || len(data2.(map[string]any)["runs"].([]backupRun)) != 1 {
		t.Fatal("live snapshot", why, data2)
	}
	if !(&liveSub{Topic: "restore_runs", WorkspaceID: f.workspace.ID}).relevant(Record{Kind: "restore_runs", WorkspaceID: f.workspace.ID}) {
		t.Fatal("restore topic ignores restore changes")
	}

	accountRequest(t, f.h, "POST", f.ws("backup-runs/"+id+"/verify"), "", f.alice, 202)
	accountRequest(t, f.h, "DELETE", f.ws("backup-destinations/"+dest.ID), "", f.alice, 409)

	// Restore into a mismatched engine is refused; a matching restore swaps volumes.
	accountRequest(t, f.h, "POST", f.ws("restores"), `{"backup_id":"`+id+`","service_id":"`+cache.ID+`"}`, f.alice, 400)
	oldVolume := s.VolumeID
	x := decodeBody[restoreRun](t, accountRequest(t, f.h, "POST", f.ws("restores"), `{"backup_id":"`+id+`"}`, f.alice, 202).Body.Bytes())
	waitFor(t, func() bool { cur, _ := f.a.restoreRun(f.workspace.ID, x.ID); return cur.State == "completed" })
	x, _ = f.a.restoreRun(f.workspace.ID, x.ID)
	cur, _ := getResource[Service](f.a, "services", s.ID)
	if !x.AwaitingConfirm || x.OldVolumeID != oldVolume || cur.VolumeID != x.ScratchVolumeID || cur.Status != "running" || f.restored()["PG_VERSION"] != "17\n" {
		t.Fatalf("restore %+v service %+v restored %v", x, cur, f.restored())
	}
	if prev, _ := getResource[Volume](f.a, "volumes", oldVolume); prev.Purpose != volumePurposePrevious || prev.ServiceID != "" {
		t.Fatalf("previous volume %+v", prev)
	}
	accountRequest(t, f.h, "POST", f.ws("restores"), `{"backup_id":"`+id+`"}`, f.alice, 409)
	accountRequest(t, f.h, "DELETE", "volumes/"+oldVolume, "", f.alice, 409)
	accountRequest(t, f.h, "DELETE", f.ws("backup-runs/"+id), "", f.alice, 409)
	accountRequest(t, f.h, "POST", f.ws("restores/"+x.ID+"/confirm"), "", f.alice, 200)
	if _, err := getResource[Volume](f.a, "volumes", oldVolume); err == nil || !strings.Contains(f.calls(), "volume rm "+volumeName(oldVolume)) {
		t.Fatal("previous volume not removed on confirmation")
	}

	// A fresh database rediscovers the backup from its destination.
	f.a.store.DB.Exec("DELETE FROM restore_runs")
	f.a.store.DB.Exec("DELETE FROM backup_runs")
	res := decodeBody[importResult](t, accountRequest(t, f.h, "POST", f.ws("backup-imports"), `{"destination_id":"`+dest.ID+`"}`, f.alice, 200).Body.Bytes())
	again2 := decodeBody[importResult](t, accountRequest(t, f.h, "POST", f.ws("backup-imports"), `{"destination_id":"`+dest.ID+`"}`, f.alice, 200).Body.Bytes())
	if res.Imported != 1 || again2.Imported != 0 || again2.Existing != 1 {
		t.Fatalf("import %+v %+v", res, again2)
	}
	runs, _, _ := f.a.backupRuns(f.workspace.ID, "", 10, nil)
	if len(runs) != 1 || runs[0].Trigger != "import" || runs[0].Manifest.Archive.Digest != run.Manifest.Archive.Digest {
		t.Fatalf("imported runs %+v", runs)
	}
	if err := f.a.checkBackupRun(runs[0], true); err != nil {
		t.Fatal("imported backup does not verify:", err)
	}
	accountRequest(t, f.h, "DELETE", f.ws("backup-runs/"+runs[0].ID), "", f.alice, 202)
	waitFor(t, func() bool { _, err := f.a.backupRun(f.workspace.ID, runs[0].ID); return err != nil })
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("deleted backup left objects behind", err)
	}
}

func TestBackupRetryReconcileAndRetention(t *testing.T) {
	f := newBackupFixture(t)
	s := f.service(t, `{"name":"db","engine":"postgresql"}`)
	dest := decodeBody[backupDestination](t, accountRequest(t, f.h, "POST", f.ws("backup-destinations"), `{"name":"Disk","kind":"local"}`, f.alice, 201).Body.Bytes())
	targetID, _ := f.a.ensureServiceTarget(s)
	target, _ := f.a.backupTarget(f.workspace.ID, targetID)
	if _, err := f.a.savePolicy(target, policyInput{DestinationID: dest.ID, KeepCount: 1, KeepDays: 1, Consistency: "stopped"}); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for i := 0; i < 3; i++ {
		id, _, err := f.a.enqueueBackup(f.workspace.ID, targetID, "", "schedule", "", "", "")
		if err != nil {
			t.Fatal(err)
		}
		waitFor(t, func() bool { return f.run(t, id).State == "completed" })
		f.a.store.DB.Exec("UPDATE backup_runs SET created_at=?, pinned=? WHERE id=?", time.Now().AddDate(0, 0, -10+i).Unix(), i == 0, id)
		ids = append(ids, id)
	}
	if run := f.run(t, ids[0]); run.Consistency != "stopped" || !strings.Contains(f.calls(), "stop "+serviceContainer(s.ID)) {
		t.Fatalf("stopped consistency not applied: %+v", run)
	}
	f.a.pruneBackups(f.workspace.ID, targetID)
	waitFor(t, func() bool { _, err := f.a.backupRun(f.workspace.ID, ids[1]); return err != nil })
	if _, err := f.a.backupRun(f.workspace.ID, ids[0]); err != nil {
		t.Fatal("pinned backup removed")
	}
	if _, err := f.a.backupRun(f.workspace.ID, ids[2]); err != nil {
		t.Fatal("latest backup removed")
	}

	// Transient failures retry with backoff; interrupted runs re-enter the queue.
	if _, err := f.a.store.DB.Exec(`INSERT INTO backup_runs(id,workspace_id,destination_id,target_id,target_snapshot,trigger,state,object_key,created_at,attempt)
		VALUES('r1',?,?,?,'{}','manual','uploading','r1/data.tar.gz',?,1)`, f.workspace.ID, dest.ID, targetID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	f.a.failBackup(f.run(t, "r1"), backup.TransientError{Err: io.ErrUnexpectedEOF})
	if r := f.run(t, "r1"); r.State != "queued" || r.RetryAt == nil || r.ErrorCode != "transient" {
		t.Fatalf("transient failure %+v", r)
	}
	f.a.store.DB.Exec("UPDATE backup_runs SET state='verifying', attempt=? WHERE id='r1'", backupMaxAttempts)
	f.a.failBackup(f.run(t, "r1"), backup.TransientError{Err: io.ErrUnexpectedEOF})
	if r := f.run(t, "r1"); r.State != "failed" {
		t.Fatalf("exhausted retries %+v", r)
	}
	f.a.store.DB.Exec("UPDATE backup_runs SET state='capturing', attempt=1 WHERE id='r1'")
	f.a.store.DB.Exec(`INSERT INTO restore_runs(id,workspace_id,backup_id,target_snapshot,state,actor,created_at) VALUES('x1',?,?,'{}','switching','',?)`, f.workspace.ID, ids[0], time.Now().Unix())
	f.a.reconcileBackups()
	if r := f.run(t, "r1"); r.State != "queued" || r.ErrorCode != "interrupted" {
		t.Fatalf("interrupted run %+v", r)
	}
	if x, _ := f.a.restoreRun(f.workspace.ID, "x1"); x.State != "unknown" {
		t.Fatalf("interrupted restore %+v", x)
	}
	if backupRetryDelay(1) != 30*time.Second || backupRetryDelay(20) != 30*time.Minute {
		t.Fatal("backoff not capped")
	}
}

func TestRestoreOntoCleanInstallation(t *testing.T) {
	source := newBackupFixture(t)
	s := source.service(t, `{"name":"db","engine":"postgresql"}`)
	dest := decodeBody[backupDestination](t, accountRequest(t, source.h, "POST", source.ws("backup-destinations"), `{"name":"Disk","kind":"local"}`, source.alice, 201).Body.Bytes())
	target := decodeBody[backupTarget](t, accountRequest(t, source.h, "POST", source.ws("backup-targets"), `{"resource_id":"`+s.ID+`"}`, source.alice, 200).Body.Bytes())
	run := decodeBody[backupRun](t, accountRequest(t, source.h, "POST", source.ws("backup-targets/"+target.ID+"/runs"),
		`{"destination_id":"`+dest.ID+`"}`, source.alice, 202).Body.Bytes())
	waitFor(t, func() bool { return source.run(t, run.ID).State == "completed" })

	clean := newBackupFixture(t)
	t.Setenv("STARTSHIP_BACKUP_LOCAL_ROOTS", source.root)
	empty := clean.service(t, `{"name":"empty","engine":"postgresql"}`)
	local := decodeBody[backupDestination](t, accountRequest(t, clean.h, "POST", clean.ws("backup-destinations"),
		`{"name":"Disk","kind":"local","config":`+string(dest.Config)+`}`, clean.alice, 201).Body.Bytes())
	imported := decodeBody[importResult](t, accountRequest(t, clean.h, "POST", clean.ws("backup-imports"),
		`{"destination_id":"`+local.ID+`"}`, clean.alice, 200).Body.Bytes())
	runs, _, err := clean.a.backupRuns(clean.workspace.ID, "", 10, nil)
	if err != nil || imported.Imported != 1 || len(runs) != 1 || runs[0].ID == run.ID {
		t.Fatalf("clean import: %+v (%d runs), %v", imported, len(runs), err)
	}
	restore := decodeBody[restoreRun](t, accountRequest(t, clean.h, "POST", clean.ws("restores"),
		`{"backup_id":"`+runs[0].ID+`","service_id":"`+empty.ID+`"}`, clean.alice, 202).Body.Bytes())
	waitFor(t, func() bool {
		r, _ := clean.a.restoreRun(clean.workspace.ID, restore.ID)
		return r.State == "completed"
	})
	for name, want := range source.data {
		if got := clean.restored()[name]; got != want {
			t.Errorf("restored %s = %q, want %q", name, got, want)
		}
	}
	accountRequest(t, clean.h, "POST", clean.ws("restores/"+restore.ID+"/confirm"), "", clean.alice, 200)
}

func TestBackupMCPRestrictions(t *testing.T) {
	scope := &tokenScope{mcp: true, api: false}
	ctx := context.WithValue(context.Background(), mcpCallKey{}, true)
	for _, c := range []struct {
		method, path string
		denied       bool
	}{
		{"GET", "/api/workspaces/w/backup-runs/b/download", true},
		{"POST", "/api/workspaces/w/backup-destinations", true},
		{"PATCH", "/api/workspaces/w/backup-destinations/d", true},
		{"POST", "/api/workspaces/w/backup-destinations/d/test", false},
		{"GET", "/api/workspaces/w/backup-runs", false},
		{"POST", "/api/workspaces/w/restores", false},
	} {
		r := httptest.NewRequest(c.method, c.path, nil).WithContext(ctx)
		if got := tokenDenied(r, strings.Split(strings.TrimPrefix(c.path, "/"), "/"), scope) != ""; got != c.denied {
			t.Fatalf("%s %s denied=%v", c.method, c.path, got)
		}
	}
	_ = json.Marshal
	_ = http.MethodGet
}
