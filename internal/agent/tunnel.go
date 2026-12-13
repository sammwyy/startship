package agent

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"time"

	"github.com/coder/websocket"
)

func (e executor) relay(ctx context.Context, client *http.Client, endpoint string, t Tunnel) {
	if !ValidID(t.ID) || !ValidID(t.DeploymentID) || !ValidID(t.WorkspaceID) {
		return
	}
	raw, err := ReadPrivate(filepath.Join(e.dir, "runtime-"+t.DeploymentID+".json"))
	if err != nil {
		return
	}
	var runtime runtimeEndpoint
	if json.Unmarshal(raw, &runtime) != nil || runtime.Generation != t.Generation || runtime.WorkspaceID != t.WorkspaceID || runtime.Port != t.Port {
		return
	}
	open, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if _, owned, err := runtimeOwnership(open, "container", containerName(t.DeploymentID), t.DeploymentID, t.WorkspaceID, t.Generation); err != nil || !owned {
		return
	}
	address, err := runtimeAddress(open, t.DeploymentID, t.Port)
	if err != nil {
		return
	}
	var dialer net.Dialer
	upstream, err := dialer.DialContext(open, "tcp", address)
	if err != nil {
		return
	}
	defer upstream.Close()
	dialClient := *client
	dialClient.Timeout = 0
	ws, _, err := websocket.Dial(open, endpoint+"/tunnel/"+t.ID, &websocket.DialOptions{HTTPClient: &dialClient})
	if err != nil {
		return
	}
	defer ws.CloseNow()
	conn := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(conn, upstream); done <- struct{}{} }()
	go func() { _, _ = io.Copy(upstream, conn); done <- struct{}{} }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
