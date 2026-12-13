package server

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
)

func TestStartupRestoreAfterDockerOutage(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "startship.db")
	before, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []Record{
		{ID: "building", Kind: "deployments", Status: "building", AppID: "app"},
		{ID: "active", Kind: "deployments", Status: "running", Container: "live", IP: "172.20.0.2"},
		{ID: "gone", Kind: "deployments", Status: "running", Container: "gone", IP: "172.20.0.3"},
	} {
		if err := before.Save(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := before.DB.Close(); err != nil {
		t.Fatal(err)
	}
	after, err := openStore(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { after.DB.Close() })
	a := &Server{store: after, data: dir}
	a.initLive()
	pending := a.restore()
	get := func(id string) Record {
		t.Helper()
		d, err := after.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := get("building"); d.Status != "failed" || d.Finished == nil {
		t.Fatalf("interrupted deployment: status=%s finished=%v", d.Status, d.Finished)
	}
	outage := errors.New("cannot connect to the Docker daemon")
	pending, err = a.restoreDocker(t.Context(), pending, func(_ context.Context, args ...string) (string, error) {
		if args[0] != "version" {
			t.Fatalf("unexpected Docker operation during outage: %v", args)
		}
		return "", outage
	})
	if !errors.Is(err, outage) || len(pending) != 3 || get("active").Status != "running" {
		t.Fatalf("outage: pending=%d err=%v deployment=%+v", len(pending), err, get("active"))
	}
	var cleaned bool
	pending, err = a.restoreDocker(t.Context(), pending, func(_ context.Context, args ...string) (string, error) {
		name := args[len(args)-1]
		switch {
		case args[0] == "rm":
			cleaned = cleaned || name == "startship-app-building"
		case args[0] == "container":
			if name == "gone" {
				return "", errors.New("Error: No such container: gone")
			}
			return "172.20.0.9", nil
		}
		return "", nil
	})
	if err != nil || len(pending) != 0 || !cleaned {
		t.Fatalf("recovery: pending=%d cleanup=%t err=%v", len(pending), cleaned, err)
	}
	if d := get("active"); d.Status != "running" || d.IP != "172.20.0.9" {
		t.Fatalf("active deployment after Docker recovery: %+v", d)
	}
	if d := get("gone"); d.Status != "failed" || d.IP != "" || !strings.Contains(d.Log, "unavailable") {
		t.Fatalf("missing deployment after Docker recovery: %+v", d)
	}
}
