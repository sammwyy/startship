package pipeline

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAutomaticFrameworkPipelines(t *testing.T) {
	for _, tc := range []struct {
		name, id, artifact, command, image string
		files                              map[string]string
		build                              []string
	}{
		{"Astro static", "astro", "site", "", "node:20-alpine",
			map[string]string{"package.json": `{"dependencies":{"astro":"5"},"scripts":{"build":"astro build"},"engines":{"node":"22"}}`, "astro.config.mjs": `export default defineConfig({ outDir: './site' });`, ".nvmrc": "v20.19.0\n", "package-lock.json": ""},
			[]string{"npm ci", "npm run build"}},
		{"Astro standalone", "astro", "", "env HOST=0.0.0.0 node dist/server/entry.mjs", "",
			map[string]string{"astro.config.ts": `import node from '@astrojs/node'; export default defineConfig({ output: 'server', adapter: node({ mode: 'standalone' }) });`},
			[]string{"npm install", "npm exec --no -- astro build"}},
		{"SvelteKit static", "sveltekit", "www", "", "",
			map[string]string{"svelte.config.js": `import adapter from '@sveltejs/adapter-static'; const config = {kit: {adapter: adapter({pages: 'www', assets: 'www'})}}; export default config;`, "pnpm-lock.yaml": ""},
			[]string{"npm install --global --force corepack@0.34.5 && corepack enable && pnpm install --frozen-lockfile", "pnpm exec vite build"}},
		{"SvelteKit node", "sveltekit", "", "env HOST=0.0.0.0 node output/index.js", "",
			map[string]string{"svelte.config.cjs": `const adapter = require('@sveltejs/adapter-node'); module.exports = {kit: {adapter: adapter({out: 'output'})}};`, "package.json": `{"scripts":{"build":"vite build"}}`},
			[]string{"npm install", "npm run build"}},
		{"Svelte with Vite", "vite", "web", "", "",
			map[string]string{"svelte.config.js": "", "package.json": `{"dependencies":{"svelte":"5"},"devDependencies":{"vite":"7"},"scripts":{"build":"vite build"}}`, "vite.config.ts": `export default defineConfig({ build: {outDir: 'web'} });`, "bun.lock": ""},
			[]string{"npm install --global bun && bun install --frozen-lockfile", "bun run build"}},
		{"Next export", "nextjs", "out", "", "",
			map[string]string{"next.config.mjs": `export default { 'output': 'export' };`},
			[]string{"npm install", "npm exec --no -- next build"}},
		{"Next standalone", "nextjs", "", "env HOSTNAME=0.0.0.0 node output/standalone/server.js", "",
			map[string]string{"next.config.mjs": `export default { output: 'standalone', distDir: 'output' };`},
			[]string{"npm install", "npm exec --no -- next build", "if [ -d public ]; then cp -R public output/standalone/; fi; mkdir -p output/standalone/output && cp -R output/static output/standalone/output/"}},
		{"Next server", "nextjs", "", "yarn run start", "",
			map[string]string{"package.json": `{"devDependencies":{"next":"15"},"scripts":{"build":"next build","start":"next start"}}`, "next.config.ts": `export default { /* output: 'export' */ output: 'export' + postfix };`, "yarn.lock": ""},
			[]string{"npm install --global --force corepack@0.34.5 && corepack enable && yarn install --frozen-lockfile", "yarn run build"}},
		{"Nuxt generate", "nuxt", ".output/public", "", "",
			map[string]string{"package.json": `{"devDependencies":{"nuxt":"4"},"scripts":{"build":"nuxt build", "generate":"nuxt generate"}}`, "nuxt.config.ts": `export default defineNuxtConfig({ssr: false});`},
			[]string{"npm install", "npm run generate"}},
		{"Nuxt SPA via server", "nuxt", "", "env NITRO_HOST=0.0.0.0 node output/server/index.mjs", "",
			map[string]string{"nuxt.config.ts": `export default defineNuxtConfig({ssr: false, nitro: {output: {dir: 'output'}}});`},
			[]string{"npm install", "npm exec --no -- nuxt build"}},
		{"React Router SPA", "remix", "output/client", "", "",
			map[string]string{"react-router.config.ts": `export default { ssr: false, buildDirectory: 'output' } satisfies Config;`},
			[]string{"npm install", "npm exec --no -- react-router build"}},
		{"Remix classic", "remix", "", "env HOST=0.0.0.0 npm exec --no -- remix-serve build/index.js", "",
			map[string]string{"package.json": `{"dependencies":{"@remix-run/react":"2"}}`},
			[]string{"npm install", "npm exec --no -- remix build"}},
		{"Gatsby", "gatsby", "public", "", "",
			map[string]string{"gatsby-config.ts": ""},
			[]string{"npm install", "npm exec --no -- gatsby build"}},
		{"Docusaurus", "docusaurus", "build", "", "",
			map[string]string{"package.json": `{"dependencies":{"@docusaurus/core":"3"},"scripts":{"build":"docusaurus build"}}`},
			[]string{"npm install", "npm run build"}},
		{"Angular browser", "angular", "out", "", "",
			map[string]string{"package.json": `{"dependencies":{"@angular/core":"20"},"scripts":{"build":"ng build"}}`},
			[]string{"npm install", "npm run build -- --output-path=out", angularBrowserOutput}},
		{"Hugo", "hugo", "site", "", "ghcr.io/gohugoio/hugo:v0.153.0",
			map[string]string{"hugo.yml": "publishDir: site\n"},
			[]string{"hugo --minify"}},
		{"Plain static", "static", "", "", "alpine:3.23",
			map[string]string{"index.html": "<h1>Hello</h1>"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := fixture(t, tc.files)
			if got := DetectTemplate(dir); got != tc.id {
				t.Fatalf("template = %q, want %q", got, tc.id)
			}
			p, err := ResolveAutomatic(tc.id, dir)
			if err != nil {
				t.Fatal(err)
			}
			static := tc.artifact != "" || tc.id == "static"
			if p.Deploy.Static != static || p.Deploy.Artifact != tc.artifact || p.Deploy.Command != tc.command || (!static && p.Deploy.Port != 3000) {
				t.Fatalf("unexpected deployment: %+v", p.Deploy)
			}
			image := tc.image
			if image == "" {
				image = "node:22-alpine"
			}
			if p.Build.Image != image || !slices.Equal(p.Build.Commands, tc.build) {
				t.Fatalf("unexpected build: %+v", p.Build)
			}
		})
	}
}

func TestFrameworkInferenceOnlyReadsLiteralConfig(t *testing.T) {
	dir := fixture(t, map[string]string{"next.config.js": `
		require('fs').writeFileSync('executed', '');
		const unrelated = "{output: 'export'}";
		const examples = { output: 'export' };
		// export default { output: 'export' };
		export default { output: process.env.OUTPUT };
	`})
	p, err := ResolveAutomatic("nextjs", dir)
	if err != nil || p.Deploy.Static {
		t.Fatalf("expected normal Next server: %+v, %v", p.Deploy, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "executed")); !os.IsNotExist(err) {
		t.Fatalf("config was executed: %v", err)
	}
	target := fixture(t, map[string]string{"next.config.js": `export default { output: 'export' }`})
	symlink := t.TempDir()
	if err := os.Symlink(filepath.Join(target, "next.config.js"), filepath.Join(symlink, "next.config.js")); err != nil {
		t.Fatal(err)
	}
	p, err = ResolveAutomatic("nextjs", symlink)
	if err != nil || p.Deploy.Static {
		t.Fatalf("symlink used as config: %+v, %v", p.Deploy, err)
	}
}

func TestUnsupportedFrameworkAdaptersRequireExplicitPipeline(t *testing.T) {
	for _, tc := range []struct{ id, config, body string }{
		{"astro", "astro.config.js", `import adapter from '@astrojs/node'; export default { output: 'server', adapter: adapter({mode: 'middleware'}) };`},
		{"sveltekit", "svelte.config.js", `import adapter from '@sveltejs/adapter-auto'; export default { kit: {adapter: adapter()} };`},
		{"nuxt", "nuxt.config.ts", `export default defineNuxtConfig({ nitro: { preset: 'cloudflare' } });`},
	} {
		t.Run(tc.id, func(t *testing.T) {
			dir := fixture(t, map[string]string{tc.config: tc.body})
			if _, err := ResolveAutomatic(tc.id, dir); err == nil || !strings.Contains(err.Error(), "explicit pipeline") {
				t.Fatalf("expected manual configuration guidance, got %v", err)
			}
			if _, err := Resolve(tc.id, dir); err != nil {
				t.Fatal(err)
			}
		})
	}
}
