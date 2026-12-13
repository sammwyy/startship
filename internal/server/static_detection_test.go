package server

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildOnlyNodeFirstProjectDeployment(t *testing.T) {
	docker := writeDetectionFiles(t, map[string]string{"docker": `#!/bin/sh
if [ "$1" = cp ]; then
  case "$2" in
    *:/app/dist)
      mkdir -p "$3/dist"
      printf '%s\n' '<title>Docs</title>' > "$3/dist/index.html"
      ;;
    *) exit 1 ;;
  esac
fi
`})
	if err := os.Chmod(filepath.Join(docker, "docker"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", docker+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := testServer(t)
	repo := writeDetectionFiles(t, map[string]string{"package.json": `{"scripts":{"build":"node scripts/build.mjs"}}`})
	if out, err := exec.Command("git", "-C", repo, "init", "-b", "main").CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	commitProjectFixture(t, repo)
	policy := defaultPlatformPolicies()
	policy.GitSource.AllowLocal = true
	if err := a.savePlatformPolicies(policy); err != nil {
		t.Fatal(err)
	}
	p := Record{ID: randomID(), Kind: "projects", Owner: "owner", GitURL: "file://" + repo, Branch: "main", RootDir: ".", BuildType: "auto"}
	if err := a.store.Save(p); err != nil {
		t.Fatal(err)
	}
	seedProduction(t, a, p.ID)
	deploymentChannels(a)["project:"+p.ID] = make(chan string, 1)
	release, err := a.enqueueProject(p, Record{})
	if err != nil {
		t.Fatal(err)
	}
	a.buildProject(release.ID)
	release, err = a.store.Get(release.ID)
	if err != nil || release.Status != "running" || len(release.ContainerReleases) != 1 {
		t.Fatalf("release: %s, %s (%v)", release.Status, release.Log, err)
	}
	d, err := a.store.Get(release.ContainerReleases[0])
	if err != nil || d.StaticDir == "" || !d.Pipeline.Deploy.Static || d.Pipeline.Deploy.Artifact != "dist" || d.Container != "" {
		t.Fatalf("deployment: %+v (%v)", d, err)
	}
}

func writeDetectionFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		file := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestNodeStaticPipelineRequiresAutomaticDetection(t *testing.T) {
	const build = `{"scripts":{"build":"node scripts/build.mjs"}}`
	for _, test := range []struct {
		name, strategy, pkg string
		files               map[string]string
		check, valid        bool
	}{
		{"auto", "auto", build, nil, true, true},
		{"pinned", "node", build, nil, false, true},
		{"start", "auto", `{"scripts":{"build":"build","start":"server"}}`, nil, false, true},
		{"procfile", "auto", build, map[string]string{"Procfile": "web: node main.js"}, false, true},
		{"library", "auto", `{"scripts":{"build":"build"},"exports":"./dist/index.js"}`, nil, false, false},
		{"server", "auto", build, map[string]string{"src/server.ts": "server"}, false, false},
		{"workspace", "auto", `{"scripts":{"build":"build"},"workspaces":["packages/*"]}`, nil, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := test.files
			if files == nil {
				files = map[string]string{}
			}
			files["package.json"] = test.pkg
			root := writeDetectionFiles(t, files)
			result, err := projectCandidates(root, Record{RootDir: ".", BuildType: test.strategy})
			if test.valid {
				if err != nil || len(result) != 1 || result[0].CheckStaticOutput != test.check || result[0].Pipeline.Deploy.Static {
					t.Fatalf("candidates = %+v, %v", result, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "choose a pipeline") {
				t.Fatalf("expected configuration guidance, got %+v, %v", result, err)
			}
		})
	}
}

func TestStaticArtifactRequiresUnambiguousHTML(t *testing.T) {
	const html = "<!doctype html><title>Docs</title>"
	for _, test := range []struct {
		name, want string
		files      map[string]string
	}{
		{"docs", "dist", map[string]string{"dist/index.html": html, "dist/assets/site.js": "client"}},
		{"library", "", map[string]string{"dist/index.js": "library"}},
		{"server", "", map[string]string{"dist/index.html": html, "dist/server/index.js": "server"}},
		{"manifest", "", map[string]string{"dist/index.html": html, "dist/package.json": "{}"}},
		{"multiple", "", map[string]string{"dist/index.html": html, "out/index.html": html}},
		{"existing", "", map[string]string{"public/index.html": html}},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := writeDetectionFiles(t, map[string]string{"public/index.html": html})
			output := writeDetectionFiles(t, test.files)
			got, err := staticArtifact(source, output)
			if got != test.want || (err != nil) != (test.want == "") {
				t.Fatalf("artifact = %q, %v", got, err)
			}
		})
	}
}
