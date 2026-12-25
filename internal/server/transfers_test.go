package server

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sammwyy/startship/internal/recipes"
	"github.com/sammwyy/startship/internal/store"
)

func TestTransferVolumeCheckBusyThenFreed(t *testing.T) {
	f := newRBACFixture(t)
	ws := f.workspace.ID
	service := Service{ID: "check-db", WorkspaceID: ws, Name: "postgresql", VolumeID: "check-data"}
	volume := Volume{ID: service.VolumeID, WorkspaceID: ws, Name: "db-data", ServiceID: service.ID}
	if err := f.a.saveService(service); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(volume); err != nil {
		t.Fatal(err)
	}
	busy, copying := true, false
	const shortID = "abcdef012345"
	f.a.dockerService = func(args ...string) (string, error) {
		switch {
		case slices.Equal(args, []string{"ps", "-q", "--filter", "volume=" + volumeName(volume.ID)}):
			if busy {
				return shortID + "\n", nil
			}
			return "\n", nil
		case len(args) == 6 && args[0] == "container" && args[1] == "inspect" && args[5] == shortID:
			return fmt.Sprintf(`[%q,"true",%q,null,null,null]`, shortID+"abcdef", service.ID), nil
		case copying && len(args) == 3 && args[0] == "volume" && (args[1] == "inspect" || args[1] == "create"):
			return "", nil
		default:
			t.Fatalf("unexpected Docker command %v", args)
			return "", nil
		}
	}
	var copies int
	f.a.dockerStream = func(_ io.Writer, args ...string) error {
		if !copying || !slices.Contains(args, volumeName(volume.ID)+":/source:ro") {
			t.Fatalf("unexpected copy command %v", args)
		}
		copies++
		return nil
	}
	in := transferInput{Resource: transferRef{"services", service.ID}}
	run := func(op string, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(in)
		return accountRequest(t, f.h, "POST", "transfers/"+op, string(body), f.root, status).Body.Bytes()
	}
	in.PlanID = decodeBody[struct {
		PlanID string `json:"plan_id"`
	}](t, run("plan", 200)).PlanID
	check := func(status string, workloads []transferResource) {
		t.Helper()
		got := decodeBody[struct {
			PlanID  string                `json:"plan_id"`
			Volumes []transferVolumeCheck `json:"volumes"`
		}](t, run("volume-check", 200))
		if len(got.Volumes) != 1 || got.PlanID != in.PlanID {
			t.Fatalf("unexpected volume check: %+v", got)
		}
		v := got.Volumes[0]
		if v.Kind != "volumes" || v.ID != volume.ID || v.Name != volume.Name || v.Status != status ||
			v.Workloads == nil || !slices.Equal(v.Workloads, workloads) || v.UnlistedWorkloads != 0 {
			t.Fatalf("unexpected volume check: %+v", v)
		}
	}
	check("busy", []transferResource{{transferRef{"services", service.ID}, service.Name}})
	in.Destination = f.a.store.List("workspaces", f.bobID)[0].ID
	if body := run("copy", 409); !strings.Contains(string(body), "stop workloads using the selected volumes") {
		t.Fatalf("expected authoritative busy conflict, got %s", body)
	}
	busy = false
	check("idle", nil)
	copying = true
	run("copy", 200)
	if copies != 1 {
		t.Fatalf("expected one copy after freeing volume; got %d", copies)
	}
}

func TestTransferVolumeCheckVisibilityAndUnknown(t *testing.T) {
	f := newRBACFixture(t)
	ws := f.workspace.ID
	role := decodeBody[Role](t, accountRequest(t, f.h, "POST", "roles",
		`{"name":"Volume manager","permissions":["services.manage"]}`, f.root, 200).Body.Bytes())
	f.assign(t, f.root, f.bobID, role.ID, scopeWorkspace, ws, 201)
	volume := Volume{ID: "shared-data", WorkspaceID: ws, Name: "shared-data"}
	if err := f.a.saveVolume(volume); err != nil {
		t.Fatal(err)
	}
	hidden := Record{ID: "restricted-app", Kind: "apps", Parent: f.project.ID, ProjectID: f.project.ID, Name: "Private application"}
	if err := f.a.store.Save(hidden); err != nil {
		t.Fatal(err)
	}
	foreign := Service{ID: "other-workspace-db", Name: "Private foreign service", WorkspaceID: f.a.store.List("workspaces", f.rootID)[0].ID}
	if err := f.a.saveService(foreign); err != nil {
		t.Fatal(err)
	}
	const shortID, fullID = "012345abcdef", "012345abcdef9999"
	if err := f.a.store.Save(Record{
		ID: "compose-deployment", Kind: "deployments", Parent: hidden.ID, AppID: hidden.ID,
		ProjectID: f.project.ID, BuildType: "compose", Container: fullID,
	}); err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"resource":{"kind":"volumes","id":%q}}`, volume.ID)
	for _, tc := range []struct {
		name, ps, inspect, status string
		psError, inspectError     bool
		unlisted                  int
		canSeeProject             bool
	}{
		{name: "idle", status: "idle"},
		{name: "visible project", ps: shortID, inspect: fmt.Sprintf(`[%q,"true",null,null,%q,null]`, fullID, hidden.ID), status: "busy", canSeeProject: true},
		{name: "visible Compose project", ps: shortID, inspect: fmt.Sprintf(`[%q,null,null,null,null,"startship-env-test"]`, fullID), status: "busy", canSeeProject: true},
		{name: "restricted project", ps: shortID, inspect: fmt.Sprintf(`[%q,"true",null,null,%q,null]`, fullID, hidden.ID), status: "busy", unlisted: 1},
		{name: "other workspace", ps: shortID, inspect: fmt.Sprintf(`[%q,"true",%q,null,null,null]`, fullID, foreign.ID), status: "busy", unlisted: 1},
		{name: "unmanaged", ps: shortID, inspect: fmt.Sprintf(`[%q,null,null,null,null,null]`, fullID), status: "busy", unlisted: 1},
		{name: "inspect failed", ps: shortID, inspectError: true, status: "busy", unlisted: 1},
		{name: "ps failed", ps: shortID, psError: true, status: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.a.dockerService = func(args ...string) (string, error) {
				switch {
				case slices.Equal(args, []string{"ps", "-q", "--filter", "volume=" + volumeName(volume.ID)}):
					if tc.psError {
						return tc.ps, fmt.Errorf("private Docker error")
					}
					return tc.ps, nil
				case len(args) == 6 && args[0] == "container" && args[1] == "inspect" && args[5] == shortID && !tc.psError:
					if tc.inspectError {
						return "", fmt.Errorf("private Docker error")
					}
					return tc.inspect, nil
				default:
					t.Fatalf("unexpected Docker command %v", args)
					return "", nil
				}
			}
			cookie := f.bob
			var workloads []transferResource
			if tc.canSeeProject {
				cookie = f.root
				workloads = []transferResource{{transferRef{"projects", f.project.ID}, f.project.Name}}
			}
			res := accountRequest(t, f.h, "POST", "transfers/volume-check", body, cookie, 200).Body
			got := decodeBody[struct{ Volumes []transferVolumeCheck }](t, res.Bytes())
			if len(got.Volumes) != 1 || got.Volumes[0].Status != tc.status || !slices.Equal(got.Volumes[0].Workloads, workloads) ||
				got.Volumes[0].UnlistedWorkloads != tc.unlisted {
				t.Fatalf("unexpected volume check: %s", res)
			}
			privateValues := []string{shortID, hidden.ID, hidden.Name, foreign.ID, foreign.Name, "private Docker error"}
			if !tc.canSeeProject {
				privateValues = append(privateValues, f.project.ID, f.project.Name)
			}
			for _, private := range privateValues {
				if strings.Contains(res.String(), private) {
					t.Fatalf("leaked %q in %s", private, res)
				}
			}
		})
	}
}

func TestTransferVolumeCheckMountedProjectActivity(t *testing.T) {
	f := newRBACFixture(t)
	v := Volume{ID: "project-data", WorkspaceID: f.workspace.ID, Name: "Project data", ProjectID: f.project.ID, MountPath: "/data"}
	if err := f.a.saveVolume(v); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Save(Record{ID: "queued", Kind: "releases", ProjectID: f.project.ID, Status: "queued"}); err != nil {
		t.Fatal(err)
	}
	f.a.dockerService = func(args ...string) (string, error) {
		if !slices.Equal(args, []string{"ps", "-q", "--filter", "volume=" + volumeName(v.ID)}) {
			t.Fatalf("unexpected Docker command %v", args)
		}
		return "", nil
	}
	body := fmt.Sprintf(`{"resource":{"kind":"volumes","id":%q},"include":[]}`, v.ID)
	res := accountRequest(t, f.h, "POST", "transfers/volume-check", body, f.root, 200).Body
	got := decodeBody[struct{ Volumes []transferVolumeCheck }](t, res.Bytes())
	want := []transferResource{{transferRef{"projects", f.project.ID}, f.project.Name}}
	if len(got.Volumes) != 1 || got.Volumes[0].Status != "busy" ||
		!slices.Equal(got.Volumes[0].Workloads, want) || got.Volumes[0].UnlistedWorkloads != 0 {
		t.Fatalf("unexpected volume check: %s", res)
	}
}

func TestTransferVolumeCheckSelection(t *testing.T) {
	f := newRBACFixture(t)
	ws := f.workspace.ID
	app := recipeApp{ID: "check-forgejo", WorkspaceID: ws, Name: "Forgejo", Recipe: recipes.Recipe{Volumes: []string{"data"}}}
	if err := f.a.saveRecipeApp(app); err != nil {
		t.Fatal(err)
	}
	volume := Volume{ID: "check-db-data", WorkspaceID: ws, Name: "Database data"}
	if err := f.a.saveVolume(volume); err != nil {
		t.Fatal(err)
	}
	for _, s := range []Service{
		{ID: "check-db", WorkspaceID: ws, Name: "Database", VolumeID: volume.ID},
		{ID: "check-agent", WorkspaceID: ws, Name: "Agent", NodeID: "agent"},
	} {
		if err := f.a.saveService(s); err != nil {
			t.Fatal(err)
		}
	}
	var checked []string
	f.a.dockerService = func(args ...string) (string, error) {
		switch {
		case len(args) == 4 && slices.Equal(args[:3], []string{"ps", "-q", "--filter"}):
			checked = append(checked, strings.TrimPrefix(args[3], "volume="))
			if args[3] == "volume="+recipeVolume(app.ID, "data") {
				return "111111111111\n222222222222\n", nil
			}
			return "", nil
		case len(args) == 6 && args[0] == "container" && args[1] == "inspect":
			return fmt.Sprintf(`[%q,"true",null,%q,null,null]`, args[5]+"abc", app.ID), nil
		default:
			t.Fatalf("unexpected Docker command %v", args)
			return "", nil
		}
	}
	run := func(in transferInput, cookie *http.Cookie, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(in)
		return accountRequest(t, f.h, "POST", "transfers/volume-check", string(body), cookie, status).Body.Bytes()
	}
	in := transferInput{Resource: transferRef{"apps", app.ID}, Include: &[]transferRef{}}
	f.assign(t, f.root, f.bobID, "member", scopeWorkspace, ws, 201)
	run(in, f.bob, 403)
	in.PlanID = "stale"
	run(in, f.root, 409)
	in.PlanID = ""
	in.Include = &[]transferRef{{"services", "check-agent"}}
	run(in, f.root, 409)
	in.Include = &[]transferRef{{"volumes", volume.ID}}
	run(in, f.root, 409)
	if len(checked) != 0 {
		t.Fatalf("invalid requests inspected %v", checked)
	}
	in.Include = &[]transferRef{{"services", "check-db"}}
	got := decodeBody[struct{ Volumes []transferVolumeCheck }](t, run(in, f.root, 200))
	if len(got.Volumes) != 1 || !slices.Equal(checked, []string{recipeVolume(app.ID, "data")}) {
		t.Fatalf("unexpected selected volumes: %+v, %v", got, checked)
	}
	v := got.Volumes[0]
	if v.Kind != "apps" || v.ID != app.ID || v.Name != "Forgejo (data)" || v.VolumeKey != "data" ||
		v.Status != "busy" || !slices.Equal(v.Workloads, []transferResource{{transferRef{"apps", app.ID}, app.Name}}) || v.UnlistedWorkloads != 0 {
		t.Fatalf("unexpected app volume: %+v", v)
	}
	checked = nil
	in.Include = &[]transferRef{{"services", "check-db"}, {"volumes", volume.ID}}
	got = decodeBody[struct{ Volumes []transferVolumeCheck }](t, run(in, f.root, 200))
	if len(got.Volumes) != 2 || !slices.Equal(checked, []string{recipeVolume(app.ID, "data"), volumeName(volume.ID)}) {
		t.Fatalf("unexpected selected volumes: %+v, %v", got, checked)
	}
	in = transferInput{Resource: transferRef{"projects", f.second.ID}, Include: &[]transferRef{}}
	if got := decodeBody[struct{ Volumes []transferVolumeCheck }](t, run(in, f.root, 200)); got.Volumes == nil || len(got.Volumes) != 0 {
		t.Fatalf("expected empty volumes list: %+v", got)
	}
}

func TestWorkspaceTransferGraphCopyAndMove(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.bobID)[0]
	f.a.dockerService = func(args ...string) (string, error) { return "", nil }
	var copies [][]string
	f.a.dockerStream = func(_ io.Writer, args ...string) error {
		copies = append(copies, args)
		return nil
	}
	s := Service{ID: "db", WorkspaceID: f.workspace.ID, Name: "db", VolumeID: "data", ExternalPort: 15432, Status: "running", Container: "real-db"}
	f.a.saveConnection(Connection{ID: "c1", WorkspaceID: f.workspace.ID, From: Endpoint{"project", f.project.ID}, To: Endpoint{"service", s.ID}, Alias: "database"})
	f.a.saveConnection(Connection{ID: "c2", WorkspaceID: f.workspace.ID, From: Endpoint{"project", f.second.ID}, To: Endpoint{"service", s.ID}, Alias: "database"})
	v := Volume{ID: "data", WorkspaceID: f.workspace.ID, Name: "db-data", ServiceID: s.ID}
	if err := f.a.saveService(s); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(v); err != nil {
		t.Fatal(err)
	}
	child := Record{ID: "container", Kind: "apps", Parent: f.project.ID, Owner: f.aliceID, ProjectID: f.project.ID, Active: "active"}
	if err := f.a.store.Save(child); err != nil {
		t.Fatal(err)
	}
	if _, err := f.a.store.DB.Exec("INSERT INTO status_pages VALUES(?,?,?,?,?)", f.workspace.ID, "status", true, "Status", fmt.Sprintf("[%q]", f.project.ID)); err != nil {
		t.Fatal(err)
	}
	in := transferInput{Resource: transferRef{"projects", f.project.ID}, Destination: dst.ID}
	run := func(op string, status int) *http.Response {
		t.Helper()
		body, _ := json.Marshal(in)
		return accountRequest(t, f.h, "POST", "transfers/"+op, string(body), f.root, status).Result()
	}
	read := func(op string) []byte {
		t.Helper()
		response := run(op, 200)
		defer response.Body.Close()
		body, err := io.ReadAll(response.Body)
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	plan := decodeBody[struct {
		Linked []transferResource `json:"linked"`
		PlanID string             `json:"plan_id"`
	}](t, read("plan"))
	if len(plan.Linked) != 3 || plan.Linked[0].ID != "db" || plan.PlanID == "" {
		t.Fatalf("unexpected dependencies: %+v", plan)
	}
	in.PlanID = plan.PlanID
	copyResult := decodeBody[struct{ Resources []transferResource }](t, read("copy"))
	id := func(kind, name string) string {
		for _, n := range copyResult.Resources {
			if n.Kind == kind && n.Name == name {
				return n.ID
			}
		}
		t.Fatalf("missing %s %s", kind, name)
		return ""
	}
	cs, _ := getResource[Service](f.a, "services", id("services", "db"))
	cv, _ := getResource[Volume](f.a, "volumes", id("volumes", "db-data"))
	cp, _ := f.a.store.Get(id("projects", f.project.Name))
	if cs.ID == s.ID || cs.WorkspaceID != dst.ID || cs.VolumeID != cv.ID || cv.ServiceID != cs.ID ||
		len(f.a.connections(dst.ID)) != 2 || cs.ExternalPort != 0 || cs.Status != "stopped" ||
		cp.Parent != dst.ID || cp.Owner != dst.Owner || cp.Env["KEY"] != "secret" || len(copies) != 1 ||
		!slices.Contains(copies[0], volumeName(v.ID)+":/source:ro") {
		t.Fatalf("copy mismatched: service=%+v volume=%+v project=%+v commands=%v", cs, cv, cp, copies)
	}
	// A destination conflict must leave every source resource unchanged.
	run("move", 409).Body.Close()
	old, _ := f.a.store.Get(f.project.ID)
	if old.WorkspaceID != f.workspace.ID {
		t.Fatal("conflicting transfer modified source")
	}
	in.Destination = f.a.store.List("workspaces", f.rootID)[0].ID
	in.Include = &[]transferRef{}
	run("move", 409).Body.Close() // Can't split a project from a running service.
	in.Include = nil
	live := &liveClient{pending: map[string]liveEvent{}}
	f.a.live.clients[live] = true
	read("move")
	for _, workspace := range []string{f.workspace.ID, in.Destination} {
		for _, topic := range []string{"workspace", "services", "volumes"} {
			sub := liveSub{WorkspaceID: workspace, Topic: topic}
			found := false
			for _, e := range live.pending {
				found = found || sub.relevant(e.record)
			}
			if !found {
				t.Fatalf("no live %s change for workspace %s", topic, workspace)
			}
		}
	}
	moved, _ := f.a.store.Get(f.project.ID)
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		from, err := tx.ProductionEnvironment(moved.ID)
		if err != nil {
			return err
		}
		copy, err := tx.ProductionEnvironment(cp.ID)
		if err != nil || from.WorkspaceID != in.Destination || copy.WorkspaceID != dst.ID || from.ID == copy.ID {
			t.Fatalf("transferred Production targets: moved=%+v copied=%+v err=%v", from, copy, err)
		}
		history, err := tx.ListDeployments(copy.ID, 10, nil)
		if err != nil || len(history) != 0 {
			t.Fatalf("copied Production history: %+v, %v", history, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	movedChild, _ := f.a.store.Get(child.ID)
	movedService, _ := getResource[Service](f.a, "services", s.ID)
	movedVolume, _ := getResource[Volume](f.a, "volumes", v.ID)
	status, _ := f.a.statusConfig(f.workspace.ID)
	if moved.WorkspaceID != in.Destination || moved.Parent != in.Destination || movedChild.Owner != moved.Owner ||
		movedChild.Active != child.Active || movedService.WorkspaceID != in.Destination || movedService.Container != s.Container ||
		movedService.VolumeID != v.ID || movedVolume.WorkspaceID != in.Destination || len(status.Projects) != 0 {
		t.Fatalf("move mismatched: project=%+v child=%+v service=%+v volume=%+v status=%+v", moved, movedChild, movedService, movedVolume, status)
	}
}

func TestProjectDomainOwnershipOnCopyMoveAndDelete(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.rootID)[0]
	f.a.dockerService = func(...string) (string, error) { return "", nil }
	base := "workspaces/" + f.workspace.ID + "/domains"
	domain := decodeBody[WorkspaceDomain](t, accountRequest(t, f.h, "POST", base, `{"name":"move.example"}`, f.alice, 201).Body.Bytes())
	accountRequest(t, f.h, "POST", base+"/"+domain.ID+"/grants",
		fmt.Sprintf(`{"project_id":%q,"coverage":"apex","pattern_kind":"host","pattern":"move.example"}`, f.project.ID), f.alice, 201)
	if err := f.a.store.Save(Record{ID: "web", Kind: "apps", ProjectID: f.project.ID}); err != nil {
		t.Fatal(err)
	}
	route := Record{ID: "public-route", Kind: "routes", ProjectID: f.project.ID, AppID: "web", Host: "move.example", PathPrefix: "/"}
	seedClaimedRoute(t, f.a, route)
	count := func(table string, want int) {
		t.Helper()
		var n int
		if err := f.a.store.DB.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != want {
			t.Fatalf("%s: got %d, want %d, error %v", table, n, want, err)
		}
	}
	input := transferInput{Resource: transferRef{"projects", f.project.ID}, Destination: dst.ID}
	run := func(op string, status int) {
		t.Helper()
		body, _ := json.Marshal(input)
		accountRequest(t, f.h, "POST", "transfers/"+op, string(body), f.root, status)
	}
	run("copy", 200)
	count("domain_grants", 1)
	count("environment_routes", 1)
	run("move", 409)
	count("host_claims", 1)
	input.Destination = f.a.store.List("workspaces", f.bobID)[0].ID
	input.DetachRoutes = true
	run("move", 200)
	count("domain_grants", 0)
	count("environment_routes", 0)
	count("host_claims", 0)
	domain = seedCoverage(t, f.a, input.Destination, "delete.example", false)
	route.ID, route.Host = "delete-route", domain.Name
	seedClaimedRoute(t, f.a, route)
	accountRequest(t, f.h, "DELETE", "projects/"+f.project.ID, "", f.root, 200)
	count("host_claims", 0)
	count("environment_routes", 0)
	count("workspace_domains", 2)
}

func TestWorkspaceTransferPermissions(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.bobID)[0]
	body := fmt.Sprintf(`{"resource":{"kind":"projects","id":%q},"destination_workspace_id":%q}`, f.project.ID, dst.ID)
	f.assign(t, f.root, f.aliceID, "member", scopeWorkspace, dst.ID, 201)
	f.assign(t, f.root, f.bobID, "contributor", scopeWorkspace, f.workspace.ID, 201)
	for _, op := range []string{"copy", "move"} {
		accountRequest(t, f.h, "POST", "transfers/"+op, body, f.alice, 403)
		accountRequest(t, f.h, "POST", "transfers/"+op, body, f.bob, 403)
	}
	f.assign(t, f.root, f.aliceID, "contributor", scopeWorkspace, dst.ID, 201)
	if err := f.a.saveRecipeApp(recipeApp{ID: "installed", WorkspaceID: f.workspace.ID, Name: "Installed", Running: true, Status: "running",
		Recipe: recipes.Recipe{ID: "fixture"}, Ports: map[string]int{"http": 1234}}); err != nil {
		t.Fatal(err)
	}
	appBody := fmt.Sprintf(`{"resource":{"kind":"apps","id":"installed"},"destination_workspace_id":%q}`, dst.ID)
	accountRequest(t, f.h, "POST", "transfers/copy", appBody, f.alice, 403)
	response := accountRequest(t, f.h, "POST", "transfers/copy", appBody, f.root, 200)
	if !strings.Contains(response.Body.String(), "Copied apps are stopped") {
		t.Fatal(response.Body.String())
	}
	apps := listResources[recipeApp](f.a, "recipe_apps", dst.ID)
	if len(apps) != 1 || apps[0].ID == "installed" || apps[0].Running || apps[0].Ports["http"] != 0 {
		t.Fatalf("wrong app copy: %+v", apps)
	}
}

func TestWorkspaceTransferPartialMoveAndVolumeFailure(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.bobID)[0]
	v := Volume{ID: "mount", WorkspaceID: f.workspace.ID, Name: "cache", ProjectID: f.project.ID, MountPath: "/data"}
	if err := f.a.saveVolume(v); err != nil {
		t.Fatal(err)
	}
	move := fmt.Sprintf(`{"resource":{"kind":"projects","id":%q},"include":[],"destination_workspace_id":%q}`, f.project.ID, dst.ID)
	accountRequest(t, f.h, "POST", "transfers/move", move, f.root, 200)
	old, err := getResource[Volume](f.a, "volumes", v.ID)
	if err != nil || old.WorkspaceID != f.workspace.ID || old.ProjectID != "" || old.MountPath != "" {
		t.Fatalf("volume not detached: %+v %v", old, err)
	}
	var removed bool
	f.a.dockerService = func(args ...string) (string, error) {
		if slices.Equal(args[:2], []string{"volume", "rm"}) {
			removed = true
		}
		return "", nil
	}
	f.a.dockerStream = func(io.Writer, ...string) error { return fmt.Errorf("helper failed") }
	copyVolume := fmt.Sprintf(`{"resource":{"kind":"volumes","id":"mount"},"destination_workspace_id":%q}`, dst.ID)
	accountRequest(t, f.h, "POST", "transfers/copy", copyVolume, f.root, 500)
	if !removed || len(listResources[Volume](f.a, "volumes", dst.ID)) != 0 {
		t.Fatal("failed copy left destination resources")
	}
}

func TestWorkspaceTransferPlanOffersUnlinkedServices(t *testing.T) {
	f := newRBACFixture(t)
	ws := f.workspace.ID
	app := recipeApp{ID: "forgejo", WorkspaceID: ws, Name: "Forgejo"}
	db := Service{ID: "db", WorkspaceID: ws, Name: "postgresql", VolumeID: "db-data"}
	if err := f.a.saveRecipeApp(app); err != nil {
		t.Fatal(err)
	}
	plan := func(kind, id string, session *http.Cookie, wantAvailable, wantAllowed bool) {
		t.Helper()
		body := fmt.Sprintf(`{"resource":{"kind":%q,"id":%q}}`, kind, id)
		result := decodeBody[struct {
			Linked    []transferPlanResource
			Available []struct {
				transferPlanResource
				Allowed bool
				Volume  struct {
					transferPlanResource
					Allowed bool
				}
				SharedNetworks []string `json:"shared_networks"`
			}
		}](t, accountRequest(t, f.h, "POST", "transfers/plan", body, session, 200).Body.Bytes())
		if wantAvailable {
			if len(result.Linked) != 0 || len(result.Available) != 1 {
				t.Fatalf("expected an unlinked database option: %+v", result)
			}
			item := result.Available[0]
			if item.ID != db.ID || item.Name != db.Name || item.Allowed != wantAllowed ||
				item.Volume.ID != db.VolumeID || item.Volume.Allowed != wantAllowed ||
				(kind == "apps") != slices.Equal(item.SharedNetworks, []string{"shared"}) {
				t.Fatalf("unexpected option: %+v", item)
			}
		} else if result.Available != nil {
			t.Fatalf("expected available options to be omitted: %+v", result)
		}
		if kind == "apps" && len(result.Linked) > 0 &&
			(result.Linked[0].ID != db.ID || result.Linked[0].VolumeID != db.VolumeID) {
			t.Fatalf("linked service lacks its volume ID: %+v", result.Linked)
		}
	}
	plan("apps", app.ID, f.root, false, false)
	if err := f.a.saveService(db); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(Volume{ID: db.VolumeID, WorkspaceID: ws, ServiceID: db.ID, Name: "postgres-data"}); err != nil {
		t.Fatal(err)
	}
	from, to := Endpoint{"app", app.ID}, Endpoint{"service", db.ID}
	if err := f.a.saveNetwork(Network{ID: "shared", WorkspaceID: ws, Name: "shared", Members: []Endpoint{from, to}}); err != nil {
		t.Fatal(err)
	}
	plan("apps", app.ID, f.root, true, true)
	plan("projects", f.project.ID, f.root, true, true)
	f.assign(t, f.root, f.bobID, "administrator", scopeWorkspace, ws, 201)
	accountRequest(t, f.h, "PUT", "overrides",
		fmt.Sprintf(`{"subject_type":"user","subject_id":%q,"scope":"workspace","scope_id":%q,"deny":["services.manage"]}`, f.bobID, ws), f.root, 200)
	plan("apps", app.ID, f.bob, true, false)
	if err := f.a.saveConnection(Connection{ID: "db-link", WorkspaceID: ws, From: from, To: to, Alias: "db"}); err != nil {
		t.Fatal(err)
	}
	plan("apps", app.ID, f.root, false, false)
}

func TestWorkspaceTransferCopyWithoutServiceVolumeIsRejected(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.bobID)[0]
	service := Service{ID: "db", WorkspaceID: f.workspace.ID, Name: "postgresql", VolumeID: "db-data"}
	if err := f.a.saveService(service); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(Volume{ID: service.VolumeID, WorkspaceID: service.WorkspaceID, ServiceID: service.ID}); err != nil {
		t.Fatal(err)
	}
	var created []string
	f.a.dockerService = func(args ...string) (string, error) {
		if len(args) == 3 && args[0] == "volume" && args[1] == "create" {
			created = append(created, args[2])
		}
		return "", nil
	}
	f.a.dockerStream = func(io.Writer, ...string) error { return fmt.Errorf("unexpected copy of source volume") }
	body := fmt.Sprintf(`{"resource":{"kind":"services","id":%q},"include":[],"destination_workspace_id":%q}`, service.ID, dst.ID)
	result := accountRequest(t, f.h, "POST", "transfers/copy", body, f.root, 409)
	if !strings.Contains(result.Body.String(), "include service postgresql's data volume") ||
		len(created) != 0 || len(listResources[Service](f.a, "services", dst.ID)) != 0 {
		t.Fatalf("expected no copy side effects, got %s, commands: %v", result.Body, created)
	}
}

func TestWorkspaceTransferExplicitUnlinkedService(t *testing.T) {
	f := newRBACFixture(t)
	dst := f.a.store.List("workspaces", f.bobID)[0].ID
	ws := f.workspace.ID
	app := recipeApp{ID: "forgejo", WorkspaceID: ws, Name: "Forgejo"}
	db := Service{ID: "db", WorkspaceID: ws, Name: "postgresql", VolumeID: "db-data"}
	unrelated := Service{ID: "cache", WorkspaceID: ws, Name: "redis"}
	foreign := Service{ID: "foreign", WorkspaceID: dst, Name: "foreign"}
	for _, s := range []Service{db, unrelated, foreign} {
		if err := f.a.saveService(s); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.a.saveRecipeApp(app); err != nil {
		t.Fatal(err)
	}
	if err := f.a.saveVolume(Volume{ID: db.VolumeID, WorkspaceID: ws, ServiceID: db.ID}); err != nil {
		t.Fatal(err)
	}
	var copies [][]string
	f.a.dockerService = func(...string) (string, error) { return "", nil }
	f.a.dockerStream = func(_ io.Writer, args ...string) error {
		copies = append(copies, args)
		return nil
	}
	run := func(op string, status int, include ...transferRef) []transferResource {
		t.Helper()
		body, _ := json.Marshal(transferInput{Resource: transferRef{"apps", app.ID}, Destination: dst, Include: &include})
		resp := accountRequest(t, f.h, "POST", "transfers/"+op, string(body), f.root, status)
		if status != 200 {
			return nil
		}
		return decodeBody[struct{ Resources []transferResource }](t, resp.Body.Bytes()).Resources
	}
	serviceRef, volumeRef := transferRef{"services", db.ID}, transferRef{"volumes", db.VolumeID}
	run("copy", 409, transferRef{"services", foreign.ID})
	run("copy", 409, volumeRef)
	run("copy", 409, serviceRef)
	run("move", 409, serviceRef)
	copied := run("copy", 200, serviceRef, volumeRef)
	if len(copied) != 3 || len(copies) != 1 || !slices.Contains(copies[0], volumeName(db.VolumeID)+":/source:ro") {
		t.Fatalf("unexpected copied resources: %+v; Docker commands: %v", copied, copies)
	}
	copyService, err := getResource[Service](f.a, "services", copied[1].ID)
	if err != nil || copyService.VolumeID != copied[2].ID || copyService.WorkspaceID != dst {
		t.Fatalf("copied database missing data volume: %+v (%v)", copyService, err)
	}
	dst = f.a.store.List("workspaces", f.rootID)[0].ID
	link := Connection{ID: "other-link", WorkspaceID: ws, From: Endpoint{"service", unrelated.ID}, To: Endpoint{"service", db.ID}, Alias: "db"}
	if err := f.a.saveConnection(link); err != nil {
		t.Fatal(err)
	}
	run("move", 409, serviceRef, volumeRef)
	f.a.deleteResource("connections", link.ID, ws)
	moved := run("move", 200, serviceRef, volumeRef)
	if len(moved) != 3 || moved[1].ID != db.ID || moved[2].ID != db.VolumeID {
		t.Fatalf("unexpected moved resources: %+v", moved)
	}
	if service, err := getResource[Service](f.a, "services", unrelated.ID); err != nil || service.WorkspaceID != ws {
		t.Fatalf("unselected service left the source: %+v (%v)", service, err)
	}
}

func TestWorkspaceTransferMovesProjectSourceAndServiceBindings(t *testing.T) {
	f := newRBACFixture(t)
	f.a.dockerService = func(...string) (string, error) { return "", nil }
	if err := f.a.store.Update(f.project.ID, func(r *Record) { r.GitURL, r.Branch = "https://example.com/app.git", "main" }); err != nil {
		t.Fatal(err)
	}
	s := Service{ID: "db", WorkspaceID: f.workspace.ID, Name: "db", Engine: "postgres"}
	if err := f.a.saveService(s); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Tx(func(tx *store.Tx) error {
		env, err := tx.ProductionEnvironment(f.project.ID)
		if err != nil {
			return err
		}
		_, err = tx.Exec("INSERT INTO environment_service_bindings(id,environment_id,workspace_id,service_id,alias) VALUES(?,?,?,?,?)", "binding", env.ID, env.WorkspaceID, s.ID, "db")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	dst := f.a.store.List("workspaces", f.bobID)[0]
	in := transferInput{Resource: transferRef{"projects", f.project.ID}, Destination: dst.ID}
	run := func(op string, status int) []byte {
		t.Helper()
		body, _ := json.Marshal(in)
		return accountRequest(t, f.h, "POST", "transfers/"+op, string(body), f.root, status).Body.Bytes()
	}
	plan := decodeBody[struct{ Linked []transferResource }](t, run("plan", 200))
	if len(plan.Linked) != 1 || plan.Linked[0].ID != s.ID {
		t.Fatalf("bound service is not linked: %+v", plan.Linked)
	}
	copied := decodeBody[struct{ Resources []transferResource }](t, run("copy", 200))
	sourceWorkspace := func(project string) string {
		t.Helper()
		var ws string
		if err := f.a.store.DB.QueryRow("SELECT workspace_id FROM project_sources WHERE project_id=?", project).Scan(&ws); err != nil {
			t.Fatalf("project source of %s: %v", project, err)
		}
		return ws
	}
	if sourceWorkspace(copied.Resources[0].ID) != dst.ID {
		t.Fatal("copied project source is not in the destination")
	}
	in.Destination = f.a.store.List("workspaces", f.rootID)[0].ID
	in.Include = &[]transferRef{}
	if body := string(run("move", 409)); !strings.Contains(body, "service binding db") {
		t.Fatalf("partial move of a bound project: %s", body)
	}
	in.Include = nil
	run("move", 200)
	var bindingWorkspace string
	if err := f.a.store.DB.QueryRow("SELECT workspace_id FROM environment_service_bindings WHERE id='binding'").Scan(&bindingWorkspace); err != nil ||
		bindingWorkspace != in.Destination || sourceWorkspace(f.project.ID) != in.Destination {
		t.Fatalf("moved binding workspace %q, error %v", bindingWorkspace, err)
	}
}
