package server

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sammwyy/startship/internal/migrate"
	"github.com/sammwyy/startship/internal/store"
)

func TestManualGitURLRejectsEmbeddedCredentials(t *testing.T) {
	f := newRBACFixture(t)

	badURLs := []string{
		"https://user:secret@example.test/repo.git",
		"https://ghp_secret@example.test/repo.git",
		"http://user:secret@example.test/repo.git",
		"ssh://git:secret@example.test/repo.git",
		"ssh://token@example.test/repo.git",
		"file://user:secret@localhost/repo",
	}
	for _, raw := range badURLs {
		body, _ := json.Marshal(map[string]any{
			"name":         "bad-create",
			"workspace_id": f.workspace.ID,
			"git_url":      raw,
		})
		accountRequest(t, f.h, "POST", "projects", string(body), f.alice, 400)

		patch, _ := json.Marshal(map[string]any{"git_url": raw})
		accountRequest(t, f.h, "PATCH", "projects/"+f.project.ID, string(patch), f.alice, 400)
	}

	createBody, _ := json.Marshal(map[string]any{
		"name":         "clean-https",
		"workspace_id": f.workspace.ID,
		"git_url":      "https://example.test/repo.git",
		"git_token":    "separate-secret-token",
	})
	res := accountRequest(t, f.h, "POST", "projects", string(createBody), f.alice, 200)
	if strings.Contains(res.Body.String(), "separate-secret-token") {
		t.Fatalf("create project response exposed git_token: %s", res.Body.String())
	}
	created := decodeBody[apiRecord](t, res.Body.Bytes())
	if created.GitURL != "https://example.test/repo.git" || !created.HasGitToken {
		t.Fatalf("unexpected created project: git_url=%q has_git_token=%v", created.GitURL, created.HasGitToken)
	}

	sshPatch, _ := json.Marshal(map[string]any{"git_url": "ssh://git@example.test/repo.git"})
	sshRes := accountRequest(t, f.h, "PATCH", "projects/"+f.project.ID, string(sshPatch), f.alice, 200)
	updated := decodeBody[apiRecord](t, sshRes.Body.Bytes())
	if updated.GitURL != "ssh://git@example.test/repo.git" {
		t.Fatalf("unexpected ssh git_url: %q", updated.GitURL)
	}
}

func TestLegacyGitURLScrubbedAcrossViewOnlyAndReleaseSurfaces(t *testing.T) {
	f := newRBACFixture(t)
	f.assign(t, f.alice, f.bobID, "member", scopeWorkspace, f.workspace.ID, 201)

	const (
		legacyURL = "https://legacy-user:top-secret-pass@example.test/repo.git"
		cleanURL  = "https://example.test/repo.git"
	)

	if err := f.a.store.Update(f.project.ID, func(r *Record) {
		r.GitURL = legacyURL
		r.GitToken = "legacy-separate-token"
		r.Branch = "main"
	}); err != nil {
		t.Fatal(err)
	}

	legacyRelease := Record{
		ID:        randomID(),
		Kind:      "releases",
		Owner:     f.project.Owner,
		Parent:    f.project.ID,
		ProjectID: f.project.ID,
		Name:      f.project.Name,
		GitURL:    legacyURL,
		GitToken:  "legacy-separate-token",
		Branch:    "main",
		Status:    "running",
		Created:   time.Now().UTC(),
	}
	if err := f.a.store.Save(legacyRelease); err != nil {
		t.Fatal(err)
	}

	legacyApp := Record{
		ID:        randomID(),
		Kind:      "apps",
		Owner:     f.project.Owner,
		Parent:    f.project.ID,
		ProjectID: f.project.ID,
		Name:      "web",
		RootDir:   ".",
		BuildType: "static",
		Created:   time.Now().UTC(),
	}
	if err := f.a.store.Save(legacyApp); err != nil {
		t.Fatal(err)
	}
	legacyDeployment := Record{
		ID:        randomID(),
		Kind:      "deployments",
		Owner:     f.project.Owner,
		Parent:    legacyApp.ID,
		AppID:     legacyApp.ID,
		ProjectID: f.project.ID,
		ReleaseID: legacyRelease.ID,
		GitURL:    legacyURL,
		GitToken:  "legacy-separate-token",
		Status:    "running",
		Created:   time.Now().UTC(),
	}
	if err := f.a.store.Save(legacyDeployment); err != nil {
		t.Fatal(err)
	}

	assertNoSecret := func(label, body string) {
		t.Helper()
		for _, secret := range []string{"legacy-user", "top-secret-pass", "legacy-separate-token"} {
			if strings.Contains(body, secret) {
				t.Errorf("%s leaked %q in %s", label, secret, body)
			}
		}
	}

	// View-only role: project list, project detail, and project source endpoints.
	listRes := accountRequest(t, f.h, "GET", "projects?workspace_id="+f.workspace.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /projects", listRes.Body.String())
	if !strings.Contains(listRes.Body.String(), cleanURL) {
		t.Fatalf("viewer GET /projects missing scrubbed URL: %s", listRes.Body.String())
	}

	getRes := accountRequest(t, f.h, "GET", "projects/"+f.project.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /projects/:id", getRes.Body.String())
	if got := decodeBody[apiRecord](t, getRes.Body.Bytes()).GitURL; got != cleanURL {
		t.Fatalf("viewer GET /projects/:id git_url = %q, want %q", got, cleanURL)
	}

	srcRes := accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/source", "", f.bob, 200)
	assertNoSecret("viewer GET /projects/:id/source", srcRes.Body.String())
	srcBody := decodeBody[map[string]any](t, srcRes.Body.Bytes())
	if srcBody["git_url"] != cleanURL {
		t.Fatalf("viewer GET /projects/:id/source git_url = %v, want %q", srcBody["git_url"], cleanURL)
	}

	// View-only role: historical release and deployment surfaces.
	relListRes := accountRequest(t, f.h, "GET", "releases?project_id="+f.project.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /releases", relListRes.Body.String())

	relGetRes := accountRequest(t, f.h, "GET", "releases/"+legacyRelease.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /releases/:id", relGetRes.Body.String())
	if got := decodeBody[apiRecord](t, relGetRes.Body.Bytes()).GitURL; got != cleanURL {
		t.Fatalf("viewer GET /releases/:id git_url = %q, want %q", got, cleanURL)
	}

	depListRes := accountRequest(t, f.h, "GET", "deployments?project_id="+f.project.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /deployments", depListRes.Body.String())

	depGetRes := accountRequest(t, f.h, "GET", "deployments/"+legacyDeployment.ID, "", f.bob, 200)
	assertNoSecret("viewer GET /deployments/:id", depGetRes.Body.String())
	if got := decodeBody[apiRecord](t, depGetRes.Body.Bytes()).GitURL; got != cleanURL {
		t.Fatalf("viewer GET /deployments/:id git_url = %q, want %q", got, cleanURL)
	}

	// View-only role: live WebSocket snapshot payloads.
	for _, sub := range []*liveSub{
		{Topic: "workspace", WorkspaceID: f.workspace.ID},
		{Topic: "project", ProjectID: f.project.ID},
		{Topic: "release_log", ReleaseID: legacyRelease.ID},
	} {
		data, _, _, why := f.a.liveData(context.Background(), f.bobID, sub)
		if why != "" {
			t.Fatalf("liveData(%s) unexpected error: %s", sub.Topic, why)
		}
		raw, _ := json.Marshal(data)
		assertNoSecret("viewer liveData "+sub.Topic, string(raw))
	}

	// New release snapshot created from a legacy project must scrub GitURL before persisting.
	f.a.mu.Lock()
	f.a.queues["project:"+f.project.ID] = make(chan string, 10)
	f.a.mu.Unlock()

	deployRes := accountRequest(t, f.h, "POST", "projects/"+f.project.ID+"/deploy", "{}", f.alice, 202)
	assertNoSecret("POST /projects/:id/deploy", deployRes.Body.String())
	queued := decodeBody[apiRecord](t, deployRes.Body.Bytes())
	if queued.GitURL != cleanURL {
		t.Fatalf("deploy response git_url = %q, want %q", queued.GitURL, cleanURL)
	}
	storedRelease, err := f.a.store.Get(queued.ID)
	if err != nil {
		t.Fatal(err)
	}
	if storedRelease.GitURL != cleanURL {
		t.Fatalf("persisted release snapshot git_url = %q, want %q", storedRelease.GitURL, cleanURL)
	}
	newRelView := accountRequest(t, f.h, "GET", "releases/"+queued.ID, "", f.bob, 200)
	assertNoSecret("viewer GET new release", newRelView.Body.String())

	// Blueprint export must scrub legacy credentials.
	bpRes := accountRequest(t, f.h, "GET", "projects/"+f.project.ID+"/blueprint", "", f.alice, 200)
	assertNoSecret("GET /projects/:id/blueprint", bpRes.Body.String())

	// Migration discovery redaction must scrub embedded URL credentials.
	redacted := migrate.RedactPlatform(migrate.DetectedPlatform{
		Projects: []migrate.DiscoveredProject{{
			ID:       "p-1",
			Name:     "legacy",
			GitURL:   legacyURL,
			GitToken: "legacy-separate-token",
		}},
	})
	if redacted.Projects[0].GitURL != cleanURL || redacted.Projects[0].GitToken != "" {
		t.Fatalf("RedactPlatform did not scrub project source: %+v", redacted.Projects[0])
	}

	// Build Bot view must scrub any legacy credentialed URL.
	botRec := Record{
		ID:       "bb-1",
		Kind:     buildBotProjectKind,
		GitURL:   legacyURL,
		BuildBot: &store.BuildBotConfig{},
	}
	if got := buildBotProjectView(botRec, false).GitURL; got != cleanURL {
		t.Fatalf("buildBotProjectView(readonly) git_url = %q, want %q", got, cleanURL)
	}
	if got := buildBotProjectView(botRec, true).GitURL; got != cleanURL {
		t.Fatalf("buildBotProjectView(editable) git_url = %q, want %q", got, cleanURL)
	}
}
