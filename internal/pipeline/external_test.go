package pipeline

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func configFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for file, content := range files {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestExternalAdapters(t *testing.T) {
	for _, tc := range []struct {
		name, fixture string
		settings      Settings
		warning       string
	}{
		{"vercel.json", `{
			"buildCommand":"npm run compile","installCommand":"",
			"outputDirectory":"dist",
			"crons":[{"path":"/jobs","schedule":"*/5 * * * *"}],
			"rewrites":[{"source":"/help/:slug","destination":"/docs/:slug"}],
			"redirects":[{"source":"/old","destination":"/new","permanent":true}],
			"headers":[{"source":"/:path*","headers":[{"key":"X-Frame-Options","value":"DENY"}]}],
			"functions":{"api/index.ts":{"runtime":"edge"}}
		}`, Settings{
			"build.build_command": "npm run compile", "build.install_command": "",
			"deploy.artifact": "dist", "deploy.static": true,
			"deploy.crons":     []HTTPJob{{"/jobs", "*/5 * * * *"}},
			"deploy.rewrites":  []RouteRule{{Source: "/help/:slug", Destination: "/docs/:slug"}},
			"deploy.redirects": []RouteRule{{Source: "/old", Destination: "/new", StatusCode: 308}},
			"deploy.headers":   []HeaderRule{{Source: "/:path*", Headers: []Header{{"X-Frame-Options", "DENY"}}}},
		}, "functions"},
		{"railway.toml", `
[build]
builder = "NIXPACKS"
buildCommand = "npm run compile"
watchPatterns = ["/src/**", "!/src/docs/**"]
[deploy]
startCommand = "npm start"
healthcheckPath = "/health"
restartPolicyType = "ON_FAILURE"
multiRegionConfig = {}
`, Settings{"build.engine": "nixpacks", "build.build_command": "npm run compile", "deploy.watch_patterns": []string{"/src/**", "!/src/docs/**"}, "deploy.command": "npm start", "deploy.health_path": "/health", "deploy.restart_policy": "on-failure"}, "multiRegionConfig"},
		{"railway.json", `{"build":{"builder":"DOCKERFILE"},"deploy":{"restartPolicyType":"NEVER","cronSchedule":"* * * * *"}}`,
			Settings{"build.engine": "docker", "build.dockerfile": "Dockerfile", "deploy.restart_policy": "no"}, "cronSchedule"},
		{"render.yaml", `
services:
  - type: web
    buildCommand: npm run compile
    startCommand: npm start
    port: 8080
    healthCheckPath: /health
    envVars:
      - key: LOG_LEVEL
        value: debug
      - key: DB_PASSWORD
        sync: false
        value: should-not-appear
  - type: worker
databases: []
`, Settings{"build.build_command": "npm run compile", "deploy.command": "npm start", "deploy.port": 8080, "deploy.health_path": "/health", "deploy.env": map[string]string{"LOG_LEVEL": "debug"}}, "secret"},
		{"fly.toml", `
app = "example"
[[mounts]]
source = "data"
[build]
command = "go build"
[processes]
app = "./example"
[http_service]
internal_port = 4000
[[http_service.checks]]
path = "/health"
[env]
LOG_LEVEL = "debug"
`, Settings{"build.build_command": "go build", "deploy.command": "./example", "deploy.port": 4000, "deploy.health_path": "/health", "deploy.env": map[string]string{"LOG_LEVEL": "debug"}}, "mounts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			configs := ReadExternal(configFiles(t, map[string]string{tc.name: tc.fixture}))
			if len(configs) != 1 || !reflect.DeepEqual(configs[0].settings, tc.settings) {
				t.Fatalf("got %+v, want %+v", configs, tc.settings)
			}
			if !strings.Contains(strings.Join(configs[0].Warnings, " "), tc.warning) {
				t.Fatalf("expected warning about %s; got %v", tc.warning, configs[0].Warnings)
			}
		})
	}
}

func TestExternalPrecedenceAndEffectiveValues(t *testing.T) {
	dir := configFiles(t, map[string]string{
		"vercel.json": `{"installCommand":"pnpm i","buildCommand":"pnpm build","outputDirectory":"dist","headers":[{"source":"/:path*","headers":[{"key":"X-Foo","value":"bar"}]}]}`,
		"railway.toml": `[deploy]
startCommand = "echo railway"
`,
		"startship.yaml": `pipeline:
  build:
    commands: ["echo native"]
  deploy:
    port: 1234
    static: false
`,
	})
	c := ReadExternal(dir)
	raw, err := ReadNative(dir)
	if err != nil {
		t.Fatal(err)
	}
	p, err := ResolveSettings(Pipeline{
		Build:  Build{Image: "node:22", Commands: []string{"npm ci", "npm run build"}},
		Deploy: Deploy{Port: 3000, Command: "npm start"},
	}, c, Settings{"deploy.port": 4567, "deploy.artifact": "public"}, NativeSettings(raw, "."), nil)
	if err != nil || p.Deploy.Port != 1234 || p.Deploy.Static || p.Deploy.Artifact != "public" || p.Deploy.Command != "npm start" ||
		len(p.Deploy.Headers) != 1 || !reflect.DeepEqual(p.BuildSteps(), []string{"echo native"}) {
		t.Fatalf("resolution: %+v: %v", p, err)
	}
	byTarget := map[string]ExternalField{}
	for _, f := range c[0].Fields {
		byTarget[f.Target] = f
	}
	for target, expected := range map[string]string{
		"build.build_command": "startship.yaml", "build.install_command": "startship.yaml", "deploy.artifact": "manual",
		"deploy.static": "startship.yaml", "deploy.headers": "external",
	} {
		if f := byTarget[target]; f.Source != expected {
			t.Errorf("%s: %+v", target, f)
		}
	}
	if c[1].Fields[0].Source != "other external config" || c[1].Fields[0].Value != "npm start" || len(c[0].Warnings) == 0 {
		t.Fatalf("other config: %+v", c)
	}
}

func TestExternalEnvDoesNotExposeManualValues(t *testing.T) {
	dir := configFiles(t, map[string]string{"fly.toml": `[env]
DEBUG = "true"
DB = "local"
CACHE = "off"
`})
	c := ReadExternal(dir)
	p, err := ResolveSettings(Pipeline{Build: Build{Image: "alpine"}}, c, nil, Settings{"deploy.env": map[string]string{"CACHE": "on"}},
		map[string]string{"DB": "dashboard-value", "CACHE": "other"})
	if err != nil || !reflect.DeepEqual(p.Deploy.Env, map[string]string{"CACHE": "on"}) ||
		!reflect.DeepEqual(p.Deploy.EnvDefaults, map[string]string{"DEBUG": "true", "DB": "local", "CACHE": "off"}) {
		t.Fatalf("env resolution: %+v (%v)", p.Deploy.Env, err)
	}
	for _, field := range c[0].Fields {
		if field.Target == "deploy.env.DB" && (field.Source != "manual" || field.Value != nil) {
			t.Fatalf("manual value must be hidden: %+v", field)
		}
	}
}

func TestDeclarativeDockerfileCommandOverride(t *testing.T) {
	base := Pipeline{Build: Build{Dockerfile: "Dockerfile"}, Deploy: Deploy{Command: "legacy Procfile command"}}
	dir := configFiles(t, map[string]string{"railway.json": `{"deploy":{"startCommand":"./server"}}`})
	p, err := ResolveSettings(base, ReadExternal(dir), Settings{"deploy.command": "./manual"}, nil, nil)
	if err != nil || !p.Deploy.CommandOverride || p.Deploy.Command != "./manual" {
		t.Fatalf("declarative command: %+v (%v)", p.Deploy, err)
	}
	p, err = ResolveSettings(base, nil, nil, Settings{"deploy.health_path": "/health"}, nil)
	if err != nil || p.Deploy.CommandOverride {
		t.Fatalf("unrelated settings must not override a Dockerfile entrypoint: %+v (%v)", p.Deploy, err)
	}
}

func TestUnsafeExternalFieldsAreNotApplied(t *testing.T) {
	dir := configFiles(t, map[string]string{"vercel.json": `{
		"outputDirectory":"../outside",
		"crons":[{"schedule":"* * * * *","path":"//example.org"}],
		"headers":[{"source":"/","headers":[{"key":"Connection","value":"close"}]}],
		"rewrites":[{"source":"/x","destination":"https://example.org"}]
	}`})
	if err := os.Symlink(filepath.Join(dir, "vercel.json"), filepath.Join(dir, "railway.json")); err != nil {
		t.Fatal(err)
	}
	c := ReadExternal(dir)
	if len(c) != 2 || len(c[0].settings) != 0 || len(c[0].Warnings) < 4 || !strings.Contains(c[1].Warnings[0], "regular") {
		t.Fatalf("%+v", c)
	}
}
