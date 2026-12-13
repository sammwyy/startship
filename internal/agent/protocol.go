package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"regexp"

	"github.com/sammwyy/startship/internal/backup"
)

const (
	Protocol          = 3
	BuildArgsProtocol = 3
	OldestProtocol    = 1
	MaxMessage        = 1 << 20
	MaxBuildContext   = 32 << 20
)

type Enrollment struct {
	URL         string `json:"url"`
	CA          []byte `json:"ca"`
	Token       string `json:"token"`
	TailnetPeer string `json:"tailnet_peer,omitempty"`
}

type CertificateRequest struct {
	Token string `json:"token,omitempty"`
	CSR   []byte `json:"csr"`
}

type CertificateResponse struct {
	ID          string `json:"id"`
	Certificate []byte `json:"certificate"`
}

type Heartbeat struct {
	Protocol      int    `json:"protocol"`
	Version       string `json:"version"`
	OS            string `json:"os"`
	Architecture  string `json:"architecture"`
	CPUs          int    `json:"cpus"`
	MemoryBytes   uint64 `json:"memory_bytes"`
	DiskFreeBytes uint64 `json:"disk_free_bytes"`
	Docker        bool   `json:"docker"`
}

type WorkRequest struct {
	Protocol int `json:"protocol"`
}

const MaxInventory = 4096

type Inventory struct {
	Entries      []InventoryEntry `json:"entries"`
	UpgradeKeyID string           `json:"upgrade_key_id,omitempty"`
	Services     bool             `json:"services,omitempty"`
	Archives     bool             `json:"archives,omitempty"`
}

type InventoryEntry struct {
	Kind        string `json:"kind"`
	ID          string `json:"id"`
	WorkspaceID string `json:"workspace_id"`
	Generation  int64  `json:"generation"`
	Running     bool   `json:"running,omitempty"`
}

type Command struct {
	ID           string            `json:"id"`
	Operation    string            `json:"operation"`
	DeploymentID string            `json:"deployment_id"`
	WorkspaceID  string            `json:"workspace_id"`
	Generation   int64             `json:"generation"`
	Deadline     int64             `json:"deadline"`
	Port         int               `json:"port"`
	NoCache      bool              `json:"no_cache,omitempty"`
	SourceDigest string            `json:"source_digest,omitempty"`
	Context      []byte            `json:"context,omitempty"`
	Variables    map[string]string `json:"variables,omitempty"`
	BuildArgs    map[string]string `json:"build_args,omitempty"`
	Upgrade      *UpgradeEnvelope  `json:"upgrade,omitempty"`
	Service      *ServiceCommand   `json:"service,omitempty"`
	Archive      *ArchiveCommand   `json:"archive,omitempty"`
}

const MaxVolumeArchive = 64 << 30

type ArchiveCommand struct {
	Action   string           `json:"action"`
	Manifest *backup.Manifest `json:"manifest,omitempty"`
}

type ServiceCommand struct {
	Action           string            `json:"action"`
	Engine           string            `json:"engine,omitempty"`
	Version          string            `json:"version,omitempty"`
	ExternalPort     int               `json:"external_port,omitempty"`
	VolumeID         string            `json:"volume_id,omitempty"`
	VolumeGeneration int64             `json:"volume_generation,omitempty"`
	CreateVolume     bool              `json:"create_volume,omitempty"`
	Config           map[string]string `json:"config,omitempty"`
}

type Result struct {
	ID         string `json:"id"`
	Generation int64  `json:"generation"`
	OK         bool   `json:"ok"`
	ImageID    string `json:"image_id,omitempty"`
	Code       string `json:"code,omitempty"`
}

type Tunnel struct {
	ID           string `json:"id"`
	DeploymentID string `json:"deployment_id"`
	WorkspaceID  string `json:"workspace_id"`
	Generation   int64  `json:"generation"`
	Port         int    `json:"port"`
}

func Compatible(v int) bool { return v >= OldestProtocol && v <= Protocol }

func Digest(data []byte) string {
	d := sha256.Sum256(data)
	return hex.EncodeToString(d[:])
}

var validID = regexp.MustCompile("^[a-f0-9]{48}$")

func ValidID(id string) bool { return validID.MatchString(id) }

func Decode(w http.ResponseWriter, r *http.Request, dst any) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, MaxMessage))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return &json.SyntaxError{}
	}
	return nil
}
