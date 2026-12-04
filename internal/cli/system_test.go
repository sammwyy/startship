package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestSystemPruneConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, answer string
		args         []string
		want         bool
	}{
		{"decline", "n\n", nil, false},
		{"confirm", "yes\n", nil, true},
		{"unattended", "", []string{"--yes"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]bool
				if r.Method != "POST" || r.URL.Path != "/api/system/prune" || json.NewDecoder(r.Body).Decode(&body) != nil || !body["confirm"] {
					t.Errorf("invalid prune request: %s %s, %v", r.Method, r.URL.Path, body)
				}
				w.Write([]byte(`{"reclaimed_bytes":512}`))
			}))
			defer s.Close()
			c := &cli{config: config{Server: s.URL}, in: bufio.NewReader(strings.NewReader(tc.answer)), out: &out, client: s.Client()}
			if err := c.run(append([]string{"system", "prune"}, tc.args...)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), "reclaimed_bytes: 512") != tc.want {
				t.Fatalf("unexpected result %q", out.String())
			}
		})
	}
}

func TestSystemTelemetryWebSocket(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cookie, err := r.Cookie("startship_session")
		if r.URL.Path != "/api/live" || err != nil || cookie.Value != "fixture-token" {
			http.Error(w, "wrong URL or authentication", http.StatusUnauthorized)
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
		if err := wsjson.Read(ctx, conn, &sub); err != nil || sub["topic"] != "system_telemetry" || sub["type"] != "subscribe" {
			t.Errorf("unexpected subscription: %v, %v", sub, err)
			return
		}
		data := json.RawMessage(`{"disk_path":"/host","history":[{"at":"2026-12-03T10:00:00Z","cpu_percent":42.5}]}`)
		if err := wsjson.Write(ctx, conn, map[string]any{"type": "snapshot", "id": sub["id"], "data": data}); err != nil {
			t.Error(err)
		}
		conn.Close(websocket.StatusNormalClosure, "")
	}))
	defer s.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: s.URL, Token: "fixture-token"}, out: &out, client: s.Client()}
	if err := c.run([]string{"system", "telemetry"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "CPU 42.5%") || !strings.Contains(got, "Disk unavailable (/host)") {
		t.Fatalf("unexpected telemetry %q", got)
	}
}
