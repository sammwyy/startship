// Package backup implements Startship's independently recoverable backup
// artifacts: a gzip-compressed tar archive plus a self-contained, secret-free
// JSON manifest, stored on a destination that outlives the host.
package backup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	Format          = "startship-backup"
	ManifestVersion = 1
	ManifestName    = "manifest.json"
	ArchiveName     = "data.tar.gz"
	maxManifestSize = 1 << 20
)

// Consistency levels a capture can report.
const (
	ConsistencyStopped = "stopped" // service stopped for the whole capture
	ConsistencyPaused  = "paused"  // service processes frozen: crash-consistent
)

type Manifest struct {
	Format      string     `json:"format"`
	Version     int        `json:"version"`
	BackupID    string     `json:"backup_id"`
	WorkspaceID string     `json:"workspace_id"`
	CreatedAt   time.Time  `json:"created_at"`
	CompletedAt time.Time  `json:"completed_at"`
	Trigger     string     `json:"trigger"`
	Adapter     string     `json:"adapter"`
	Consistency string     `json:"consistency"`
	Startship   string     `json:"startship_version"`
	Target      Target     `json:"target"`
	Archive     Archive    `json:"archive"`
	Encryption  Encryption `json:"encryption"`
}

type Target struct {
	Kind          string `json:"kind"`
	ResourceID    string `json:"resource_id"`
	Name          string `json:"name"`
	Engine        string `json:"engine,omitempty"`
	EngineVersion string `json:"engine_version,omitempty"`
	EnvironmentID string `json:"environment_id,omitempty"`
	VolumeID      string `json:"volume_id,omitempty"`
	VolumeName    string `json:"volume_name,omitempty"`
	DataPath      string `json:"data_path,omitempty"`
}

type Archive struct {
	Object            string `json:"object"`
	Format            string `json:"format"`
	Compression       string `json:"compression"`
	Digest            string `json:"digest"`
	SizeBytes         int64  `json:"size_bytes"`
	UncompressedBytes int64  `json:"uncompressed_bytes"`
	Entries           int64  `json:"entries"`
}

// Encryption records how the archive is protected. Version 1 artifacts are
// not encrypted; the digest detects corruption but does not prove provenance.
type Encryption struct {
	Mode string `json:"mode"`
}

var (
	idPattern     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,127}$`)
	digestPattern = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

func ValidID(id string) bool { return idPattern.MatchString(id) }

// Validate checks a manifest's shape before any of its values are trusted.
func (m Manifest) Validate() error {
	switch {
	case m.Format != Format:
		return errors.New("not a Startship backup manifest")
	case m.Version != ManifestVersion:
		return fmt.Errorf("unsupported manifest version %d", m.Version)
	case !ValidID(m.BackupID):
		return errors.New("invalid backup id")
	case m.Target.Kind != "managed_service" && m.Target.Kind != "volume":
		return errors.New("invalid target kind")
	case m.Adapter == "" || len(m.Adapter) > 64:
		return errors.New("invalid adapter")
	case m.Consistency != ConsistencyStopped && m.Consistency != ConsistencyPaused:
		return errors.New("invalid consistency level")
	case m.Archive.Object != ArchiveName || m.Archive.Format != "tar" || m.Archive.Compression != "gzip":
		return errors.New("unsupported archive format")
	case !digestPattern.MatchString(m.Archive.Digest):
		return errors.New("invalid archive digest")
	case m.Archive.SizeBytes <= 0 || m.Archive.UncompressedBytes < 0 || m.Archive.Entries < 0:
		return errors.New("invalid archive size")
	case m.Encryption.Mode != "none":
		return errors.New("unsupported encryption mode")
	}
	return nil
}

// Marshal encodes a validated manifest.
func (m Manifest) Marshal() ([]byte, error) {
	if err := m.Validate(); err != nil {
		return nil, err
	}
	return json.MarshalIndent(m, "", "  ")
}

// ParseManifest decodes and validates an untrusted manifest.
func ParseManifest(r io.Reader) (Manifest, error) {
	var m Manifest
	b, err := io.ReadAll(io.LimitReader(r, maxManifestSize+1))
	if err != nil {
		return m, err
	}
	if len(b) > maxManifestSize {
		return m, errors.New("manifest too large")
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil {
		return m, fmt.Errorf("invalid manifest: %w", err)
	}
	return m, m.Validate()
}

// CleanPrefix normalizes a destination key prefix and rejects traversal.
func CleanPrefix(prefix string) (string, error) {
	prefix = strings.Trim(strings.TrimSpace(prefix), "/")
	if prefix == "" {
		return "", nil
	}
	if strings.Contains(prefix, "\\") || strings.ContainsAny(prefix, "\x00\n\r") || len(prefix) > 512 {
		return "", errors.New("invalid prefix")
	}
	for _, part := range strings.Split(prefix, "/") {
		if part == "" || part == "." || part == ".." {
			return "", errors.New("invalid prefix")
		}
	}
	return prefix, nil
}

func objectKey(prefix, id, name string) string {
	if prefix == "" {
		return id + "/" + name
	}
	return path.Join(prefix, id, name)
}

func ArchiveKey(prefix, id string) string  { return objectKey(prefix, id, ArchiveName) }
func ManifestKey(prefix, id string) string { return objectKey(prefix, id, ManifestName) }
