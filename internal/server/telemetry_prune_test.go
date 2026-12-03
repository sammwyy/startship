package server

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestDockerPruneAPI(t *testing.T) {
	f := newRBACFixture(t)
	_, token := mintToken(t, f.h, f.root, `{"name":"test","api":true,"all_workspaces":true}`)
	var calls []string
	f.a.telemetry.runDocker = func(_ context.Context, args ...string) ([]byte, error) {
		call := strings.Join(args, " ")
		calls = append(calls, call)
		switch call {
		case "image prune --force":
			return []byte("Total reclaimed space: 512kB\n"), nil
		case "context show":
			return []byte("default\n"), nil
		case "buildx ls --format {{json .}}":
			return []byte(strings.Join([]string{
				`{"Name":"default","Driver":"docker","Nodes":[{"Endpoint":"default","Status":"running"}]}`,
				`{"Name":"startship-build-project-012345abcdef","Driver":"docker-container","Nodes":[{"Endpoint":"default","Status":"running"}]}`,
				`{"Name":"startship-build-project-012345abcdef","Driver":"docker-container","Nodes":[{"Endpoint":"default","Status":"running"}]}`,
				`{"Name":"startship-build-project-abcdef012345","Driver":"docker-container","Nodes":[{"Endpoint":"default","Status":"stopped"}]}`,
				`{"Name":"startship-build-remote-012345abcdef","Driver":"docker-container","Nodes":[{"Endpoint":"remote","Status":"running"}]}`,
				`{"Name":"unrelated","Driver":"docker-container","Nodes":[{"Endpoint":"default","Status":"running"}]}`,
			}, "\n")), nil
		case "buildx prune --builder default --force", "buildx prune --builder startship-build-project-012345abcdef --force":
			return []byte("ID RECLAIMABLE SIZE\nTotal:\t1.5MB\n"), nil
		default:
			t.Fatalf("unexpected Docker command: %s", call)
			return nil, nil
		}
	}
	const body = `{"confirm":true}`
	accountRequest(t, f.h, "POST", "system/prune", body, f.alice, 403)
	bearerCall(t, f.h, "POST", "system/prune", body, token, 403)
	accountRequest(t, f.h, "GET", "system/prune", "", f.root, 405)
	accountRequest(t, f.h, "POST", "system/prune", "{}", f.root, 400)
	if len(calls) != 0 {
		t.Fatalf("denied requests invoked Docker: %v", calls)
	}
	if err := f.a.store.Save(Record{ID: "tagged-release", Kind: "deployments", Image: "startship/project:tagged-release"}); err != nil {
		t.Fatal(err)
	}
	res := accountRequest(t, f.h, "POST", "system/prune", body, f.root, 200)
	result := decodeBody[dockerPruneResult](t, res.Body.Bytes())
	if result.Reclaimed != 3512000 || len(result.Warnings) != 1 || !strings.Contains(result.Warnings[0], "not running") {
		t.Fatalf("prune result: %+v", result)
	}
	want := []string{
		"image prune --force", "context show", "buildx ls --format {{json .}}",
		"buildx prune --builder default --force", "buildx prune --builder startship-build-project-012345abcdef --force",
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("got %v, want %v", calls, want)
	}
}

func TestDockerPruneProtectsDanglingDeploymentImage(t *testing.T) {
	a := testServer(t)
	id := strings.Repeat("a", 64)
	if err := a.store.Save(Record{ID: "historical-release", Kind: "deployments", Image: "sha256:" + id}); err != nil {
		t.Fatal(err)
	}
	a.telemetry.runDocker = func(_ context.Context, args ...string) ([]byte, error) {
		if strings.Join(args, " ") != "image ls --all --filter dangling=true --no-trunc --format {{.ID}}" {
			t.Fatalf("unexpected Docker command: %v", args)
		}
		return []byte("sha256:" + id + "\n"), nil
	}
	if a.imagePruneSafe(context.Background()) {
		t.Fatal("prune would delete an image referenced by a historical deployment")
	}
}
