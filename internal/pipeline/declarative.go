package pipeline

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/sammwyy/startship/internal/cron"
	"golang.org/x/net/http/httpguts"
)

type HTTPJob struct {
	Path     string `json:"path"`
	Schedule string `json:"schedule"`
}

type RouteRule struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	StatusCode  int    `json:"status_code,omitempty"`
}

type Header struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

type HeaderRule struct {
	Source  string   `json:"source"`
	Headers []Header `json:"headers"`
}

func (p Pipeline) BuildSteps() []string {
	commands := p.Build.Commands
	if p.Build.InstallCommand == nil && p.Build.BuildCommand == nil {
		return commands
	}
	var install []string
	if len(commands) > 0 && autoInstall.MatchString(commands[0]) {
		install, commands = commands[:1], commands[1:]
	}
	if p.Build.InstallCommand != nil {
		install = commandStep(*p.Build.InstallCommand)
	}
	if p.Build.BuildCommand != nil {
		commands = commandStep(*p.Build.BuildCommand)
	}
	return append(append([]string(nil), install...), commands...)
}

var autoInstall = regexp.MustCompile(`^(npm (ci|install)|corepack enable && (pnpm|yarn) install|bun install|pip install)( |$)`)

func commandStep(command string) []string {
	if command == "" {
		return nil
	}
	return []string{command}
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
var routeParam = regexp.MustCompile(`:([A-Za-z_][A-Za-z0-9_]*)(\*)?`)

func localURL(value string) bool {
	return strings.HasPrefix(value, "/") && !strings.HasPrefix(value, "//") && !strings.ContainsAny(value, "\\\x00\r\n")
}

func (p Pipeline) validateDeclarative() error {
	d := p.Deploy
	for _, step := range []*string{p.Build.InstallCommand, p.Build.BuildCommand} {
		if step != nil && strings.ContainsAny(*step, "\x00\r\n") {
			return fmt.Errorf("commands must be single lines")
		}
	}
	switch d.RestartPolicy {
	case "", "always", "on-failure", "no", "unless-stopped":
	default:
		return fmt.Errorf("invalid restart policy")
	}
	for _, vars := range []map[string]string{d.Env, d.EnvDefaults} {
		for key, value := range vars {
			if !envName.MatchString(key) || strings.ContainsRune(value, 0) {
				return fmt.Errorf("invalid repository environment variable")
			}
		}
	}
	if !ValidWatchPatterns(d.WatchPatterns) {
		return fmt.Errorf("invalid watch patterns")
	}
	if len(d.Cron) > 32 || len(d.Rewrites) > 100 || len(d.Redirects) > 100 || len(d.Headers) > 100 {
		return fmt.Errorf("too many repository routing or cron entries")
	}
	for _, job := range d.Cron {
		if _, err := cron.Parse(job.Schedule); err != nil {
			return fmt.Errorf("invalid HTTP cron schedule")
		}
		if _, err := url.ParseRequestURI(job.Path); err != nil || !localURL(job.Path) {
			return fmt.Errorf("HTTP cron must use a local path")
		}
	}
	for _, rule := range d.Rewrites {
		if _, err := url.ParseRequestURI(rule.Destination); err != nil || !routeSource(rule.Source) || !localURL(rule.Destination) {
			return fmt.Errorf("rewrite must use a supported source and local destination")
		}
	}
	for _, rule := range d.Redirects {
		dest, err := url.Parse(rule.Destination)
		if !routeSource(rule.Source) || err != nil || (!localURL(rule.Destination) && (dest.Host == "" || (dest.Scheme != "https" && dest.Scheme != "http") || dest.User != nil)) {
			return fmt.Errorf("invalid redirect")
		}
		switch rule.StatusCode {
		case 0, 301, 302, 303, 307, 308:
		default:
			return fmt.Errorf("invalid redirect status")
		}
	}
	for _, rule := range d.Headers {
		if !routeSource(rule.Source) {
			return fmt.Errorf("invalid header source")
		}
		for _, h := range rule.Headers {
			if !httpguts.ValidHeaderFieldName(h.Key) || !httpguts.ValidHeaderFieldValue(h.Value) {
				return fmt.Errorf("invalid response header")
			}
			switch http.CanonicalHeaderKey(h.Key) {
			case "Connection", "Content-Length", "Transfer-Encoding", "Upgrade", "Trailer", "Keep-Alive", "Proxy-Connection", "Te":
				return fmt.Errorf("response framing headers are unsupported")
			}
		}
	}
	return nil
}

func routeSource(source string) bool {
	return localURL(source) && len(source) <= 512 && !strings.ContainsAny(routeParam.ReplaceAllString(source, ""), ":?*+(){}[]|#")
}

func MatchRoute(source, requestPath string) map[string]string {
	if !routeSource(source) {
		return nil
	}
	pattern := strings.Builder{}
	pattern.WriteByte('^')
	var names []string
	first := 0
	for _, match := range routeParam.FindAllStringSubmatchIndex(source, -1) {
		pattern.WriteString(regexp.QuoteMeta(source[first:match[0]]))
		names = append(names, source[match[2]:match[3]])
		if match[4] >= 0 {
			pattern.WriteString("(.*)")
		} else {
			pattern.WriteString("([^/]+)")
		}
		first = match[1]
	}
	pattern.WriteString(regexp.QuoteMeta(source[first:]))
	pattern.WriteByte('$')
	values := regexp.MustCompile(pattern.String()).FindStringSubmatch(requestPath)
	if values == nil {
		return nil
	}
	params := make(map[string]string, len(names))
	for i, name := range names {
		params[name] = values[i+1]
	}
	return params
}

func RouteDestination(destination string, params map[string]string) string {
	return routeParam.ReplaceAllStringFunc(destination, func(param string) string {
		match := routeParam.FindStringSubmatch(param)
		value, ok := params[match[1]]
		if !ok {
			return param
		}
		parts := strings.Split(value, "/")
		for i := range parts {
			parts[i] = url.PathEscape(parts[i])
		}
		return strings.Join(parts, "/")
	})
}
