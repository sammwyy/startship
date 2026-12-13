package server

import (
	"bytes"
	"debug/buildinfo"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/agent"
	"github.com/sammwyy/startship/internal/update"
	"github.com/sammwyy/startship/internal/version"
)

//go:embed node_join.sh
var workerInstaller []byte

type joinClaims struct {
	Node, Endpoint, Peer, CA, Nonce string
	Expiry                          int64
}

const invitationPurpose = "startship-node-join-v1:"

func signJoin(ca *agent.Authority, c joinClaims) string {
	raw, _ := json.Marshal(c)
	sig := ca.SignInvitation(append([]byte(invitationPurpose), raw...))
	return base64.RawURLEncoding.EncodeToString(raw) + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func verifyJoin(ca *agent.Authority, token, endpoint, peer string, now time.Time) (joinClaims, bool) {
	claims, sig, ok := strings.Cut(token, ".")
	var c joinClaims
	if !ok || len(token) > 4096 {
		return c, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(claims)
	signature, sigErr := base64.RawURLEncoding.DecodeString(sig)
	if err != nil || sigErr != nil || !ca.VerifyInvitation(append([]byte(invitationPurpose), raw...), signature) || json.Unmarshal(raw, &c) != nil {
		return c, false
	}
	return c, endpoint != "" && c.Endpoint == endpoint && c.Peer == peer &&
		c.CA == agent.Digest(ca.PEM()) && c.Expiry > now.Unix() && agent.ValidID(c.Node) && agent.ValidID(c.Nonce)
}

func shellArg(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'" }

func workerJoinCommand(c joinClaims, ca []byte) string {
	u, _ := url.Parse(c.Endpoint)
	port := u.Port()
	if port == "" {
		port = "443"
	}
	args := ""
	preflight := ""
	if c.Peer != "" {
		preflight = "tailscale ip -4 >/dev/null || { printf '%s\\n' 'Tailscale is unavailable on the worker.' >&2; exit 1; }; "
		args = " --interface if!tailscale0 --resolve " + shellArg(u.Hostname()+":"+port+":"+c.Peer)
	}
	return "(set -eu; " + preflight + "umask 077; d=$(mktemp -d); trap 'rm -rf \"$d\"' EXIT; " +
		"printf %s " + shellArg(base64.StdEncoding.EncodeToString(ca)) + " | base64 -d >\"$d/ca.pem\"; " +
		"printf '%s  %s\\n' " + shellArg(c.CA) + " \"$d/ca.pem\" | sha256sum -c -; " +
		"curl -q --noproxy '*' --proto '=https' -fsS --max-time 30 --cacert \"$d/ca.pem\" --capath \"$d\"" + args + " -o \"$d/install\" " + shellArg(c.Endpoint+"/join/installer") + "; " +
		"printf '%s  %s\\n' " + shellArg(agent.Digest(workerInstaller)) + " \"$d/install\" | sha256sum -c -; " +
		"sh \"$d/install\" " + shellArg(c.Endpoint) + " \"$d/ca.pem\" " + shellArg(c.Peer) + ")"
}

func (a *Server) joinTransport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/join/installer":
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Write(workerInstaller)
	case r.Method == http.MethodPost && r.URL.Path == "/join/enroll":
		a.issueAgentCertificate(w, r, true)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/join/agent/"):
		arch := strings.TrimPrefix(r.URL.Path, "/join/agent/")
		if arch != "amd64" && arch != "arm64" {
			fail(w, 404, "unsupported agent architecture")
			return
		}
		data, err := a.agents.joinAsset(r, arch)
		if err != nil {
			fail(w, 503, "matching agent binary is unavailable")
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Header().Set("X-Startship-Checksum", agent.Digest(data))
		w.Write(data)
	default:
		fail(w, 404, "join operation not found")
	}
}

func (t *nodeTransport) joinAsset(r *http.Request, arch string) ([]byte, error) {
	t.assetsMu.Lock()
	defer t.assetsMu.Unlock()
	if data := t.assets[arch]; data != nil {
		return data, nil
	}
	var data []byte
	if update.ValidVersion(version.Version) {
		var err error
		data, err = update.FromEnv().FetchAgent(r.Context(), version.Version, arch)
		if err != nil {
			return nil, err
		}
	} else {
		dir := os.Getenv("STARTSHIP_AGENT_BUILD_DIR")
		if dir == "" {
			return nil, os.ErrNotExist
		}
		f, err := os.Open(filepath.Join(dir, "startship-agent_linux_"+arch))
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err = io.ReadAll(io.LimitReader(f, 128<<20+1))
		if err != nil {
			return nil, err
		}
		bi, err := buildinfo.Read(bytes.NewReader(data))
		if err != nil || len(data) > 128<<20 || bi.Path != "github.com/sammwyy/startship/cmd/startship-agent" {
			return nil, os.ErrInvalid
		}
		settings := map[string]string{}
		for _, s := range bi.Settings {
			settings[s.Key] = s.Value
		}
		if settings["GOOS"] != "linux" || settings["GOARCH"] != arch {
			return nil, os.ErrInvalid
		}
	}
	if t.assets == nil {
		t.assets = map[string][]byte{}
	}
	t.assets[arch] = data
	return data, nil
}
