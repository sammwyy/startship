package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

const mixedLog = `{"time":"2026-12-10T10:00:00Z","level":"info","msg":"server started","port":8080}
{"time":"2026-12-10T10:00:01Z","severity":"ERROR","message":"db timeout","retry":3}
{"lvl":"debug","msg":"cache warm"}
{"level":50,"msg":"pino fatal"}
[WARN] disk 91% full
ERROR: request failed path=/orders
2026-12-10 10:00:02 INFO worker ready
level=debug msg="tick"
plain line mentioning error recovery
`

func TestParseLogLineLevels(t *testing.T) {
	for line, want := range map[string]string{
		`{"level":"info","msg":"a"}`:         "info",
		`{"severity":"ERROR","message":"a"}`: "error",
		`{"lvl":"warning"}`:                  "warn",
		`{"level":30}`:                       "info",
		`{"level":60}`:                       "error",
		`{"msg":"no level"}`:                 "",
		"[WARN] disk":                        "warn",
		"ERROR: boom":                        "error",
		"2026-12-10 10:00:02 INFO ready":     "info",
		"\x1b[31mERROR\x1b[0m colored":       "error",
		`time=1 level=debug msg="x"`:         "debug",
		"plain line mentioning error later":  "",
		"Info about nothing":                 "",
		"<Debug> verbose details":            "debug",
	} {
		if _, got := parseLogLine(line); got != want {
			t.Errorf("parseLogLine(%q) level = %q, want %q", line, got, want)
		}
	}
	if obj, _ := parseLogLine(`{"a":1}`); obj == nil {
		t.Fatal("JSON object not detected")
	}
	if obj, _ := parseLogLine(`[1,2]`); obj != nil {
		t.Fatal("JSON array treated as structured line")
	}
}

func TestLogFilterFlags(t *testing.T) {
	f, rest, err := splitLogFilter([]string{"--container", "web", "--grep", "Timeout", "--level", "ERROR", "--follow"})
	if err != nil || strings.Join(rest, " ") != "--container web --follow" || f.level != "error" || !f.active {
		t.Fatalf("filter = %+v rest=%v err=%v", f, rest, err)
	}
	for _, bad := range [][]string{
		{"Web", "--grep"}, {"Web", "--regex"}, {"Web", "--level", "fatal"}, {"Web", "--grep", "(", "--regex"},
		{"Web", "--grep", "a", "--grep", "b"}, {"Web", "--level", "--json"},
	} {
		if _, _, err := splitLogFilter(bad); err == nil {
			t.Errorf("%v: expected an error", bad)
		}
	}
	if f, _, _ := splitLogFilter([]string{"Web"}); f.active {
		t.Fatal("no flags must leave the filter inactive")
	}
}

func TestLogFilterWrite(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--level", "error"}, "{\"time\":\"2026-12-10T10:00:01Z\",\"severity\":\"ERROR\",\"message\":\"db timeout\",\"retry\":3}\n{\"level\":50,\"msg\":\"pino fatal\"}\nERROR: request failed path=/orders\n"},
		{[]string{"--grep", "ERROR"}, "{\"time\":\"2026-12-10T10:00:01Z\",\"severity\":\"ERROR\",\"message\":\"db timeout\",\"retry\":3}\nERROR: request failed path=/orders\nplain line mentioning error recovery\n"},
		{[]string{"--grep", `^\[warn\]|^level=`, "--regex"}, "[WARN] disk 91% full\nlevel=debug msg=\"tick\"\n"},
		{[]string{"--grep", "^[warn]"}, ""},
		{[]string{"--json", "--level", "debug"}, "{\"lvl\":\"debug\",\"msg\":\"cache warm\"}\n"},
		{[]string{"--level", "warn"}, "[WARN] disk 91% full\n"},
	} {
		f, _, err := splitLogFilter(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := f.write(&out, mixedLog, ""); err != nil {
			t.Fatal(err)
		}
		if out.String() != tc.want {
			t.Errorf("%v output = %q, want %q", tc.args, out.String(), tc.want)
		}
	}
}

func TestLogsSnapshotFilters(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/containers":
			w.Write([]byte(`[{"id":"c1","name":"web"}]`))
		case "/api/containers/c1/logs":
			json.NewEncoder(w).Encode(map[string]string{"log": mixedLog})
		default:
			t.Errorf("unexpected %s", r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	defer s.Close()
	run := func(args ...string) string {
		var out bytes.Buffer
		c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}
		if err := c.run(args); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	if got := run("logs", "--container", "web"); got != mixedLog+"\n" {
		t.Fatalf("unfiltered output changed: %q", got)
	}
	if got := run("--json", "logs", "--container", "web"); !strings.HasPrefix(got, `{"log":`) && !strings.Contains(got, `"log"`) {
		t.Fatalf("global --json must keep API JSON output: %q", got)
	}
	got := run("logs", "--container", "web", "--json")
	if strings.Count(got, "\n") != 4 || strings.Contains(got, "[WARN]") {
		t.Fatalf("--json output = %q", got)
	}
	for _, line := range strings.Split(strings.TrimSpace(got), "\n") {
		if !json.Valid([]byte(line)) {
			t.Fatalf("--json emitted a non-JSON line %q", line)
		}
	}
	if got := run("logs", "--container", "web", "--level", "warn"); got != "[WARN] disk 91% full\n" {
		t.Fatalf("--level output = %q", got)
	}
}

func TestLogsContainerFollowFilters(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/containers" {
			w.Write([]byte(`[{"id":"c1","name":"web"}]`))
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		var sub map[string]string
		if err := wsjson.Read(ctx, conn, &sub); err != nil || sub["topic"] != "container_log" || sub["container_id"] != "c1" {
			t.Errorf("unexpected subscription: %v, %v", sub, err)
			return
		}
		wsjson.Write(ctx, conn, map[string]any{"type": "snapshot", "id": sub["id"], "data": map[string]string{"log": "INFO boot\nERROR: old failure\n"}})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "data": `{"level":"error","msg":"split`})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "data": " line\"}\nINFO ok\n"})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "data": "ERROR: before redeploy"})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "reset": true, "data": "ERROR: after redeploy\n"})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "data": "ER"})
		wsjson.Write(ctx, conn, map[string]any{"type": "log", "id": sub["id"], "data": "ROR: final line"})
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}
	if err := c.run([]string{"logs", "--container", "web", "--follow", "--level", "error"}); err != nil {
		t.Fatal(err)
	}
	want := "ERROR: old failure\n{\"level\":\"error\",\"msg\":\"split line\"}\nERROR: before redeploy\nERROR: after redeploy\nERROR: final line\n"
	if out.String() != want {
		t.Fatalf("follow output = %q, want %q", out.String(), want)
	}
}

type logFollowWrites chan string

func (w logFollowWrites) Write(p []byte) (int, error) {
	w <- string(p)
	return len(p), nil
}

func TestLogsContainerFollowStreamsChunks(t *testing.T) {
	large := "ERROR: " + strings.Repeat("x", maxPendingContainerLogBytes-len("ERROR: "))
	for _, tc := range []struct {
		name         string
		filter       []string
		snapshot     string
		wantSnapshot string
		delta        string
		wantDelta    string
		final        string
		wantFinal    string
	}{
		{
			name: "unfiltered", snapshot: "boot\npart", wantSnapshot: "boot\npart",
			delta: "ial\r", wantDelta: "ial\r", final: "last", wantFinal: "last",
		},
		{
			name: "filtered overflow", filter: []string{"--level", "error"}, snapshot: large,
			delta: "!", wantDelta: large + "!\n", final: "INFO: not selected",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := make(logFollowWrites, 8)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/containers" {
					w.Write([]byte(`[{"id":"c1","name":"web"}]`))
					return
				}
				conn, err := websocket.Accept(w, r, nil)
				if err != nil {
					t.Error(err)
					return
				}
				defer conn.CloseNow()
				ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
				defer cancel()
				var sub map[string]string
				if err := wsjson.Read(ctx, conn, &sub); err != nil {
					t.Error(err)
					return
				}
				for _, msg := range []struct {
					kind string
					data any
					want string
				}{
					{"snapshot", map[string]string{"log": tc.snapshot}, tc.wantSnapshot},
					{"log", tc.delta, tc.wantDelta},
					{"log", tc.final, tc.wantFinal},
				} {
					if err := wsjson.Write(ctx, conn, map[string]any{"type": msg.kind, "id": sub["id"], "data": msg.data}); err != nil {
						t.Error(err)
						return
					}
					if msg.want == "" {
						continue
					}
					select {
					case got := <-writes:
						if got != msg.want {
							t.Errorf("unexpected %s output: got %d bytes, want %d", msg.kind, len(got), len(msg.want))
						}
					case <-ctx.Done():
						t.Errorf("no %s output before the stream closed", msg.kind)
						return
					}
				}
				conn.Close(websocket.StatusNormalClosure, "")
			}))
			defer s.Close()
			c := &cli{config: config{Server: s.URL}, out: writes, client: s.Client()}
			if err := c.run(append([]string{"logs", "--container", "web", "--follow"}, tc.filter...)); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-writes:
				t.Errorf("unexpected extra output (%d bytes)", len(got))
			default:
			}
		})
	}
}

func TestEnvironmentLogsFilters(t *testing.T) {
	entries := `[{"stream_id":"s1","at_ms":1765360800000,"text":"ERROR: payment failed\n"},{"stream_id":"s1","at_ms":1765360801000,"text":"{\"level\":\"info\",\"msg\":\"ok\"}\n"}]`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/projects":
			w.Write([]byte(`[{"id":"p1","name":"Web"}]`))
			return
		case "/api/projects/p1/environments":
			w.Write([]byte(`[{"id":"e1","name":"Production","production":true}]`))
			return
		case "/api/projects/p1/environments/e1/log-streams/s1/entries":
			w.Write([]byte(`{"entries":` + entries + `}`))
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		wsjson.Write(ctx, conn, map[string]string{"type": "ready"})
		var sub map[string]string
		if err := wsjson.Read(ctx, conn, &sub); err != nil || sub["topic"] != "log_tail" {
			t.Errorf("unexpected subscription: %v, %v", sub, err)
			return
		}
		// log_tail snapshots are newest first.
		var list []any
		json.Unmarshal([]byte(entries), &list)
		list[0], list[1] = list[1], list[0]
		wsjson.Write(ctx, conn, map[string]any{"type": "snapshot", "id": sub["id"], "data": list})
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer s.Close()
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		c := &cli{config: config{Server: s.URL}, out: &out, client: s.Client()}
		err := c.run(args)
		return out.String(), err
	}
	want := "2025-12-10T10:00:00Z ERROR: payment failed\n"
	if got, err := run("logs", "Web", "--environment", "Production", "--stream", "s1", "--level", "error"); err != nil || got != want {
		t.Fatalf("stream output = %q, %v", got, err)
	}
	if got, err := run("logs", "Web", "--environment", "Production", "--grep", "payment"); err != nil || got != want {
		t.Fatalf("snapshot output = %q, %v", got, err)
	}
	if got, _ := run("logs", "Web", "--environment", "Production", "--follow", "--json"); got != "{\"level\":\"info\",\"msg\":\"ok\"}\n" {
		t.Fatalf("follow --json output = %q", got)
	}
}
