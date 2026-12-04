package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"

	"github.com/sammwyy/startship/internal/version"
)

const UpgradeKeyEnv = "STARTSHIP_AGENT_UPGRADE_PUBLIC_KEY"
const maxUpgradeBinary = 64 << 20

var ErrUpgradeRestart = errors.New("agent upgrade installed; restart required")
var releaseVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,79}$`)

type UpgradeEnvelope struct {
	Manifest  []byte `json:"manifest"`
	Signature []byte `json:"signature"`
}

type UpgradeManifest struct {
	FromVersion  string `json:"from_version"`
	FromProtocol int    `json:"from_protocol"`
	Version      string `json:"version"`
	Protocol     int    `json:"protocol"`
	Architecture string `json:"architecture"`
	URL          string `json:"url"`
	SHA256       string `json:"sha256"`
	Size         int64  `json:"size"`
}

func UpgradeKey() ed25519.PublicKey {
	key, err := base64.StdEncoding.DecodeString(os.Getenv(UpgradeKeyEnv))
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil
	}
	return key
}

func VerifyUpgrade(e UpgradeEnvelope, key ed25519.PublicKey) (UpgradeManifest, error) {
	var m UpgradeManifest
	if len(key) != ed25519.PublicKeySize || len(e.Manifest) > 8192 ||
		!ed25519.Verify(key, e.Manifest, e.Signature) {
		return m, errors.New("invalid upgrade signature")
	}
	d := json.NewDecoder(bytes.NewReader(e.Manifest))
	d.DisallowUnknownFields()
	if err := d.Decode(&m); err != nil || d.Decode(new(any)) != io.EOF {
		return m, errors.New("invalid signed manifest")
	}
	u, err := url.Parse(m.URL)
	digest, digestErr := hex.DecodeString(m.SHA256)
	if !releaseVersion.MatchString(m.FromVersion) || !releaseVersion.MatchString(m.Version) || m.Version == m.FromVersion ||
		!Compatible(m.FromProtocol) || !Compatible(m.Protocol) ||
		(m.Architecture != "amd64" && m.Architecture != "arm64") ||
		err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Fragment != "" ||
		digestErr != nil || len(digest) != sha256.Size || m.Size < 1 || m.Size > maxUpgradeBinary {
		return m, errors.New("incompatible signed upgrade manifest")
	}
	return m, nil
}

func installUpgrade(ctx context.Context, envelope UpgradeEnvelope) string {
	m, err := VerifyUpgrade(envelope, UpgradeKey())
	if err != nil || m.FromVersion != version.Version || m.FromProtocol != Protocol || m.Architecture != runtime.GOARCH {
		return "upgrade_untrusted"
	}
	executable, err := os.Executable()
	if err != nil {
		return "upgrade_install_failed"
	}
	info, err := os.Lstat(executable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0022 != 0 {
		return "upgrade_install_failed"
	}
	return downloadUpgrade(ctx, m, executable, info.Mode().Perm(), &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
}

func downloadUpgrade(ctx context.Context, m UpgradeManifest, executable string, mode os.FileMode, client *http.Client) string {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.URL, nil)
	if err != nil {
		return "upgrade_download_failed"
	}
	response, err := client.Do(request)
	if err != nil {
		return "upgrade_download_failed"
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength >= 0 && response.ContentLength != m.Size {
		return "upgrade_download_failed"
	}
	file, err := os.CreateTemp(filepath.Dir(executable), ".startship-upgrade-*")
	if err != nil {
		return "upgrade_install_failed"
	}
	defer os.Remove(file.Name())
	defer file.Close()
	hash := sha256.New()
	size, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(response.Body, m.Size+1))
	expected, _ := hex.DecodeString(m.SHA256)
	if err != nil || size != m.Size || !bytes.Equal(hash.Sum(nil), expected) {
		return "upgrade_digest_mismatch"
	}
	if file.Chmod(mode) != nil || file.Sync() != nil || file.Close() != nil || os.Rename(file.Name(), executable) != nil {
		return "upgrade_install_failed"
	}
	return ""
}
