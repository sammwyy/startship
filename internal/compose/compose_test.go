package compose

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeFixture(t *testing.T, dir, name, contents string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestCapabilityProbe(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	if got := Probe(t.Context()); got.Available || got.Version != "" {
		t.Fatalf("missing plugin reported as available: %+v", got)
	}
	fixture := filepath.Join(dir, "docker")
	writeFixture(t, dir, "docker", "#!/bin/sh\n[ \"$*\" = 'compose version --short' ] || exit 1\nprintf 'v2.40.1\\n'\n")
	if err := os.Chmod(fixture, 0700); err != nil {
		t.Fatal(err)
	}
	if got := Probe(t.Context()); !got.Available || got.Version != "v2.40.1" {
		t.Fatalf("capability = %+v", got)
	}
}

func TestComposeHostPolicy(t *testing.T) {
	for _, tt := range []struct{ model, failure string }{
		{"include: [/etc/shadow]\nservices: {web: {image: nginx}}", "include"},
		{"services: {web: {image: nginx, privileged: true}}", "privileged"},
		{"services: {web: {image: nginx, ports: ['80:80']}}", "ports"},
		{"services: {web: {image: nginx, volumes: ['/var/run/docker.sock:/docker.sock']}}", "named volume"},
		{"services: {web: {image: nginx, volumes: [{type: bind, source: /etc, target: /mnt, read_only: true}]}}", "checkout"},
		{"services: {web: {image: nginx, network_mode: host}}", "network_mode"},
		{"services: {web: {image: nginx, volumes: ['${MOUNT}:/data']}}", "named volume"},
		{"services: {web: {image: nginx, build: {context: 'https://example.com/source.git'}}}", "checkout-relative"},
		{"services: {web: {image: nginx, build: {context: ., additional_contexts: {host: /}}}}", "additional_contexts"},
		{"services: {web: {image: nginx}}\nsecrets: {host: {file: escape}}", "inside the checkout"},
		{"services: {web: {image: nginx}}\nvolumes: {host: {driver_opts: {device: /}}}", "driver_opts"},
		{"services: {web: {image: nginx}}\nnetworks: {host: {external: true}}", "external"},
	} {
		t.Run(tt.failure, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Symlink("/etc/hosts", filepath.Join(dir, "escape")); err != nil {
				t.Fatal(err)
			}
			writeFixture(t, dir, "compose.yaml", tt.model)
			_, err := Render(t.Context(), dir, "startship-test", Config{}, nil)
			if err == nil || !strings.Contains(err.Error(), `"compose.yaml"`) || !strings.Contains(err.Error(), tt.failure) {
				t.Fatalf("wanted compose.yaml and %q in rejection, got %v", tt.failure, err)
			}
		})
	}
}

func TestRenderProfilesAndInputs(t *testing.T) {
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		t.Skip("Docker Compose plugin unavailable")
	}
	dir := t.TempDir()
	t.Setenv("AMBIENT_TEST_INPUT", "not allowed")
	writeFixture(t, dir, ".env", "AMBIENT_TEST_INPUT=not-allowed\n")
	writeFixture(t, dir, "compose.yaml", `services:
  app:
    image: busybox
    environment:
      EXPECTED: ${APP_VALUE}
      CHECK: ${AMBIENT_TEST_INPUT:-isolated}
    volumes: [data:/data]
    networks: [app]
  worker:
    image: busybox
    profiles: [jobs]
volumes:
  data:
networks:
  app:
`)
	for _, profiles := range [][]string{nil, {"jobs"}} {
		const value = "test ' quote $ variable \\ slash\nsecond line"
		model, err := Render(t.Context(), dir, "startship-test", Config{Profiles: profiles}, map[string]string{"APP_VALUE": value})
		if err != nil {
			t.Fatal(err)
		}
		if _, enabled := model.Services()["worker"]; enabled != (len(profiles) != 0) {
			t.Fatalf("wrong services for %v: %#v", profiles, model.Services())
		}
		app := model.Services()["app"].(map[string]any)
		env := app["environment"].(map[string]any)
		if env["EXPECTED"] != value || env["CHECK"] != "isolated" {
			t.Fatalf("wrong interpolation: %#v", env)
		}
	}
}
