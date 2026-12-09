package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type requestSummary struct {
	ID         string    `json:"id"`
	Seq        uint64    `json:"seq"`
	At         time.Time `json:"at"`
	Method     string    `json:"method"`
	Host       string    `json:"host"`
	Path       string    `json:"path"`
	Query      string    `json:"query,omitempty"`
	Status     int       `json:"status"`
	DurationMS float64   `json:"duration_ms"`
	ReplayOf   string    `json:"replay_of,omitempty"`
	Upgrade    bool      `json:"upgrade,omitempty"`
}

type requestsView struct {
	EnvironmentID string           `json:"environment_id"`
	Enabled       bool             `json:"enabled"`
	CaptureBodies bool             `json:"capture_bodies"`
	Capacity      int              `json:"capacity"`
	BodyLimit     int              `json:"body_limit"`
	Requests      []requestSummary `json:"requests"`
}

type requestFilter struct {
	method, status, path string
}

func (f requestFilter) match(r requestSummary) bool {
	if f.method != "" && !strings.EqualFold(r.Method, f.method) {
		return false
	}
	if f.status != "" {
		code := strconv.Itoa(r.Status)
		if len(f.status) == 3 && strings.HasSuffix(strings.ToLower(f.status), "xx") {
			if code[:1] != f.status[:1] {
				return false
			}
		} else if code != f.status {
			return false
		}
	}
	return f.path == "" || strings.Contains(strings.ToLower(r.Path+"?"+r.Query), strings.ToLower(f.path))
}

func (c *cli) runRequests(args []string) error {
	action := "list"
	if len(args) > 0 {
		switch args[0] {
		case "list", "show", "curl", "replay", "capture", "clear":
			action, args = args[0], args[1:]
		}
	}
	var positional []string
	var envName string
	var filter requestFilter
	limit, follow := 50, false
	var bodies *bool
	for i := 0; i < len(args); i++ {
		flag := args[i]
		value := func() (string, error) {
			if i+1 >= len(args) {
				return "", fmt.Errorf("%s requires a value", flag)
			}
			i++
			return args[i], nil
		}
		var err error
		switch flag {
		case "--environment", "-e":
			envName, err = value()
		case "--method":
			filter.method, err = value()
		case "--status":
			if filter.status, err = value(); err == nil && !validStatusFilter(filter.status) {
				err = fmt.Errorf("invalid --status %q (expected a code like 404 or a class like 5xx)", filter.status)
			}
		case "--path":
			filter.path, err = value()
		case "--limit":
			var v string
			if v, err = value(); err == nil {
				if limit, err = strconv.Atoi(v); err != nil || limit < 1 {
					err = fmt.Errorf("invalid --limit %q", v)
				}
			}
		case "--follow", "-f":
			follow = true
		case "--bodies", "--no-bodies":
			b := flag == "--bodies"
			bodies = &b
		default:
			if strings.HasPrefix(flag, "-") {
				return fmt.Errorf("unknown requests option %q", flag)
			}
			positional = append(positional, flag)
		}
		if err != nil {
			return err
		}
	}
	want := map[string]int{"list": 1, "clear": 1, "show": 2, "curl": 2, "replay": 2, "capture": 2}[action]
	if len(positional) != want {
		return errors.New("expected requests [list] PROJECT, requests show|curl|replay PROJECT REQUEST_ID, requests capture PROJECT on|off, or requests clear PROJECT")
	}
	if (follow || filter != (requestFilter{}) || limit != 50) && action != "list" {
		return errors.New("--follow, --method, --status, --path and --limit only apply to requests list")
	}
	if bodies != nil && action != "capture" {
		return errors.New("--bodies only applies to requests capture")
	}
	envPath, err := c.environmentPath(positional[0], envName)
	if err != nil {
		return err
	}
	path := envPath + "/requests"
	switch action {
	case "list":
		if follow {
			ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer cancel()
			return c.followRequests(ctx, envPath, filter)
		}
		v, err := c.requestsView(path)
		if err != nil {
			return err
		}
		rows := filterRequests(v.Requests, filter)
		if len(rows) > limit {
			rows = rows[len(rows)-limit:]
		}
		if c.raw {
			v.Requests = rows
			return c.print(v)
		}
		c.printRequestsHeader(v)
		if len(rows) == 0 {
			fmt.Fprintln(c.out, "No captured requests match.")
			return nil
		}
		c.printRequestRows(rows, true)
		return nil
	case "show", "curl":
		v, err := c.request(http.MethodGet, path+"/"+url.PathEscape(positional[1]), nil)
		if err != nil {
			return err
		}
		if action == "curl" {
			m, _ := v.(map[string]any)
			fmt.Fprintln(c.out, field(m, "curl"))
			return nil
		}
		if c.raw {
			return c.print(v)
		}
		return c.printRequestDetail(v)
	case "replay":
		v, err := c.request(http.MethodPost, path+"/"+url.PathEscape(positional[1])+"/replay", nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(v)
		}
		m, _ := v.(map[string]any)
		status, _ := m["status"].(float64)
		ms, _ := m["duration_ms"].(float64)
		fmt.Fprintf(c.out, "Replayed: %d in %s\n", int(status), formatMS(ms))
		if id := field(m, "request_id"); id != "" {
			fmt.Fprintf(c.out, "Captured as: %s\n", id)
		}
		if body, ok := m["body"].(map[string]any); ok && field(body, "data") != "" {
			fmt.Fprintf(c.out, "\n%s\n", field(body, "data"))
		}
		return nil
	case "capture":
		var on bool
		switch positional[1] {
		case "on":
			on = true
		case "off":
		default:
			return fmt.Errorf("expected requests capture PROJECT on|off, got %q", positional[1])
		}
		body := map[string]any{"enabled": on}
		if bodies != nil {
			body["capture_bodies"] = *bodies
		}
		v, err := c.request(http.MethodPut, path, body)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(v)
		}
		var view requestsView
		if err := remarshal(v, &view); err != nil {
			return err
		}
		c.printRequestsHeader(view)
		return nil
	case "clear":
		v, err := c.request(http.MethodDelete, path, nil)
		if err != nil {
			return err
		}
		if c.raw {
			return c.print(v)
		}
		fmt.Fprintln(c.out, "Cleared captured requests.")
		return nil
	}
	return errors.New("unsupported requests command")
}

func validStatusFilter(s string) bool {
	if len(s) != 3 {
		return false
	}
	if strings.HasSuffix(strings.ToLower(s), "xx") {
		return s[0] >= '1' && s[0] <= '5'
	}
	n, err := strconv.Atoi(s)
	return err == nil && n >= 100 && n <= 599
}

func remarshal(v, out any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (c *cli) requestsView(path string) (requestsView, error) {
	var view requestsView
	v, err := c.request(http.MethodGet, path, nil)
	if err != nil {
		return view, err
	}
	return view, remarshal(v, &view)
}

func filterRequests(in []requestSummary, f requestFilter) []requestSummary {
	out := make([]requestSummary, 0, len(in))
	for _, r := range in {
		if f.match(r) {
			out = append(out, r)
		}
	}
	return out
}

func (c *cli) printRequestsHeader(v requestsView) {
	state := "off"
	if v.Enabled {
		state = "on"
		if v.CaptureBodies {
			state = fmt.Sprintf("on, bodies up to %d KiB", v.BodyLimit>>10)
		}
	}
	fmt.Fprintf(c.out, "Capture: %s (last %d requests, in memory)\n", state, v.Capacity)
}

func (c *cli) printRequestRows(rows []requestSummary, header bool) {
	if header {
		fmt.Fprintf(c.out, "%-8s  %-7s  %-6s  %8s  %-24s  %s\n", "TIME", "METHOD", "STATUS", "DURATION", "ID", "PATH")
	}
	for _, r := range rows {
		target := r.Path
		if r.Query != "" {
			target += "?" + r.Query
		}
		note := ""
		if r.ReplayOf != "" {
			note = "  (replay of " + r.ReplayOf + ")"
		} else if r.Upgrade {
			note = "  (upgrade)"
		}
		fmt.Fprintf(c.out, "%-8s  %-7s  %-6d  %8s  %-24s  %s%s\n", r.At.Local().Format("15:04:05"), r.Method, r.Status, formatMS(r.DurationMS), r.ID, target, note)
	}
}

func formatMS(ms float64) string {
	if ms >= 1000 {
		return fmt.Sprintf("%.2fs", ms/1000)
	}
	return fmt.Sprintf("%.1fms", ms)
}

func (c *cli) printRequestDetail(v any) error {
	m, _ := v.(map[string]any)
	status, _ := m["status"].(float64)
	ms, _ := m["duration_ms"].(float64)
	target := field(m, "path")
	if q := field(m, "query"); q != "" {
		target += "?" + q
	}
	fmt.Fprintf(c.out, "%s %s://%s%s\n", field(m, "method"), field(m, "scheme"), field(m, "host"), target)
	fmt.Fprintf(c.out, "Status:   %d in %s\n", int(status), formatMS(ms))
	if ip := field(m, "client_ip"); ip != "" {
		fmt.Fprintf(c.out, "Client:   %s\n", ip)
	}
	if at := field(m, "at"); at != "" {
		fmt.Fprintf(c.out, "Captured: %s\n", at)
	}
	for _, section := range []struct{ title, headers, body string }{
		{"Request", "request_headers", "request_body"},
		{"Response", "response_headers", "response_body"},
	} {
		fmt.Fprintf(c.out, "\n%s headers\n", section.title)
		headers, _ := m[section.headers].([]any)
		for _, h := range headers {
			hm, _ := h.(map[string]any)
			fmt.Fprintf(c.out, "  %s: %s\n", field(hm, "name"), field(hm, "value"))
		}
		if body, ok := m[section.body].(map[string]any); ok {
			size, _ := body["size"].(float64)
			label := fmt.Sprintf("%s body (%d bytes", section.title, int(size))
			if t, _ := body["truncated"].(bool); t {
				label += ", truncated"
			}
			if field(body, "encoding") == "base64" {
				label += ", base64"
			}
			fmt.Fprintf(c.out, "\n%s)\n%s\n", label, field(body, "data"))
		}
	}
	if blocker := field(m, "replay_blocker"); blocker != "" {
		fmt.Fprintf(c.out, "\nReplay unavailable: %s\n", blocker)
	}
	return nil
}

func (c *cli) followRequests(ctx context.Context, envPath string, filter requestFilter) error {
	parts := strings.Split(envPath, "/")
	if len(parts) != 4 {
		return errors.New("unexpected environment path")
	}
	project, _ := url.PathUnescape(parts[1])
	env, _ := url.PathUnescape(parts[3])
	var lastSeq uint64
	header := !c.raw
	return c.followLiveMessages(ctx, map[string]string{"topic": "requests", "project_id": project, "environment_id": env}, func(kind string, data json.RawMessage) error {
		var rows []requestSummary
		if kind == "append" {
			if err := json.Unmarshal(data, &rows); err != nil {
				return err
			}
		} else {
			var view requestsView
			if err := json.Unmarshal(data, &view); err != nil {
				return err
			}
			if !c.raw && lastSeq == 0 {
				c.printRequestsHeader(view)
			}
			rows = view.Requests
		}
		fresh := rows[:0:0]
		for _, r := range filterRequests(rows, filter) {
			if r.Seq > lastSeq {
				fresh = append(fresh, r)
			}
		}
		for _, r := range rows {
			lastSeq = max(lastSeq, r.Seq)
		}
		if c.raw {
			enc := json.NewEncoder(c.out)
			for _, r := range fresh {
				if err := enc.Encode(r); err != nil {
					return err
				}
			}
			return nil
		}
		if len(fresh) > 0 {
			c.printRequestRows(fresh, header)
			header = false
		}
		return nil
	})
}
