package cli

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestNodesAddUsesInvitationEndpoint(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/system/nodes/invitations" || r.Method != http.MethodPost {
			t.Error(r.Method, r.URL.Path)
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil || !bytes.Contains(raw, []byte(`"name":"worker"`)) {
			t.Error("missing node name", err)
		}
		io.WriteString(w, `{"command":"verified-command","invitation":"private-invitation"}`)
	}))
	defer srv.Close()
	var out bytes.Buffer
	c := &cli{config: config{Server: srv.URL}, out: &out, client: srv.Client()}
	if err := c.run([]string{"nodes", "add", "worker"}); err != nil || !strings.Contains(out.String(), "command: verified-command\ninvitation: private-invitation") {
		t.Fatal(out.String(), err)
	}
}
