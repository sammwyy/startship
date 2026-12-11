package server

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPersistentEnvironmentSettings(t *testing.T) {
	f := newRBACFixture(t)
	base := "projects/" + f.project.ID + "/environments"
	call := func(method, path, body string, status int) []byte {
		return accountRequest(t, f.h, method, base+path, body, f.alice, status).Body.Bytes()
	}
	staging := decodeBody[environmentRead](t, call("POST", "", `{"name":"Staging","ref_kind":"branch","source_ref":"stage","limits":{"memory_mb":128}}`, 200))
	if staging.Production || staging.SourceRef == nil || *staging.SourceRef != "stage" || staging.Limits.MemoryMB != 128 {
		t.Fatalf("staging: %+v", staging)
	}
	call("POST", "", `{"name":"staging"}`, 409)
	path := "/" + staging.ID
	call("PUT", path+"/inputs", `{"version":1,"runtime":{"SITE":"staging"},"build":{"BUILD":"staging"}}`, 200)
	call("PATCH", path, `{"version":1,"name":"not saved"}`, 409)
	const secret = "environment-secret-fixture-value"
	raw := string(call("PUT", path+"/secrets/PASSWORD", fmt.Sprintf(`{"value":%q}`, secret), 200))
	if strings.Contains(raw, secret) || !strings.Contains(raw, "PASSWORD") {
		t.Fatalf("secret metadata: %s", raw)
	}
	var encrypted []byte
	if err := f.a.store.DB.QueryRow("SELECT ciphertext FROM environment_secret_versions").Scan(&encrypted); err != nil || strings.Contains(string(encrypted), secret) {
		t.Fatalf("sealed environment secret not persisted: %v", err)
	}
	production := decodeBody[[]environmentRead](t, call("GET", "", "", 200))[0].ID
	if values := call("GET", "/"+production+"/inputs", "", 200); strings.Contains(string(values), "staging") {
		t.Fatalf("Production inherited Staging inputs: %s", values)
	}
	call("POST", path+"/deployments/unknown/rollback", `{"confirm_compatibility":true}`, 404)
	call("DELETE", path, "", 200)
	call("GET", path, "", 404)
}

func TestComposeDeploymentDocker(t *testing.T) {
	if os.Getenv("STARTSHIP_COMPOSE_DOCKER_TEST") == "" {
		t.Skip("set STARTSHIP_COMPOSE_DOCKER_TEST=1 to run the native Docker fixture")
	}
	f := newRBACFixture(t)
	repo := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = repo
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v: %s", args, err, b)
		}
	}
	git("init", "--initial-branch=main")
	git("config", "user.name", "Startship")
	git("config", "user.email", "test@startship.local")
	manifest := `services:
  web:
    image: mirror.gcr.io/library/busybox:1.37
    command: ["sh", "-c", "mkdir -p /var/www && echo $$LABEL > /var/www/index.html && exec httpd -f -p 8080 -h /var/www"]
    expose: ["8080"]
    volumes: [data:/data]
    networks: [app]
  worker:
    image: mirror.gcr.io/library/busybox:1.37
    command: ["sleep", "3600"]
    profiles: [jobs]
    networks: [app]
networks:
  app:
volumes:
  data:
`
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "compose.yaml")
	git("commit", "-m", "Add Compose fixture")
	invalid := "services: {web: {image: busybox, ports: ['80:80']}}"
	if err := os.WriteFile(filepath.Join(repo, "compose.invalid.yaml"), []byte(invalid), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "compose.invalid.yaml")
	git("commit", "-m", "Add unsafe Compose validation fixture")
	git("checkout", "-b", "staging")
	git("commit", "--allow-empty", "-m", "Staging revision")
	project := f.project
	pPolicy := defaultPlatformPolicies()
	pPolicy.GitSource.AllowLocal = true
	if err := f.a.savePlatformPolicies(pPolicy); err != nil {
		t.Fatal(err)
	}
	if err := f.a.store.Update(project.ID, func(p *Record) { p.GitURL, p.Branch = "file://"+repo, "main" }); err != nil {
		t.Fatal(err)
	}
	base := "projects/" + project.ID
	call := func(method, path, body string, status int) []byte {
		return accountRequest(t, f.h, method, base+path, body, f.alice, status).Body.Bytes()
	}
	diagnostic := decodeBody[map[string]string](t, call("POST", "/strategy/compose/validate", `{"config":{"file":"compose.invalid.yaml"}}`, 400))["error"]
	if !strings.Contains(diagnostic, "compose.invalid.yaml") || !strings.Contains(diagnostic, "web:") || !strings.Contains(diagnostic, "ports") {
		t.Fatalf("validation did not identify the Compose file, service and key: %q", diagnostic)
	}
	call("PUT", "/strategy", `{"kind":"compose","version":1,"config":{"profiles":["jobs"],"ingress_service":"web","ingress_port":8080}}`, 200)
	staging := decodeBody[environmentRead](t, call("POST", "/environments", `{"name":"Staging","ref_kind":"branch","source_ref":"staging"}`, 200))
	production := decodeBody[[]environmentRead](t, call("GET", "/environments", "", 200))[0]
	for _, env := range []environmentRead{staging, production} {
		name := composeProjectName(env.ID)
		t.Cleanup(func() {
			for _, kind := range []string{"container", "network", "volume"} {
				list := []string{kind, "ls", "-q", "--filter", "label=com.docker.compose.project=" + name}
				if kind == "container" {
					list = append(list, "--all")
				}
				b, _ := exec.Command("docker", list...).Output()
				if ids := strings.Fields(string(b)); len(ids) > 0 {
					args := []string{kind, "rm"}
					if kind == "container" {
						args = append(args, "-f")
					}
					_ = exec.Command("docker", append(args, ids...)...).Run()
				}
			}
			_ = exec.Command("docker", "network", "rm", name+"-ingress").Run()
		})
		call("PUT", "/environments/"+env.ID+"/inputs", fmt.Sprintf(`{"version":%d,"runtime":{"LABEL":%q}}`, env.Version, env.Name), 200)
	}
	wait := func(job string) Record {
		t.Helper()
		deadline := time.Now().Add(90 * time.Second)
		for time.Now().Before(deadline) {
			r, err := f.a.store.Get(job)
			if err != nil {
				t.Fatal(err)
			}
			if r.Status == "running" || r.Status == "failed" {
				return r
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatal("Compose deployment timed out")
		return Record{}
	}
	run := func(env environmentRead) Record {
		t.Helper()
		r := wait(decodeBody[Record](t, call("POST", "/environments/"+env.ID+"/deployments", "{}", 202)).ID)
		if r.Status != "running" {
			t.Fatalf("Compose deployment failed: %s", r.Log)
		}
		return r
	}
	first, second := run(production), run(staging)
	if first.Commit == second.Commit || len(first.ContainerReleases) != 2 || len(second.ContainerReleases) != 2 {
		t.Fatal("Compose targets are not independent")
	}
	check := func(r Record, expected string) {
		t.Helper()
		for _, id := range r.ContainerReleases {
			d, err := f.a.store.Get(id)
			if err == nil && d.Name == "web" {
				client := http.Client{Timeout: 5 * time.Second}
				response, err := client.Get(fmt.Sprintf("http://%s:8080", d.IP))
				if err != nil {
					t.Fatal(err)
				}
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				if err != nil || strings.TrimSpace(string(body)) != expected {
					t.Fatalf("wrong target response: %s (%v)", body, err)
				}
				return
			}
		}
		t.Fatal("missing web output")
	}
	check(first, "Production")
	check(second, "Staging")
	productionPath := "/environments/" + production.ID
	call("PUT", productionPath+"/hooks", fmt.Sprintf(`{"version":%d,"hooks":[
		{"name":"Validate candidate","phase":"release","ordinal":1,"output":"web","argv":["/bin/sh","-c","test \"$LABEL\" = Production && test ! -S /var/run/docker.sock && echo checked"],"timeout_seconds":15},
		{"name":"Verify activation","phase":"post_deploy","ordinal":1,"output":"web","argv":["/bin/sh","-c","echo post-warning; exit 7"],"timeout_seconds":15}]}`, production.Version+1), 200)
	promotion := wait(decodeBody[Record](t, call("POST", productionPath+"/promotions",
		fmt.Sprintf(`{"source_environment_id":%q,"source_deployment_id":%q}`, staging.ID, second.ID), 202)).ID)
	if promotion.Status != "running" || promotion.Commit != second.Commit || strings.Contains(promotion.Log, "Building Compose services") {
		t.Fatalf("promotion did not reuse staging artifact: %s", promotion.Log)
	}
	check(promotion, "Production")
	promotionPath := productionPath + "/deployments/" + promotion.ID
	deadline := time.Now().Add(20 * time.Second)
	for {
		runs := decodeBody[[]struct {
			ID, State string
			ExitCode  *int `json:"exit_code"`
		}](t, call("GET", promotionPath+"/hook-runs", "", 200))
		if len(runs) == 2 && runs[1].State == "failed" {
			if runs[0].State != "succeeded" || runs[1].ExitCode == nil || *runs[1].ExitCode != 7 {
				t.Fatalf("hooks did not run once with target inputs: %+v", runs)
			}
			if log := call("GET", promotionPath+"/hook-runs/"+runs[1].ID+"/logs", "", 200); !strings.Contains(string(log), "post-warning") {
				t.Fatalf("missing post-deploy log: %s", log)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("post-deploy hook did not reach failed state: %+v", runs)
		}
		time.Sleep(50 * time.Millisecond)
	}
	call("PUT", productionPath+"/hooks", fmt.Sprintf(`{"version":%d,"hooks":[
		{"name":"Block activation","phase":"release","ordinal":1,"output":"web","argv":["/bin/sh","-c","exit 8"],"timeout_seconds":15}]}`, production.Version+2), 200)
	blocked := wait(decodeBody[Record](t, call("POST", productionPath+"/promotions",
		fmt.Sprintf(`{"source_environment_id":%q,"source_deployment_id":%q}`, staging.ID, second.ID), 202)).ID)
	if blocked.Status != "failed" {
		t.Fatalf("release hook did not block activation: %s", blocked.Log)
	}
	check(promotion, "Production")
	volume := func(args ...string) string {
		t.Helper()
		base := []string{"compose", "--project-name", composeProjectName(staging.ID), "--file", filepath.Join(repo, "compose.yaml"), "exec", "-T", "web"}
		b, err := exec.Command("docker", append(base, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("read or write fixture volume: %v: %s", err, b)
		}
		return strings.TrimSpace(string(b))
	}
	volume("sh", "-c", "echo retained > /data/marker")
	call("PUT", "/environments/"+staging.ID+"/inputs", fmt.Sprintf(`{"version":%d,"runtime":{"LABEL":"Staging v2"}}`, staging.Version+1), 200)
	check(run(staging), "Staging v2")
	if got := volume("cat", "/data/marker"); got != "retained" {
		t.Fatalf("redeploy changed volume marker: %q", got)
	}
	path := "/environments/" + staging.ID + "/deployments/" + second.ID + "/rollback"
	rollback := wait(decodeBody[Record](t, call("POST", path, `{"confirm_compatibility":true}`, 202)).ID)
	check(rollback, "Staging")
	if rollback.Status != "running" || rollback.RedeployOf != second.ID || strings.Contains(rollback.Log, "Pulling") {
		t.Fatalf("rollback fetched new source or images: %s", rollback.Log)
	}
	if got := volume("cat", "/data/marker"); got != "retained" {
		t.Fatalf("rollback changed volume marker: %q", got)
	}
	broken := strings.Replace(manifest, "  web:\n", `  migrate:
    image: mirror.gcr.io/library/busybox:1.37
    command: ["sh", "-c", "exit 9"]
  web:
    depends_on:
      migrate:
        condition: service_completed_successfully
`, 1)
	if err := os.WriteFile(filepath.Join(repo, "compose.yaml"), []byte(broken), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "compose.yaml")
	git("commit", "-m", "Fail Compose dependency")
	failed := wait(decodeBody[Record](t, call("POST", "/environments/"+staging.ID+"/deployments", "{}", 202)).ID)
	if failed.Status != "failed" || !strings.Contains(failed.Log, "migrate") || !strings.Contains(failed.Log, "9") {
		t.Fatalf("nonzero dependency did not fail deployment: %s: %s", failed.Status, failed.Log)
	}
	check(promotion, "Production")
}
