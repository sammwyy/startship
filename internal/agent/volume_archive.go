package agent

import (
	"context"
	"io"
	"net/http"
	"os"
	"os/exec"

	"github.com/sammwyy/startship/internal/backup"
)

type archiveExchange func(context.Context, string, io.Reader) (*http.Response, error)

func (e executor) volumeArchive(ctx context.Context, c Command, exchange archiveExchange) string {
	name := volumeName(c.DeploymentID)
	exists, owned, err := dockerOwnership(ctx, "volume", name, "volume", c.DeploymentID, c.WorkspaceID, c.Generation)
	if err != nil || exists && !owned {
		return "runtime_identity_mismatch"
	}
	a := c.Archive
	if a.Action == "remove" {
		if exists {
			if _, err := docker(ctx, nil, "volume", "rm", name); err != nil {
				return "volume_archive_failed"
			}
		}
		return ""
	}
	if a.Action == "capture" && !exists || a.Action == "extract" && exists {
		return "runtime_identity_mismatch"
	}
	if a.Action != "capture" && (a.Action != "extract" || a.Manifest == nil || a.Manifest.Validate() != nil || a.Manifest.Archive.SizeBytes > MaxVolumeArchive) {
		return "volume_archive_failed"
	}
	image := os.Getenv("STARTSHIP_BACKUP_IMAGE")
	if image == "" {
		image = "busybox:1.37"
	}
	if _, err := docker(ctx, nil, "image", "inspect", image); err != nil {
		if _, err := docker(ctx, nil, "pull", image); err != nil {
			return "image_unavailable"
		}
	}
	file, err := os.CreateTemp(e.dir, "volume-archive-")
	if err != nil {
		return "volume_archive_failed"
	}
	defer os.Remove(file.Name())
	defer file.Close()
	run := []string{"--host", "unix:///var/run/docker.sock", "run", "--rm", "--network", "none"}
	if a.Action == "capture" {
		cmd := exec.CommandContext(ctx, "docker", append(run, "-v", name+":/data:ro", image, "tar", "-cf", "-", "-C", "/data", ".")...)
		out, err := cmd.StdoutPipe()
		if err != nil || cmd.Start() != nil {
			return "volume_archive_failed"
		}
		n, copyErr := io.Copy(file, io.LimitReader(out, MaxVolumeArchive+1))
		out.Close()
		if cmd.Wait() != nil || copyErr != nil || n > MaxVolumeArchive {
			return "volume_archive_failed"
		}
		if _, err := file.Seek(0, io.SeekStart); err != nil {
			return "volume_archive_failed"
		}
		res, err := exchange(ctx, "capture", file)
		if err != nil {
			return "volume_archive_failed"
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusNoContent {
			return "volume_archive_failed"
		}
		return ""
	}
	res, err := exchange(ctx, "extract", nil)
	if err != nil {
		return "volume_archive_failed"
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return "volume_archive_failed"
	}
	n, err := io.Copy(file, io.LimitReader(res.Body, a.Manifest.Archive.SizeBytes+1))
	if err != nil || n != a.Manifest.Archive.SizeBytes {
		return "volume_archive_failed"
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "volume_archive_failed"
	}
	if _, err := backup.VerifyArchive(*a.Manifest, file, backup.DefaultLimits); err != nil {
		return "volume_archive_failed"
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "volume_archive_failed"
	}
	args := append([]string{"volume", "create"}, agentLabels("volume", c.DeploymentID, c.WorkspaceID, c.Generation)...)
	if _, err := docker(ctx, nil, append(args, name)...); err != nil {
		return "volume_archive_failed"
	}
	cmd := exec.CommandContext(ctx, "docker", append(run, "-i", "-v", name+":/data", image, "tar", "-xzf", "-", "-C", "/data")...)
	cmd.Stdin = file
	if err := cmd.Run(); err != nil {
		return "volume_archive_failed"
	}
	return ""
}
