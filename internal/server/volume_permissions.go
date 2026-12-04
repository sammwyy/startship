package server

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

const managedVolumePrefix = "startship-vol-"

func prepareVolumeOwnership(docker func(...string) (string, error), container, prefix string) error {
	const format = "{{json .Config.User}}\n{{json .Mounts}}"
	out, err := docker("container", "inspect", "--format", format, container)
	if err != nil {
		return fmt.Errorf("inspect volume ownership for %s: %w", container, err)
	}
	var user string
	var mounts []struct {
		Type, Name string
		RW         bool
	}
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&user); err != nil {
		return fmt.Errorf("read container user for %s: %w", container, err)
	}
	if user == "" || user == "0" {
		return nil
	}
	if err := dec.Decode(&mounts); err != nil {
		return fmt.Errorf("read container mounts for %s: %w", container, err)
	}
	var volumes []string
	for _, m := range mounts {
		if m.Type == "volume" && m.RW && strings.HasPrefix(m.Name, prefix) {
			volumes = append(volumes, m.Name)
		}
	}
	if len(volumes) == 0 {
		return nil
	}
	uid, gid, err := resolveContainerUser(user, func(file string) (string, error) {
		return containerAccountFile(container, file)
	})
	if err != nil {
		return fmt.Errorf("resolve container user for %s: %w", container, err)
	}
	if uid == 0 {
		return nil
	}
	for _, volume := range volumes {
		mount := "type=volume,source=" + volume + ",destination=/data,volume-nocopy"
		if _, err := docker("run", "--rm", "--network", "none", "--read-only", "--user", "0:0",
			"--cap-drop", "ALL", "--cap-add", "CHOWN", "--security-opt", "no-new-privileges",
			"--mount", mount, "--entrypoint", "/bin/chown", "busybox:1.37", "-h",
			fmt.Sprintf("%d:%d", uid, gid), "/data"); err != nil {
			return fmt.Errorf("set ownership of volume %s: %w", volume, err)
		}
	}
	return nil
}

func resolveContainerUser(user string, readFile func(string) (string, error)) (uid, gid uint64, err error) {
	name, group, _ := strings.Cut(user, ":")
	id, numeric := accountID(name)
	if name == "" {
		numeric = true
	}
	uid = id
	if !numeric || group == "" {
		passwd, err := readFile("/etc/passwd")
		if err != nil {
			return 0, 0, err
		}
		found := false
		for line := range strings.SplitSeq(passwd, "\n") {
			fields := strings.Split(strings.TrimSpace(line), ":")
			if len(fields) < 4 {
				continue
			}
			entryUID, uidOK := accountID(fields[2])
			entryGID, gidOK := accountID(fields[3])
			if uidOK && gidOK && (numeric && entryUID == id || !numeric && fields[0] == name) {
				uid, gid, found = entryUID, entryGID, true
				break
			}
		}
		if !numeric && !found {
			return 0, 0, fmt.Errorf("user %q not found in /etc/passwd", name)
		}
	}
	if group == "" {
		return uid, gid, nil
	}
	if gid, ok := accountID(group); ok {
		return uid, gid, nil
	}
	groups, err := readFile("/etc/group")
	if err != nil {
		return 0, 0, err
	}
	for line := range strings.SplitSeq(groups, "\n") {
		fields := strings.Split(strings.TrimSpace(line), ":")
		if len(fields) >= 3 && fields[0] == group {
			if gid, ok := accountID(fields[2]); ok {
				return uid, gid, nil
			}
		}
	}
	return 0, 0, fmt.Errorf("group %q not found in /etc/group", group)
}

func accountID(value string) (uint64, bool) {
	id, err := strconv.ParseUint(value, 10, 32)
	return id, err == nil && id < 1<<32-1
}

func containerAccountFile(container, file string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", "cp", "-L", container+":"+file, "-")
	var stderr commandTail
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	const limit = 1 << 20
	data, readErr := io.ReadAll(io.LimitReader(stdout, limit+1))
	if readErr != nil || len(data) > limit {
		cancel()
		cmd.Wait()
		if readErr != nil {
			return "", readErr
		}
		return "", fmt.Errorf("container %s exceeds the account archive size limit", file)
	}
	if err := cmd.Wait(); err != nil {
		if strings.Contains(stderr.text, "Could not find the file "+file+" in container") {
			return "", nil
		}
		return "", fmt.Errorf("read container %s: %w: %s", file, err, strings.TrimSpace(stderr.text))
	}
	archive := tar.NewReader(bytes.NewReader(data))
	header, err := archive.Next()
	if err != nil {
		return "", fmt.Errorf("read %s archive: %w", file, err)
	}
	if header.Typeflag != tar.TypeReg {
		return "", fmt.Errorf("container %s is not a regular file", file)
	}
	content, err := io.ReadAll(archive)
	return string(content), err
}
