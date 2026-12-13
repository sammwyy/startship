package pipeline

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/sammwyy/startship/internal/detect"
	"gopkg.in/yaml.v3"
)

type frameworkPackage struct {
	Dependencies, DevDependencies map[string]json.RawMessage
	Scripts                       map[string]string
	Engines                       struct{ Node string }
}

func readFrameworkPackage(dir string) (pkg frameworkPackage) {
	_ = json.Unmarshal(readFrameworkFile(dir, "package.json"), &pkg)
	return pkg
}

func (p frameworkPackage) has(dependency string) bool {
	return p.Dependencies[dependency] != nil || p.DevDependencies[dependency] != nil
}

const maxFrameworkFile = 1 << 20

func readFrameworkFile(dir, name string) []byte {
	name = filepath.Join(dir, name)
	if info, err := os.Lstat(name); err != nil || !info.Mode().IsRegular() || info.Size() > maxFrameworkFile {
		return nil
	}
	f, err := os.Open(name)
	if err != nil {
		return nil
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, maxFrameworkFile+1))
	if err != nil || len(b) > maxFrameworkFile {
		return nil
	}
	return b
}

var frameworkConfigExtensions = []string{".js", ".mjs", ".ts", ".cjs", ".mts", ".cts"}

// Tokenize only enough JavaScript to recognize literal properties and adapter imports.
// In particular, a comment, template string, or computed value isn't a setting.
var configToken = regexp.MustCompile("(?s)/\\*.*?\\*/|//[^\\n]*|\"(?:\\\\.|[^\"\\\\])*\"|'(?:\\\\.|[^'\\\\])*'|`(?:\\\\.|[^`\\\\])*`|[A-Za-z_$][\\w$]*|[^\\s]")

type configTokens []string

func frameworkConfig(dir, name string) configTokens {
	for _, ext := range frameworkConfigExtensions {
		if b := readFrameworkFile(dir, name+ext); b != nil {
			var tokens configTokens
			for _, s := range configToken.FindAllString(string(b), -1) {
				if !strings.HasPrefix(s, "//") && !strings.HasPrefix(s, "/*") {
					tokens = append(tokens, s)
				}
			}
			return tokens
		}
	}
	return nil
}

func quoted(s string) string {
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') {
		return s[1 : len(s)-1]
	}
	return ""
}

func (c configTokens) property(name string) int {
	depth := 0
	for i := 1; i+2 < len(c); i++ {
		switch c[i-1] {
		case "{", "(", "[":
			depth++
		case "}", ")", "]":
			depth--
		}
		if depth == 1 && (c[i-1] == "{" || c[i-1] == ",") && (c[i] == name || quoted(c[i]) == name) && c[i+1] == ":" {
			return i + 2
		}
	}
	return -1
}

func (c configTokens) literal(name string) string {
	i := c.property(name)
	if i < 0 || i+1 == len(c) || (c[i+1] != "," && c[i+1] != "}") {
		return ""
	}
	if c[i] == "false" || c[i] == "true" {
		return c[i]
	}
	return quoted(c[i])
}

func (c configTokens) object(name string) configTokens {
	return c.objectAt(c.property(name))
}

func (c configTokens) objectAt(i int) configTokens {
	if i < 0 || i >= len(c) || c[i] != "{" {
		return nil
	}
	depth := 0
	for j := i; j < len(c); j++ {
		switch c[j] {
		case "{":
			depth++
		case "}":
			depth--
			if depth == 0 {
				return c[i : j+1]
			}
		}
	}
	return nil
}

func (c configTokens) exportedObject() configTokens {
	value := -1
	for i := 0; i+2 < len(c); i++ {
		if c[i] == "export" && c[i+1] == "default" {
			value = i + 2
			break
		}
		if i+4 < len(c) && c[i] == "module" && c[i+1] == "." && c[i+2] == "exports" && c[i+3] == "=" {
			value = i + 4
			break
		}
	}
	if value < 0 {
		return nil
	}
	if c[value] != "{" && (value+1 == len(c) || c[value+1] != "(") {
		for i := 0; i+2 < value; i++ {
			if (c[i] == "const" || c[i] == "let") && c[i+1] == c[value] {
				for j := i + 2; j+1 < value && c[j] != ";"; j++ {
					if c[j] == "=" {
						value = j + 1
						break
					}
				}
				break
			}
		}
	}
	if (c[value] == "defineConfig" || c[value] == "defineNuxtConfig") && value+1 < len(c) && c[value+1] == "(" {
		value += 2
	}
	return c.objectAt(value)
}

func (c configTokens) callObject(name string) configTokens {
	for i := 0; i+2 < len(c); i++ {
		if c[i] == name && c[i+1] == "(" {
			return c.objectAt(i + 2)
		}
	}
	return nil
}

func (c configTokens) adapter(config configTokens) (string, configTokens) {
	at := config.property("adapter")
	if at < 0 || at+1 == len(config) || config[at+1] != "(" {
		return "", nil
	}
	binding := config[at]
	for i, token := range c {
		from := i >= 3 && c[i-3] == "import" && c[i-2] == binding && c[i-1] == "from"
		require := i >= 4 && c[i-4] == binding && c[i-3] == "=" && c[i-2] == "require" && c[i-1] == "("
		if !from && !require {
			continue
		}
		module := quoted(token)
		return module, config.objectAt(at + 2)
	}
	return "", nil
}

var frameworkPath = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)

func outputPath(value, fallback string) string {
	clean := path.Clean(value)
	if !frameworkPath.MatchString(value) || !safePath(value) || clean == "." || strings.HasPrefix(clean, "-") {
		return fallback
	}
	return clean
}

var nodeVersionFile = regexp.MustCompile(`^v?([1-9][0-9]?)(?:\.[0-9]+){0,2}$`)

func frameworkBuild(dir string, pkg frameworkPackage, p *Pipeline) (run, local string) {
	major := detect.NodeMajor(pkg.Engines.Node)
	if m := nodeVersionFile.FindStringSubmatch(strings.TrimSpace(string(readFrameworkFile(dir, ".nvmrc")))); m != nil {
		major, _ = strconv.Atoi(m[1])
	}
	p.Build.Image = fmt.Sprintf("node:%d-alpine", major)
	install, run, local := "npm install", "npm run", "npm exec --no --"
	corepack := "npm install --global --force corepack@0.34.5 && corepack enable && "
	if major < 20 {
		corepack = "npm install --global --force corepack@0.31.0 && corepack enable && "
	}
	switch {
	case exists(dir, "pnpm-lock.yaml"):
		install, run, local = corepack+"pnpm install --frozen-lockfile", "pnpm run", "pnpm exec"
	case exists(dir, "yarn.lock"):
		install, run, local = corepack+"yarn install --frozen-lockfile", "yarn run", "yarn exec"
	case exists(dir, "bun.lock") || exists(dir, "bun.lockb"):
		install, run, local = "npm install --global bun && bun install --frozen-lockfile", "bun run", "bun run"
	case exists(dir, "package-lock.json") || exists(dir, "npm-shrinkwrap.json"):
		install = "npm ci"
	}
	p.Build.Commands = []string{install}
	return run, local
}

func nodeFramework(id string) bool {
	switch id {
	case "astro", "sveltekit", "nextjs", "nuxt", "vite", "remix", "gatsby", "docusaurus", "angular":
		return true
	}
	return false
}

func inferFramework(id, dir string, p *Pipeline) error {
	if id == "hugo" {
		p.Deploy.Artifact = hugoArtifact(dir)
		return nil
	}
	pkg := readFrameworkPackage(dir)
	run, local := frameworkBuild(dir, pkg, p)
	build := func(script, fallback string) {
		switch {
		case pkg.Scripts[script] != "":
			p.Build.Commands = append(p.Build.Commands, run+" "+script)
		case fallback != "":
			p.Build.Commands = append(p.Build.Commands, local+" "+fallback)
		}
	}
	static := func(artifact string) {
		p.Deploy.Static, p.Deploy.Artifact, p.Deploy.Command = true, artifact, ""
	}
	server := func(command string) {
		p.Deploy.Static, p.Deploy.Artifact, p.Deploy.Command = false, "", command
		p.Deploy.Port = 3000
	}
	manual := func(reason string) error {
		return fmt.Errorf("%s; choose an explicit pipeline in Configuration → Pipeline", reason)
	}
	switch id {
	case "astro":
		build("build", "astro build")
		tokens := frameworkConfig(dir, "astro.config")
		c := tokens.exportedObject()
		out := outputPath(c.literal("outDir"), "dist")
		adapter, options := tokens.adapter(c)
		if c.property("adapter") < 0 && c.literal("output") != "server" && c.literal("output") != "hybrid" {
			static(out)
		} else if adapter == "@astrojs/node" && options.literal("mode") != "middleware" {
			entry := path.Join(out, "server", "entry.mjs")
			server("env HOST=0.0.0.0 node " + entry)
		} else {
			return manual("Astro server output needs the standalone @astrojs/node adapter")
		}
	case "sveltekit":
		build("build", "vite build")
		tokens := frameworkConfig(dir, "svelte.config")
		adapter, options := tokens.adapter(tokens.exportedObject().object("kit"))
		switch adapter {
		case "@sveltejs/adapter-static":
			static(outputPath(options.literal("pages"), "build"))
		case "@sveltejs/adapter-node":
			server("env HOST=0.0.0.0 node " + path.Join(outputPath(options.literal("out"), "build"), "index.js"))
		default:
			return manual("SvelteKit needs adapter-node or adapter-static for automatic deployment")
		}
	case "nextjs":
		build("build", "next build")
		c := frameworkConfig(dir, "next.config").exportedObject()
		dist := outputPath(c.literal("distDir"), ".next")
		switch c.literal("output") {
		case "export":
			static(outputPath(c.literal("distDir"), "out"))
		case "standalone":
			standalone := path.Join(dist, "standalone")
			p.Build.Commands = append(p.Build.Commands, "if [ -d public ]; then cp -R public "+standalone+"/; fi; mkdir -p "+standalone+"/"+dist+" && cp -R "+dist+"/static "+standalone+"/"+dist+"/")
			server("env HOSTNAME=0.0.0.0 node " + standalone + "/server.js")
		default:
			if pkg.Scripts["start"] != "" {
				server(run + " start")
			} else {
				server(local + " next start --hostname 0.0.0.0")
			}
		}
	case "nuxt":
		c := frameworkConfig(dir, "nuxt.config").exportedObject()
		nitro := c.object("nitro")
		out := nitro.object("output")
		output := outputPath(out.literal("dir"), ".output")
		if nuxtGenerate.MatchString(pkg.Scripts["build"]) {
			build("build", "")
			static(outputPath(out.literal("publicDir"), path.Join(output, "public")))
		} else if pkg.Scripts["generate"] != "" && (pkg.Scripts["build"] == "" || c.literal("ssr") == "false") {
			build("generate", "")
			static(outputPath(out.literal("publicDir"), path.Join(output, "public")))
		} else {
			if preset := nitro.literal("preset"); preset != "" && preset != "node-server" && preset != "node_server" {
				return manual("This Nuxt Nitro preset is not a Node server")
			}
			build("build", "nuxt build")
			server("env NITRO_HOST=0.0.0.0 node " + path.Join(outputPath(out.literal("serverDir"), path.Join(output, "server")), "index.mjs"))
		}
	case "vite":
		build("build", "vite build")
		c := frameworkConfig(dir, "vite.config").exportedObject().object("build")
		if ssr := c.literal("ssr"); (ssr != "" && ssr != "false") || strings.Contains(pkg.Scripts["build"], "--ssr") {
			if pkg.Scripts["start"] == "" {
				return manual("Vite SSR needs a production start script")
			}
			server(run + " start")
		} else {
			static(outputPath(c.literal("outDir"), "dist"))
		}
	case "remix":
		router := frameworkConfig(dir, "react-router.config")
		if pkg.has("@react-router/dev") || len(router) != 0 {
			build("build", "react-router build")
			router = router.exportedObject()
			out := outputPath(router.literal("buildDirectory"), "build")
			if router.literal("ssr") == "false" {
				static(path.Join(out, "client"))
			} else if pkg.Scripts["start"] != "" {
				server("env HOST=0.0.0.0 " + run + " start")
			} else {
				server("env HOST=0.0.0.0 " + local + " react-router-serve " + path.Join(out, "server", outputPath(router.literal("serverBuildFile"), "index.js")))
			}
		} else {
			tokens := frameworkConfig(dir, "vite.config")
			classic := len(tokens) == 0
			vite := tokens.exportedObject().callObject("remix")
			command := "remix vite:build"
			if classic {
				command = "remix build"
			}
			build("build", command)
			out := outputPath(vite.literal("buildDirectory"), "build")
			if !classic && vite.literal("ssr") == "false" {
				static(path.Join(out, "client"))
			} else if pkg.Scripts["start"] != "" {
				server("env HOST=0.0.0.0 " + run + " start")
			} else {
				entry := path.Join(out, "server", outputPath(vite.literal("serverBuildFile"), "index.js"))
				if classic {
					entry = outputPath(frameworkConfig(dir, "remix.config").exportedObject().literal("serverBuildPath"), "build/index.js")
				}
				server("env HOST=0.0.0.0 " + local + " remix-serve " + entry)
			}
		}
	case "gatsby":
		build("build", "gatsby build")
		static("public")
	case "docusaurus":
		build("build", "docusaurus build")
		static("build")
	case "angular":
		build("build", "ng build")
		config := readFrameworkFile(dir, "angular.json")
		if angularServerOutput.Match(config) {
			if pkg.Scripts["start"] == "" || strings.Contains(pkg.Scripts["start"], "ng serve") {
				return manual("Angular server output needs a production start script")
			}
			server("env HOST=0.0.0.0 " + run + " start")
		} else {
			separator := " "
			if run == "npm run" && pkg.Scripts["build"] != "" {
				separator = " -- "
			}
			p.Build.Commands[1] += separator + "--output-path=out"
			p.Build.Commands = append(p.Build.Commands, angularBrowserOutput)
			static("out")
		}
	}
	return nil
}

var nuxtGenerate = regexp.MustCompile(`(?:^|\s)(?:nuxt|nuxi)\s+generate(?:\s|$)`)
var angularServerOutput = regexp.MustCompile(`"outputMode"\s*:\s*"server"`)

var hugoConfigs = []string{"hugo.toml", "hugo.yaml", "hugo.yml", "hugo.json"}

func hugoArtifact(dir string) string {
	for _, name := range hugoConfigs {
		b := readFrameworkFile(dir, name)
		if b == nil {
			continue
		}
		var settings struct {
			PublishDir string `toml:"publishDir" yaml:"publishDir" json:"publishDir"`
		}
		var err error
		switch filepath.Ext(name) {
		case ".toml":
			_, err = toml.Decode(string(b), &settings)
		case ".yaml", ".yml":
			err = yaml.Unmarshal(b, &settings)
		case ".json":
			err = json.Unmarshal(b, &settings)
		}
		if err == nil {
			return outputPath(settings.PublishDir, "public")
		}
	}
	return "public"
}
