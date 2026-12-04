package agent

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

func TestSignedUpgradeManifestAndAtomicChecksum(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	const release = "verified release"
	var content atomic.Value
	content.Store(release)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, content.Load().(string))
	}))
	defer server.Close()
	m := UpgradeManifest{FromVersion: "v0.18.0", FromProtocol: OldestProtocol, Version: "v0.19.0",
		Protocol: Protocol, Architecture: "amd64", URL: server.URL, SHA256: Digest([]byte(release)), Size: int64(len(release))}
	sign := func(m UpgradeManifest) UpgradeEnvelope {
		raw, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return UpgradeEnvelope{Manifest: raw, Signature: ed25519.Sign(key, raw)}
	}
	env := sign(m)
	if got, err := VerifyUpgrade(env, pub); err != nil || got != m {
		t.Fatalf("manifest = %+v, err = %v", got, err)
	}
	env.Manifest[0] ^= 1
	if _, err := VerifyUpgrade(env, pub); err == nil {
		t.Fatal("accepted tampered manifest")
	}
	future := m
	future.Protocol = Protocol + 1
	if _, err := VerifyUpgrade(sign(future), pub); err == nil {
		t.Fatal("accepted unsupported target wire version")
	}
	binary := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(binary, []byte("original"), 0700); err != nil {
		t.Fatal(err)
	}
	content.Store("tampered release")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if code := downloadUpgrade(ctx, m, binary, 0700, server.Client()); code != "upgrade_digest_mismatch" {
		t.Fatal(code)
	}
	if got, err := os.ReadFile(binary); err != nil || string(got) != "original" {
		t.Fatalf("rejected upgrade changed executable: %s, %v", got, err)
	}
	content.Store(release)
	if code := downloadUpgrade(ctx, m, binary, 0700, server.Client()); code != "" {
		t.Fatal(code)
	}
	if got, err := os.ReadFile(binary); err != nil || string(got) != release {
		t.Fatalf("verified executable = %s, %v", got, err)
	}
}

func TestAgentCommandJournalDeduplicates(t *testing.T) {
	ex := executor{dir: t.TempDir()}
	cmd := Command{ID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", DeploymentID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		WorkspaceID: "cccccccccccccccccccccccccccccccccccccccccccccccc", Operation: "deploy", Generation: 1,
		Deadline: time.Now().Add(time.Minute).Unix()}
	first := ex.execute(context.Background(), cmd)
	if first.Code != "invalid_context" {
		t.Fatal(first)
	}
	cmd.Deadline = 1
	if repeated := ex.execute(context.Background(), cmd); repeated != first {
		t.Fatalf("duplicate returned %v instead of %v", repeated, first)
	}
	cmd.Generation++
	if repeated := ex.execute(context.Background(), cmd); repeated.Code != "journal_error" {
		t.Fatal(repeated)
	}
}
