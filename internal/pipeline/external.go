package pipeline

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/BurntSushi/toml"
	"gopkg.in/yaml.v3"
)

type Settings map[string]any

type ExternalField struct {
	Name   string `json:"name"`
	Target string `json:"target"`
	Source string `json:"source"`
	Value  any    `json:"value"`
}

type ExternalConfig struct {
	File     string          `json:"file"`
	Platform string          `json:"platform"`
	Fields   []ExternalField `json:"fields"`
	Warnings []string        `json:"warnings"`
	settings Settings
	targets  map[string]string
}

var declarativeFiles = []struct {
	file, platform string
	parse          func(*ExternalConfig, Settings)
}{
	{"vercel.json", "Vercel", parseVercel},
	{"railway.toml", "Railway", parseRailway},
	{"railway.json", "Railway", parseRailway},
	{"render.yaml", "Render", parseRender},
	{"fly.toml", "Fly.io", parseFly},
}

func readSettings(dir, filename string) (Settings, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(filename)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 256<<10 {
		return nil, fmt.Errorf("expected a regular config file under 256 KiB")
	}
	file, err := root.Open(filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, (256<<10)+1))
	if err != nil || len(raw) > 256<<10 {
		return nil, fmt.Errorf("could not read config file under 256 KiB")
	}
	out := Settings{}
	switch filepath.Ext(filename) {
	case ".json":
		err = json.Unmarshal(raw, &out)
	case ".toml":
		err = toml.Unmarshal(raw, &out)
	case ".yaml":
		var decoded any
		if err = yaml.Unmarshal(raw, &decoded); err == nil {
			raw, err = json.Marshal(decoded)
		}
		if err == nil {
			err = json.Unmarshal(raw, &out)
		}
	}
	if err != nil || out == nil {
		return nil, fmt.Errorf("invalid %s configuration", strings.TrimPrefix(filepath.Ext(filename), "."))
	}
	return out, nil
}

func ReadExternal(dir string) []ExternalConfig {
	var configs []ExternalConfig
	for _, file := range declarativeFiles {
		settings, err := readSettings(dir, file.file)
		if settings == nil && err == nil {
			continue
		}
		config := ExternalConfig{File: file.file, Platform: file.platform, settings: Settings{}, targets: map[string]string{}, Fields: []ExternalField{}, Warnings: []string{}}
		if err != nil {
			config.warn(err.Error())
		} else {
			file.parse(&config, settings)
		}
		configs = append(configs, config)
	}
	if len(configs) > 1 {
		configs[0].warn("Multiple external configs found; " + configs[0].File + " takes precedence.")
		for i := 1; i < len(configs); i++ {
			configs[i].warn("Not applied because " + configs[0].File + " takes precedence.")
		}
	}
	return configs
}

func (c *ExternalConfig) warn(message string) {
	c.Warnings = append(c.Warnings, message)
}

func (c *ExternalConfig) set(name, target string, value any) {
	c.settings[target] = value
	c.targets[target] = name
}

func object(v any) Settings {
	if m, ok := v.(Settings); ok {
		return m
	}
	m, _ := v.(map[string]any)
	return m
}

func keys(m Settings) []string {
	result := make([]string, 0, len(m))
	for key := range m {
		result = append(result, key)
	}
	sort.Strings(result)
	return result
}

func unknown(c *ExternalConfig, scope string, values Settings, supported string) {
	for _, key := range keys(values) {
		if !strings.Contains(" "+supported+" ", " "+key+" ") || strings.ContainsAny(key, " \t\r\n") {
			c.warn("Unsupported field: " + scope + key)
		}
	}
}

func cast[T any](raw any) (T, bool) {
	var value T
	b, err := json.Marshal(raw)
	ok := err == nil && raw != nil && json.Unmarshal(b, &value) == nil
	return value, ok
}

func take[T any](c *ExternalConfig, values Settings, key, name, target string, ok func(T) bool) {
	if raw, exists := values[key]; exists {
		value, decoded := cast[T](raw)
		if !decoded || (ok != nil && !ok(value)) {
			c.warn("Invalid or unsupported value: " + name)
		} else {
			c.set(name, target, value)
		}
	}
}

func readCommand(c *ExternalConfig, values Settings, key, name, target string) {
	take(c, values, key, name, target, func(s string) bool { return !strings.ContainsAny(s, "\x00\r\n") })
}

func readHealth(c *ExternalConfig, values Settings, key, name string) {
	take(c, values, key, name, "deploy.health_path", localURL)
}

func readPort(c *ExternalConfig, values Settings, key, name string) {
	take(c, values, key, name, "deploy.port", func(n int) bool { return n > 0 && n <= 65535 })
}

func parseVercel(c *ExternalConfig, raw Settings) {
	readCommand(c, raw, "buildCommand", "buildCommand", "build.build_command")
	readCommand(c, raw, "installCommand", "installCommand", "build.install_command")
	take(c, raw, "outputDirectory", "outputDirectory", "deploy.artifact", func(s string) bool { return s != "" && safePath(s) })
	if _, ok := c.settings["deploy.artifact"]; ok {
		c.set("outputDirectory", "deploy.static", true)
	}
	take(c, raw, "crons", "crons", "deploy.crons", func(jobs []HTTPJob) bool {
		return (Pipeline{Deploy: Deploy{Cron: jobs}}).validateDeclarative() == nil
	})
	for _, key := range []string{"rewrites", "redirects", "headers"} {
		if list, ok := cast[[]Settings](raw[key]); ok {
			var routes []RouteRule
			var headers []HeaderRule
			for _, row := range list {
				if _, has := row["has"]; has || row["missing"] != nil {
					c.warn("Unsupported request conditions in " + key)
					continue
				}
				source, _ := row["source"].(string)
				destination, _ := row["destination"].(string)
				rule := RouteRule{Source: source, Destination: destination}
				d := Deploy{}
				switch key {
				case "rewrites":
					d.Rewrites = []RouteRule{rule}
				case "redirects":
					rule.StatusCode = 307
					if row["permanent"] == true {
						rule.StatusCode = 308
					}
					if code, ok := cast[int](row["statusCode"]); ok {
						rule.StatusCode = code
					}
					d.Redirects = []RouteRule{rule}
				case "headers":
					h, _ := cast[[]Header](row["headers"])
					d.Headers = []HeaderRule{{Source: source, Headers: h}}
				}
				if (Pipeline{Deploy: d}).validateDeclarative() != nil || (key == "headers" && len(d.Headers[0].Headers) == 0) {
					c.warn("Unsupported or invalid rule in " + key)
					continue
				}
				if key == "headers" {
					headers = append(headers, d.Headers...)
				} else {
					routes = append(routes, rule)
				}
			}
			if len(headers) > 0 {
				c.set(key, "deploy."+key, headers)
			} else if len(routes) > 0 {
				c.set(key, "deploy."+key, routes)
			}
		} else if _, exists := raw[key]; exists {
			c.warn("Invalid list: " + key)
		}
	}
	unknown(c, "", raw, "$schema buildCommand installCommand outputDirectory crons rewrites redirects headers")
}

func parseRailway(c *ExternalConfig, raw Settings) {
	build, deploy := object(raw["build"]), object(raw["deploy"])
	if builder, ok := build["builder"].(string); ok {
		switch strings.ToUpper(builder) {
		case "NIXPACKS":
			c.set("build.builder", "build.engine", "nixpacks")
		case "DOCKERFILE":
			c.set("build.builder", "build.engine", "docker")
			if build["dockerfilePath"] == nil {
				c.set("build.builder", "build.dockerfile", "Dockerfile")
			}
		default:
			c.warn("Unsupported Railway builder; using the Startship build engine.")
		}
	}
	take(c, build, "dockerfilePath", "build.dockerfilePath", "build.dockerfile", func(s string) bool { return s != "" && safePath(s) })
	readCommand(c, build, "buildCommand", "build.buildCommand", "build.build_command")
	readCommand(c, deploy, "startCommand", "deploy.startCommand", "deploy.command")
	take(c, build, "watchPatterns", "build.watchPatterns", "deploy.watch_patterns", ValidWatchPatterns)
	readHealth(c, deploy, "healthcheckPath", "deploy.healthcheckPath")
	if policy, ok := deploy["restartPolicyType"].(string); ok {
		policies := map[string]string{"ALWAYS": "always", "ON_FAILURE": "on-failure", "NEVER": "no"}
		if v, ok := policies[strings.ToUpper(policy)]; ok {
			c.set("deploy.restartPolicyType", "deploy.restart_policy", v)
		} else {
			c.warn("Unsupported Railway restart policy.")
		}
	}
	unknown(c, "", raw, "$schema build deploy")
	unknown(c, "build.", build, "builder dockerfilePath buildCommand watchPatterns")
	unknown(c, "deploy.", deploy, "startCommand healthcheckPath restartPolicyType")
}

func parseRender(c *ExternalConfig, raw Settings) {
	unknown(c, "", raw, "services")
	services, _ := cast[[]Settings](raw["services"])
	if len(services) > 1 {
		c.warn("Multiple Render services found; only the first web or static service is used.")
	}
	for _, service := range services {
		if kind, _ := service["type"].(string); kind != "" && kind != "web" && kind != "static" {
			continue
		}
		readCommand(c, service, "buildCommand", "services.buildCommand", "build.build_command")
		readCommand(c, service, "startCommand", "services.startCommand", "deploy.command")
		readPort(c, service, "port", "services.port")
		readHealth(c, service, "healthCheckPath", "services.healthCheckPath")
		take(c, service, "staticPublishPath", "services.staticPublishPath", "deploy.artifact", func(s string) bool { return s != "" && safePath(s) })
		if _, ok := c.settings["deploy.artifact"]; ok {
			c.set("services.staticPublishPath", "deploy.static", true)
		}
		vars := Settings{}
		entries, _ := cast[[]Settings](service["envVars"])
		for _, entry := range entries {
			key, _ := entry["key"].(string)
			value := entry["value"]
			if entry["sync"] == false || value == nil || entry["generateValue"] == true || entry["fromService"] != nil || entry["fromDatabase"] != nil || entry["fromGroup"] != nil {
				c.warn("Unsupported Render secret or environment reference; configure it in Startship.")
				continue
			}
			vars[key] = value
		}
		if _, explicit := c.settings["deploy.port"]; !explicit {
			if v, ok := vars["PORT"].(string); ok {
				readEnvPort(c, v, "services.envVars.PORT")
			}
			if v, ok := vars["PORT"].(float64); ok {
				readPort(c, Settings{"PORT": v}, "PORT", "services.envVars.PORT")
			}
		}
		if _, mapped := c.settings["deploy.port"]; mapped {
			delete(vars, "PORT")
		}
		readEnv(c, vars, "services.envVars")
		unknown(c, "services.", service, "type name buildCommand startCommand port healthCheckPath staticPublishPath envVars")
		return
	}
	if len(services) > 0 {
		c.warn("No supported Render web or static service found.")
	}
}

func readEnvPort(c *ExternalConfig, value, name string) {
	if n, err := strconv.Atoi(value); err == nil {
		readPort(c, Settings{"port": n}, "port", name)
	} else {
		c.warn("Invalid port: " + name)
	}
}

func readEnv(c *ExternalConfig, raw Settings, field string) {
	env := map[string]string{}
	for _, key := range keys(raw) {
		var value string
		switch v := raw[key].(type) {
		case string:
			value = v
		case bool, float64, int64:
			value = fmt.Sprint(v)
		default:
			c.warn("Unsupported environment value in " + field)
			continue
		}
		if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
			c.warn("Invalid environment entry in " + field)
			continue
		}
		env[key] = value
	}
	if len(env) != 0 {
		c.set(field, "deploy.env", env)
	}
}

func parseFly(c *ExternalConfig, raw Settings) {
	build, http := object(raw["build"]), object(raw["http_service"])
	readCommand(c, build, "command", "build.command", "build.build_command")
	for _, alias := range []string{"build_command", "buildCommand"} {
		readCommand(c, raw, alias, alias, "build.build_command")
	}
	readCommand(c, raw, "start_command", "start_command", "deploy.command")
	readCommand(c, raw, "startCommand", "startCommand", "deploy.command")
	processes := object(raw["processes"])
	if processes["app"] != nil {
		readCommand(c, processes, "app", "processes.app", "deploy.command")
	} else if len(processes) == 1 {
		key := keys(processes)[0]
		readCommand(c, processes, key, "processes."+key, "deploy.command")
	}
	if len(processes) > 1 {
		c.warn("Multiple Fly.io process groups found; only the app group can be applied.")
	}
	if len(http) > 0 {
		readFlyService(c, http, "http_service")
	}
	if services, _ := cast[[]Settings](raw["services"]); len(services) > 0 {
		if len(http) == 0 {
			readFlyService(c, services[0], "services")
		}
		if len(http) > 0 || len(services) > 1 {
			c.warn("Multiple Fly.io services found; only one service can be applied.")
		}
	}
	checks := object(raw["checks"])
	for _, key := range keys(checks) {
		readHealth(c, object(checks[key]), "path", "checks."+key+".path")
		if _, ok := c.settings["deploy.health_path"]; ok {
			break
		}
	}
	if len(checks) > 1 {
		c.warn("Only one Fly.io HTTP health check can be applied.")
	}
	readEnv(c, object(raw["env"]), "env")
	unknown(c, "", raw, "app build build_command buildCommand start_command startCommand processes http_service services checks env")
	unknown(c, "build.", build, "command")
}

func readFlyService(c *ExternalConfig, service Settings, scope string) {
	readPort(c, service, "internal_port", scope+".internal_port")
	for _, kind := range []string{"checks", "http_checks"} {
		if checks, _ := cast[[]Settings](service[kind]); len(checks) > 0 {
			readHealth(c, checks[0], "path", scope+"."+kind+".path")
			if len(checks) > 1 {
				c.warn("Only one Fly.io HTTP health check can be applied.")
			}
		}
	}
	unknown(c, scope+".", service, "internal_port checks http_checks")
}

func ValidWatchPatterns(patterns []string) bool {
	if len(patterns) > 100 {
		return false
	}
	for _, pattern := range patterns {
		if pattern == "" || len(pattern) > 256 || strings.Trim(pattern, "!/") == "" || strings.ContainsAny(pattern, "\x00\r\n") {
			return false
		}
		for _, part := range strings.Split(strings.TrimPrefix(pattern, "!"), "/") {
			if _, err := filepath.Match(part, ""); err != nil {
				return false
			}
		}
	}
	return true
}

func FlattenPipeline(raw Settings) Settings {
	result := Settings{}
	for _, stage := range []string{"build", "test", "deploy"} {
		for key, value := range object(raw[stage]) {
			if value != nil {
				result[stage+"."+key] = value
			}
		}
	}
	return result
}

func PipelineSettings(p Pipeline) Settings {
	b, _ := json.Marshal(p)
	var fields Settings
	_ = json.Unmarshal(b, &fields)
	return FlattenPipeline(fields)
}

func ReadNative(dir string) (Settings, error) {
	raw, err := readSettings(dir, "startship.yaml")
	if err != nil {
		return nil, fmt.Errorf("startship.yaml: %w", err)
	}
	return raw, nil
}

func NativeSettings(raw Settings, relativeRoot string) Settings {
	if raw["kind"] == "StackBlueprint" {
		if raw["apiVersion"] != "startship.io/v1alpha1" {
			return nil
		}
		projects, _ := cast[[]Settings](raw["projects"])
		for _, project := range projects {
			root, _ := project["root_dir"].(string)
			if filepath.Clean(root) == filepath.Clean(relativeRoot) {
				return NativeSettings(project, relativeRoot)
			}
		}
		return nil
	}
	p := object(raw["pipeline"])
	if p == nil {
		p = raw
	}
	result := FlattenPipeline(p)
	if v := raw["port"]; v != nil {
		result["deploy.port"] = v
	}
	if v := raw["env"]; v != nil {
		result["deploy.env"] = v
	}
	if v, ok := raw["test_command"].(string); ok {
		result["test.commands"] = commandStep(v)
	}
	if v, ok := raw["build_type"].(string); ok && v != "auto" {
		result["build_type"] = v
	}
	return result
}

func HasDeclarativeBuild(configs []ExternalConfig, native Settings) bool {
	for _, field := range []string{"build_type", "build.image", "build.engine", "build.build_command", "build.install_command", "build.dockerfile", "deploy.command", "deploy.artifact"} {
		if native[field] != nil || (len(configs) != 0 && configs[0].settings[field] != nil) {
			return true
		}
	}
	return false
}

func ResolveSettings(base Pipeline, configs []ExternalConfig, manual, native Settings, runtimeEnv map[string]string) (Pipeline, error) {
	settings := PipelineSettings(base)
	delete(settings, "deploy.env")
	sources := map[string]string{}
	apply := func(layer Settings, source string) {
		if _, ok := layer["build.commands"]; ok {
			for _, target := range []string{"build.build_command", "build.install_command"} {
				if _, explicit := layer[target]; !explicit {
					delete(settings, target)
					sources[target] = source
				}
			}
		}
		for field, value := range layer {
			if field == "deploy.env" {
				continue
			}
			settings[field], sources[field] = value, source
		}
	}
	if len(configs) > 0 {
		apply(configs[0].settings, "external")
	}
	apply(manual, "manual")
	apply(native, "startship.yaml")
	if native["deploy.command"] != nil || len(configs) > 0 && configs[0].settings["deploy.command"] != nil {
		settings["deploy.command_override"] = true
	}
	if sources["deploy.watch_patterns"] != "" {
		settings["deploy.watch_source"] = sources["deploy.watch_patterns"]
	}

	// A vendor build command cannot amend the instructions in a repository Dockerfile
	// or an immutable Buildpacks lifecycle. Report it rather than silently dropping it.
	engine, _ := settings["build.engine"].(string)
	dockerfile, _ := settings["build.dockerfile"].(string)
	if len(configs) > 0 && (engine == "buildpacks" || (engine != "nixpacks" && dockerfile != "")) {
		for _, target := range []string{"build.install_command", "build.build_command"} {
			if sources[target] == "external" {
				configs[0].warn("Not applied with the selected build engine: " + configs[0].targets[target])
				delete(settings, target)
				sources[target] = "unsupported"
			}
		}
	}
	if len(configs) > 0 && settings["deploy.static"] == true && sources["deploy.crons"] == "external" {
		configs[0].warn("HTTP crons require a running container; this project serves static files.")
		sources["deploy.crons"] = "unsupported"
		delete(settings, "deploy.crons")
	}
	env := map[string]string{}
	envSources := map[string]string{}
	envLayer := func(value any, source string) error {
		if value == nil {
			return nil
		}
		entries, ok := cast[map[string]string](value)
		if !ok {
			return fmt.Errorf("expected string environment values in %s", source)
		}
		for name, v := range entries {
			env[name], envSources[name] = v, source
		}
		return nil
	}
	if len(configs) > 0 {
		_ = envLayer(configs[0].settings["deploy.env"], "external")
	}
	if err := envLayer(manual["deploy.env"], "manual"); err != nil {
		return Pipeline{}, err
	}
	if len(env) > 0 {
		defaults := map[string]string{}
		for key, value := range env {
			defaults[key] = value
		}
		settings["deploy.env_defaults"] = defaults
	}
	if err := envLayer(runtimeEnv, "manual"); err != nil {
		return Pipeline{}, err
	}
	if err := envLayer(native["deploy.env"], "startship.yaml"); err != nil {
		return Pipeline{}, err
	}
	if native["deploy.env"] != nil {
		settings["deploy.env"] = native["deploy.env"]
	}
	for i := range configs {
		config := &configs[i]
		for _, target := range keys(config.settings) {
			if target == "deploy.env" {
				values, _ := cast[map[string]string](config.settings[target])
				for _, key := range keys(objectFromStrings(values)) {
					source := envSources[key]
					var value any
					if source != "manual" && source != "" {
						value = env[key]
					}
					if i != 0 && (source == "external" || source == "") {
						source = "other external config"
					}
					config.Fields = append(config.Fields, ExternalField{config.targets[target] + "." + key, target + "." + key, source, value})
				}
				continue
			}
			source := sources[target]
			if i != 0 && (source == "external" || source == "") {
				source = "other external config"
			}
			value := settings[target]
			if value == nil && (target == "build.build_command" || target == "build.install_command") {
				value = settings["build.commands"]
			}
			config.Fields = append(config.Fields, ExternalField{config.targets[target], target, source, value})
		}
	}
	stages := Settings{"build": Settings{}, "test": Settings{}, "deploy": Settings{}}
	for field, value := range settings {
		stage, key, ok := strings.Cut(field, ".")
		if ok && stages[stage] != nil {
			object(stages[stage])[key] = value
		}
	}
	resolved, ok := cast[Pipeline](stages)
	if !ok {
		return Pipeline{}, fmt.Errorf("invalid Startship pipeline settings")
	}
	return resolved, resolved.Validate()
}

func objectFromStrings(values map[string]string) Settings {
	out := Settings{}
	for key, value := range values {
		out[key] = value
	}
	return out
}
