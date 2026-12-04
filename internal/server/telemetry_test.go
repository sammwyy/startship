package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestTelemetryParsers(t *testing.T) {
	if cpu := parseHostCPU([]byte("cpu  1 2 3 4 5 6 7 8 9 10\ncpu0 1 2 3 4")); cpu != (cpuTimes{36, 9}) {
		t.Fatalf("CPU: %+v", cpu)
	}
	if memory := parseHostMemory([]byte("MemTotal: 2048 kB\nMemAvailable: 512 kB")); memory == nil || *memory != (hostCapacity{1536 * 1024, 2048 * 1024}) {
		t.Fatalf("memory: %+v", memory)
	}
	if point, _ := readHostTelemetry(t.TempDir()+"/missing", cpuTimes{}); point.Disk != nil {
		t.Fatalf("missing filesystem reported as available: %+v", point.Disk)
	}
	rows, err := parseDockerStorage([]byte(`{"Type":"Images","Size":"2.5GB","Reclaimable":"1.2GB (48%)"}`))
	if err != nil || len(rows) != 1 || rows[0] != (dockerStorage{"Images", 2500000000, 1200000000}) {
		t.Fatalf("Docker storage: %+v, %v", rows, err)
	}
}

func TestLiveSystemTelemetry(t *testing.T) {
	f := newRBACFixture(t)
	f.a.telemetry.runDocker = func(_ context.Context, args ...string) ([]byte, error) {
		if args[0] == "system" {
			return []byte(`{"Type":"Images","Size":"2.5GB","Reclaimable":"1.2GB (48%)"}`), nil
		}
		return nil, nil
	}
	srv := httptest.NewServer(f.h)
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	type frame struct {
		Type, Error string
		Data        telemetrySnapshot
	}
	dial := func(cookie *http.Cookie) *websocket.Conn {
		t.Helper()
		c, _, err := websocket.Dial(ctx, srv.URL+"/api/live", &websocket.DialOptions{HTTPHeader: http.Header{"Cookie": {cookie.String()}}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.CloseNow() })
		var first frame
		if err := wsjson.Read(ctx, c, &first); err != nil || first.Type != "ready" {
			t.Fatalf("ready: %+v, %v", first, err)
		}
		if err := wsjson.Write(ctx, c, liveSub{Type: "subscribe", ID: "host", Topic: "system_telemetry"}); err != nil {
			t.Fatal(err)
		}
		return c
	}
	var denied frame
	if err := wsjson.Read(ctx, dial(f.alice), &denied); err != nil || denied.Type != "error" || denied.Error != "forbidden" {
		t.Fatalf("non-admin subscription: %+v, %v", denied, err)
	}
	admin := dial(f.root)
	for {
		var message frame
		if err := wsjson.Read(ctx, admin, &message); err != nil || message.Type != "snapshot" {
			t.Fatalf("snapshot: %+v, %v", message, err)
		}
		if len(message.Data.History) >= 2 && message.Data.Docker != nil {
			if message.Data.History[1].CPU == nil || message.Data.DiskPath == "" || len(message.Data.Docker.Storage) != 1 {
				t.Fatalf("sample missing: %+v", message.Data)
			}
			break
		}
	}
	if err := wsjson.Write(ctx, admin, liveSub{Type: "unsubscribe", ID: "host"}); err != nil {
		t.Fatal(err)
	}
	for {
		f.a.telemetry.mu.Lock()
		running := f.a.telemetry.stop != nil
		f.a.telemetry.mu.Unlock()
		if !running {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("sampler did not stop after unsubscribe")
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func TestTelemetryContainerOwners(t *testing.T) {
	f := newRBACFixture(t)
	projectApp := Record{ID: "container-record", Kind: "apps", ProjectID: f.project.ID}
	if err := f.a.store.Save(projectApp); err != nil {
		t.Fatal(err)
	}
	f.a.telemetry.runDocker = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "ps":
			return []byte(strings.Join([]string{
				`"worker"	"container-record"	""	""`,
				`"app"	""	"app-id"	""`,
				`"db"	""	""	"service-id"`,
			}, "\n")), nil
		case "stats":
			return []byte(strings.Join([]string{
				`{"Name":"worker","CPUPerc":"5%","MemUsage":"1MiB / 20MiB"}`,
				`{"Name":"app","CPUPerc":"15%","MemUsage":"2MiB / 20MiB"}`,
				`{"Name":"db","CPUPerc":"10%","MemUsage":"3MiB / 20MiB"}`,
			}, "\n")), nil
		default:
			t.Fatalf("unexpected command %v", args)
			return nil, nil
		}
	}
	rows, err := f.a.readTelemetryContainers(context.Background())
	if err != nil || len(rows) != 3 || rows[0].OwnerType != "App" || rows[1].OwnerType != "Service" || rows[2].OwnerType != "Project" || rows[2].Owner != f.project.Name {
		t.Fatalf("container ownership: %+v, %v", rows, err)
	}
}
