package router

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/http/httpguts"
)

type RoutingRule struct {
	Kind          string `json:"kind"`
	Match         string `json:"match"`
	Path          string `json:"path"`
	Target        string `json:"target,omitempty"`
	Status        int    `json:"status,omitempty"`
	PreserveQuery bool   `json:"preserve_query,omitempty"`
	Action        string `json:"action,omitempty"`
	Name          string `json:"name,omitempty"`
	Value         string `json:"value,omitempty"`
}

type compiledRoutingRule struct {
	rule     RoutingRule
	glob     *regexp.Regexp
	absolute bool
}

type RoutingRules struct {
	rules []compiledRoutingRule
}

type RoutingMatch struct {
	Index    int    `json:"index"`
	Status   int    `json:"status,omitempty"`
	Location string `json:"location"`
}

type HeaderMutation struct {
	Index  int    `json:"index"`
	Action string `json:"action"`
	Name   string `json:"name"`
	Value  string `json:"value,omitempty"`
}

type RoutingResult struct {
	Redirect     *RoutingMatch    `json:"redirect,omitempty"`
	Rewrite      *RoutingMatch    `json:"rewrite,omitempty"`
	UpstreamPath string           `json:"upstream_path,omitempty"`
	Headers      []HeaderMutation `json:"headers"`
	upstream     *url.URL
}

func CompileRoutingRules(rules []RoutingRule) (*RoutingRules, error) {
	if len(rules) > 100 {
		return nil, fmt.Errorf("at most 100 routing rules are allowed")
	}
	if len(rules) == 0 {
		return nil, nil
	}
	out := &RoutingRules{rules: make([]compiledRoutingRule, 0, len(rules))}
	for i, rule := range rules {
		compiled, err := compileRoutingRule(rule)
		if err != nil {
			return nil, fmt.Errorf("rule %d: %w", i+1, err)
		}
		out.rules = append(out.rules, compiled)
	}
	return out, nil
}

func compileRoutingRule(rule RoutingRule) (compiledRoutingRule, error) {
	out := compiledRoutingRule{rule: rule}
	if len(rule.Path) > 2048 || !strings.HasPrefix(rule.Path, "/") || strings.HasPrefix(rule.Path, "//") ||
		strings.ContainsAny(rule.Path, "?#\\") || !httpguts.ValidHeaderFieldValue(rule.Path) {
		return out, fmt.Errorf("match path must start with a single slash and contain no query or fragment")
	}
	switch rule.Match {
	case "exact", "prefix":
		if strings.Contains(rule.Path, "*") {
			return out, fmt.Errorf("use wildcard matching for a path containing *")
		}
	case "wildcard":
		first, last, ok := strings.Cut(rule.Path, "*")
		if !ok || strings.Contains(last, "*") {
			return out, fmt.Errorf("wildcard paths must contain exactly one *")
		}
		out.glob = regexp.MustCompile("(?s)^" + regexp.QuoteMeta(first) + "(.*)" + regexp.QuoteMeta(last) + "$")
	default:
		return out, fmt.Errorf("match must be exact, prefix, or wildcard")
	}
	switch rule.Kind {
	case "redirect", "rewrite":
		if len(rule.Target) > 2048 || (strings.Contains(rule.Target, "$1") && rule.Match != "wildcard") {
			return out, fmt.Errorf("invalid target or capture without a wildcard")
		}
		destination, err := routingDestination(rule.Target, rule.Kind == "redirect")
		if err != nil {
			return out, err
		}
		out.absolute = destination.IsAbs()
		if rule.Kind == "redirect" && rule.Status != 301 && rule.Status != 302 && rule.Status != 307 && rule.Status != 308 {
			return out, fmt.Errorf("redirect status must be 301, 302, 307, or 308")
		}
	case "header":
		if rule.Action != "set" && rule.Action != "append" && rule.Action != "remove" {
			return out, fmt.Errorf("header action must be set, append, or remove")
		}
		if !httpguts.ValidHeaderFieldName(rule.Name) || len(rule.Name) > 256 || !httpguts.ValidHeaderFieldValue(rule.Value) || len(rule.Value) > 8192 {
			return out, fmt.Errorf("invalid response header name or value")
		}
		switch strings.ToLower(rule.Name) {
		case "connection", "proxy-connection", "keep-alive", "proxy-authenticate", "proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade", "content-length":
			return out, fmt.Errorf("response header %s cannot be modified", rule.Name)
		}
		out.rule.Name = http.CanonicalHeaderKey(rule.Name)
	default:
		return out, fmt.Errorf("kind must be redirect, rewrite, or header")
	}
	return out, nil
}

func routingDestination(raw string, redirect bool) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || raw == "" || strings.ContainsAny(raw, "\\ \t") || !httpguts.ValidHeaderFieldValue(raw) || u.Opaque != "" || u.User != nil {
		return nil, fmt.Errorf("invalid routing target")
	}
	if u.IsAbs() {
		if !redirect || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || strings.Contains(u.Host, "$1") {
			return nil, fmt.Errorf("absolute redirects require a fixed HTTP or HTTPS host")
		}
	} else if strings.HasPrefix(raw, "//") || u.Host != "" ||
		strings.HasPrefix(u.Path, "//") || strings.Contains(u.Path, "\\") {
		return nil, fmt.Errorf("relative targets cannot change the host")
	}
	if !redirect && (!strings.HasPrefix(raw, "/") || strings.Contains(raw, "#")) {
		return nil, fmt.Errorf("rewrite targets must start with a single slash and cannot have a fragment")
	}
	return u, nil
}

func (c compiledRoutingRule) match(path string) (string, bool) {
	switch c.rule.Match {
	case "exact":
		return "", path == c.rule.Path
	case "prefix":
		return "", path == c.rule.Path || strings.HasPrefix(path, strings.TrimSuffix(c.rule.Path, "/")+"/")
	default:
		if parts := c.glob.FindStringSubmatch(path); parts != nil {
			return parts[1], true
		}
		return "", false
	}
}

func TestRoutingRules(rules *RoutingRules, path, method string) (RoutingResult, error) {
	u, err := url.ParseRequestURI(path)
	if err != nil || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.ContainsAny(path, "#\\") || !httpguts.ValidHeaderFieldValue(path) {
		return RoutingResult{}, fmt.Errorf("request path must start with a single slash and may include a query")
	}
	if method != "" && !httpguts.ValidHeaderFieldName(method) {
		return RoutingResult{}, fmt.Errorf("invalid HTTP method")
	}
	return rules.evaluate(u), nil
}

func (rules *RoutingRules) evaluate(u *url.URL) RoutingResult {
	result := RoutingResult{UpstreamPath: u.RequestURI(), Headers: []HeaderMutation{}}
	if rules == nil {
		return result
	}
	for i, compiled := range rules.rules {
		rule := compiled.rule
		if rule.Kind != "header" && result.Rewrite != nil {
			continue
		}
		capture, ok := compiled.match(u.Path)
		if !ok {
			continue
		}
		if rule.Kind == "header" {
			result.Headers = append(result.Headers, HeaderMutation{i, rule.Action, rule.Name, rule.Value})
			continue
		}
		target, fragment, hasFragment := strings.Cut(rule.Target, "#")
		target, query, hasQuery := strings.Cut(target, "?")
		target = strings.ReplaceAll(target, "$1", strings.ReplaceAll(url.PathEscape(capture), "%2F", "/"))
		if hasQuery {
			target += "?" + strings.ReplaceAll(query, "$1", url.QueryEscape(capture))
		}
		if hasFragment {
			target += "#" + strings.ReplaceAll(fragment, "$1", url.PathEscape(capture))
		}
		destination, err := routingDestination(target, rule.Kind == "redirect")
		if err != nil || destination.IsAbs() != compiled.absolute {
			continue
		}
		if (rule.PreserveQuery || rule.Kind == "rewrite") && u.RawQuery != "" {
			if destination.RawQuery != "" {
				destination.RawQuery += "&"
			}
			destination.RawQuery += u.RawQuery
		}
		if rule.Kind == "redirect" {
			location := destination.String()
			if httpguts.ValidHeaderFieldValue(location) {
				return RoutingResult{Redirect: &RoutingMatch{Index: i, Status: rule.Status, Location: location}, Headers: []HeaderMutation{}}
			}
			continue
		}
		result.upstream = destination
		result.UpstreamPath = destination.RequestURI()
		result.Rewrite = &RoutingMatch{Index: i, Location: result.UpstreamPath}
	}
	return result
}

func mutateResponseHeaders(dst, upstream http.Header, mutations []HeaderMutation, private bool) {
	for _, mutation := range mutations {
		if private && mutation.Name == "Cache-Control" {
			continue
		}
		switch mutation.Action {
		case "set":
			dst.Del(mutation.Name)
			upstream.Set(mutation.Name, mutation.Value)
		case "append":
			upstream.Add(mutation.Name, mutation.Value)
		case "remove":
			dst.Del(mutation.Name)
			upstream.Del(mutation.Name)
		}
	}
}
