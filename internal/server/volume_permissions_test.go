package server

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestResolveContainerUser(t *testing.T) {
	readFile := func(file string) (string, error) {
		switch file {
		case "/etc/passwd":
			return "app:x:1000:1010::/app:/bin/sh\nother:x:1011:1012::/:/bin/sh", nil
		case "/etc/group":
			return "writers:x:2020:app", nil
		default:
			t.Fatalf("unexpected account file: %s", file)
			return "", nil
		}
	}
	for _, tc := range []struct {
		user     string
		uid, gid uint64
		invalid  bool
	}{
		{user: "1000:1001", uid: 1000, gid: 1001},
		{user: "1000", uid: 1000, gid: 1010},
		{user: "12345", uid: 12345, gid: 0},
		{user: "app", uid: 1000, gid: 1010},
		{user: "app:1001", uid: 1000, gid: 1001},
		{user: "app:writers", uid: 1000, gid: 2020},
		{user: "12345:writers", uid: 12345, gid: 2020},
		{user: ":2020", uid: 0, gid: 2020},
		{user: "missing", invalid: true},
		{user: "app:missing", invalid: true},
	} {
		t.Run(tc.user, func(t *testing.T) {
			uid, gid, err := resolveContainerUser(tc.user, readFile)
			if (err != nil) != tc.invalid || uid != tc.uid || gid != tc.gid {
				t.Fatalf("got %d:%d, %v; want %d:%d, invalid=%t", uid, gid, err, tc.uid, tc.gid, tc.invalid)
			}
		})
	}
}

func TestPrepareVolumeOwnership(t *testing.T) {
	const mounts = `[
		{"Type":"volume","Name":"startship-vol-data","RW":true},
		{"Type":"volume","Name":"startship-vol-config","RW":true},
		{"Type":"volume","Name":"startship-vol-readonly","RW":false},
		{"Type":"volume","Name":"image-volume","RW":true},
		{"Type":"bind","Name":"startship-vol-bind","RW":true}]`
	for _, user := range []string{"", "0:1234", "1000:1001"} {
		t.Run(fmt.Sprintf("user=%q", user), func(t *testing.T) {
			var prepared []string
			runErr := errors.New("chown failed")
			docker := func(args ...string) (string, error) {
				if args[0] == "container" && args[1] == "inspect" {
					return fmt.Sprintf("%q\n%s", user, mounts), nil
				}
				i := slices.Index(args, "--mount")
				if args[0] != "run" || i == -1 || !slices.Equal(args[len(args)-3:], []string{"-h", "1000:1001", "/data"}) {
					t.Fatalf("unexpected Docker invocation: %v", args)
				}
				prepared = append(prepared, args[i+1])
				if len(prepared) == 2 {
					return "", runErr
				}
				return "", nil
			}
			err := prepareVolumeOwnership(docker, "app", managedVolumePrefix)
			if user != "1000:1001" {
				if err != nil || len(prepared) != 0 {
					t.Fatalf("root-owned workload should not change volumes: %v, %v", prepared, err)
				}
				return
			}
			want := []string{
				"type=volume,source=startship-vol-data,destination=/data,volume-nocopy",
				"type=volume,source=startship-vol-config,destination=/data,volume-nocopy",
			}
			if !slices.Equal(prepared, want) || !errors.Is(err, runErr) {
				t.Fatalf("prepared %v, err=%v", prepared, err)
			}
		})
	}
}

func TestPrepareVolumeOwnershipDocker(t *testing.T) {
	if os.Getenv("STARTSHIP_TEST_DOCKER") != "1" {
		t.Skip("set STARTSHIP_TEST_DOCKER=1 with busybox:1.37 installed")
	}
	docker := (&Server{}).serviceDocker
	run := func(args ...string) string {
		t.Helper()
		out, err := docker(args...)
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(out)
	}
	for _, tc := range []struct{ user, owner string }{
		{"1000:1001", "1000:1001"},
		{"12345", "12345:0"},
		{"nobody:nobody", "65534:65534"},
	} {
		t.Run(tc.user, func(t *testing.T) {
			name := "startship-permissions-test-" + randomID()
			volume := volumeName(name)
			image := name + ":local"
			t.Cleanup(func() {
				docker("rm", "-f", name, name+"-base")
				docker("volume", "rm", volume)
				docker("image", "rm", image)
			})
			run("run", "--name", name+"-base", "busybox:1.37", "sh", "-c", "mkdir /data && touch /data/seed")
			run("commit", "--change", "USER "+tc.user, name+"-base", image)
			run("volume", "create", volume)
			run("create", "--name", name, "-v", volume+":/data", image, "sh", "-ec",
				"stat -c '%u:%g' /data /data/seed; echo '{}' > /data/config.json; cat /data/config.json")
			if before, err := docker("start", "-a", name); err == nil || !strings.Contains(before, "Permission denied") {
				t.Fatalf("expected first start to be unable to write: %s, %v", before, err)
			}
			if err := prepareVolumeOwnership(docker, name, managedVolumePrefix); err != nil {
				t.Fatal(err)
			}
			if got := run("start", "-a", name); got != tc.owner+"\n0:0\n{}" {
				t.Fatalf("unexpected ownership or write result: %q", got)
			}
			t.Logf("USER %s created /data/config.json; the image's seed file kept its ownership", tc.user)
		})
	}
}
