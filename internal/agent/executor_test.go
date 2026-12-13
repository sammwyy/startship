package agent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStopChecksWorkspaceOwnership(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "runtime-"+strings.Repeat("a", 48)+".json")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_DOCKER_REMOVALS", filepath.Join(dir, "removals"))
	docker := `#!/bin/sh
case "$3 $4" in
  'container inspect'|'network inspect') printf '%s\n' "$TEST_DOCKER_LABELS" ;;
  'container rm'|'network rm') printf '%s\n' "$3" >> "$TEST_DOCKER_REMOVALS" ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(docker), 0700); err != nil {
		t.Fatal(err)
	}
	id, owner, other := strings.Repeat("a", 48), strings.Repeat("b", 48), strings.Repeat("c", 48)
	t.Setenv("TEST_DOCKER_LABELS", id+" "+owner+" 1")
	if !saveJSON(path, runtimeEndpoint{WorkspaceID: owner, Generation: 1, Port: 8080}) {
		t.Fatal("could not create runtime journal")
	}
	e := executor{dir: dir}
	c := Command{DeploymentID: id, WorkspaceID: other, Generation: 1}
	if code := e.stop(context.Background(), c); code != "runtime_identity_mismatch" {
		t.Fatalf("wrong workspace: %q", code)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(os.Getenv("TEST_DOCKER_REMOVALS")); !os.IsNotExist(err) {
		t.Fatalf("mismatched command removed Docker resources: %v", err)
	}
	c.WorkspaceID = owner
	if code := e.stop(context.Background(), c); code != "" {
		t.Fatalf("matching workspace: %q", code)
	}
	if b, err := os.ReadFile(os.Getenv("TEST_DOCKER_REMOVALS")); err != nil || string(b) != "container\nnetwork\n" {
		t.Fatalf("matching command removed %q: %v", b, err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("journal survived matching command: %v", err)
	}
}
