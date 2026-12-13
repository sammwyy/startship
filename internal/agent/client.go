package agent

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/sammwyy/startship/internal/version"
	"golang.org/x/term"
)

type identity struct {
	URL         string
	CA          []byte
	ID          string
	Key         ed25519.PrivateKey
	Certificate []byte
	TailnetPeer string
}

func pinnedClient(endpoint string, ca []byte, id *identity, tailnetPeer string) (*http.Client, error) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Path != "" {
		return nil, errors.New("expected a bare HTTPS controller URL")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, errors.New("invalid pinned controller CA")
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}
	if id != nil {
		if !ValidID(id.ID) || len(id.Key) != ed25519.PrivateKeySize {
			return nil, errors.New("invalid agent identity")
		}
		leaf, err := x509.ParseCertificate(id.Certificate)
		if err != nil || leaf.Subject.CommonName != id.ID {
			return nil, errors.New("invalid agent certificate")
		}
		cfg.Certificates = []tls.Certificate{{Certificate: [][]byte{id.Certificate}, PrivateKey: id.Key, Leaf: leaf}}
	}
	transport := &http.Transport{TLSClientConfig: cfg, IdleConnTimeout: 45 * time.Second}
	if tailnetPeer != "" {
		if !IsTailnetIP(tailnetPeer) {
			return nil, errors.New("invalid Tailscale controller address")
		}
		transport.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			return tailnetDial(ctx, network, addr, tailnetPeer)
		}
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

func call(ctx context.Context, client *http.Client, endpoint, path string, input, output any, status int) error {
	body, err := json.Marshal(input)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != status {
		if res.StatusCode == http.StatusNotFound && path == "/inventory" {
			return errInventoryUnsupported
		}
		return fmt.Errorf("agent controller returned HTTP %d for %s", res.StatusCode, path)
	}
	if output != nil {
		err := json.NewDecoder(io.LimitReader(res.Body, MaxBuildContext*2+MaxMessage)).Decode(output)
		if err == io.EOF && status == 200 && path == "/work" {
			return nil
		}
		return err
	}
	return nil
}

func nodeCSR(key ed25519.PrivateKey) ([]byte, error) {
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
}

func Enroll(ctx context.Context, dir, file string) error {
	path := filepath.Join(dir, "identity.json")
	if _, err := os.Lstat(path); err == nil {
		return errors.New("agent is already enrolled; use a new state directory for a new node")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := ReadPrivate(file)
	if err != nil {
		return err
	}
	var bundle Enrollment
	if err := json.Unmarshal(raw, &bundle); err != nil || !ValidID(bundle.Token) {
		return errors.New("invalid enrollment file")
	}
	return enrollIdentity(ctx, path, bundle, "/enroll")
}

func Join(ctx context.Context, dir, endpoint, caFile, peer string, input *os.File) error {
	path := filepath.Join(dir, "identity.json")
	if _, err := os.Lstat(path); err == nil {
		return errors.New("agent is already enrolled; use a new state directory for a new node")
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if peer != "" {
		if _, err := DetectTailnet(ctx); err != nil {
			return err
		}
	}
	ca, err := ReadPrivate(caFile)
	if err != nil {
		return err
	}
	var raw []byte
	if term.IsTerminal(int(input.Fd())) {
		fmt.Fprint(os.Stderr, "Paste your one-time Startship invitation: ")
		raw, err = term.ReadPassword(int(input.Fd()))
		fmt.Fprintln(os.Stderr)
	} else {
		raw, err = io.ReadAll(io.LimitReader(input, 4097))
	}
	if err != nil || len(raw) > 4096 || len(bytes.TrimSpace(raw)) == 0 {
		return errors.New("invalid join invitation input")
	}
	return enrollIdentity(ctx, path, Enrollment{URL: endpoint, CA: ca, Token: string(bytes.TrimSpace(raw)), TailnetPeer: peer}, "/join/enroll")
}

func enrollIdentity(ctx context.Context, path string, bundle Enrollment, enrollmentPath string) error {
	client, err := pinnedClient(bundle.URL, bundle.CA, nil, bundle.TailnetPeer)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	csr, err := nodeCSR(key)
	if err != nil {
		return err
	}
	var result CertificateResponse
	if err := call(ctx, client, bundle.URL, enrollmentPath, CertificateRequest{Token: bundle.Token, CSR: csr}, &result, 201); err != nil {
		return err
	}
	return saveIdentity(path, identity{URL: bundle.URL, CA: bundle.CA, ID: result.ID, Key: key, Certificate: result.Certificate, TailnetPeer: bundle.TailnetPeer})
}

func saveIdentity(path string, id identity) error {
	raw, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return WritePrivate(path, raw)
}

func Run(ctx context.Context, dir string) error {
	path := filepath.Join(dir, "identity.json")
	raw, err := ReadPrivate(path)
	if err != nil {
		return err
	}
	var id identity
	if err := json.Unmarshal(raw, &id); err != nil {
		return errors.New("invalid agent identity file")
	}
	client, err := pinnedClient(id.URL, id.CA, &id, id.TailnetPeer)
	if err != nil {
		return err
	}
	defer func() { client.CloseIdleConnections() }()
	beat := func() error {
		cert, err := x509.ParseCertificate(id.Certificate)
		if err != nil {
			return err
		}
		if time.Until(cert.NotAfter) < CertificateLifetime/2 {
			csr, err := nodeCSR(id.Key)
			if err != nil {
				return err
			}
			var result CertificateResponse
			if err := call(ctx, client, id.URL, "/renew", CertificateRequest{CSR: csr}, &result, 200); err != nil {
				return err
			}
			if result.ID != id.ID {
				return errors.New("renewed agent certificate has unexpected identity")
			}
			next := id
			next.Certificate = result.Certificate
			nextClient, err := pinnedClient(next.URL, next.CA, &next, next.TailnetPeer)
			if err != nil {
				return err
			}
			if err := saveIdentity(path, next); err != nil {
				return err
			}
			client.CloseIdleConnections()
			client, id = nextClient, next
		}
		probe, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, dockerErr := docker(probe, nil, "info", "--format", "{{.ServerVersion}}")
		cancel()
		if dockerErr == nil {
			scan, cancel := context.WithTimeout(ctx, 5*time.Second)
			snapshot, err := readInventory(scan)
			cancel()
			if err != nil {
				return err
			}
			if key := UpgradeKey(); key != nil {
				snapshot.UpgradeKeyID = Digest(key)
			}
			snapshot.Services = true
			snapshot.Archives = true
			if err := call(ctx, client, id.URL, "/inventory", snapshot, nil, 204); err != nil && !errors.Is(err, errInventoryUnsupported) {
				return err
			}
		}
		hb := Heartbeat{Protocol: Protocol, Version: version.Version, OS: runtime.GOOS, Architecture: runtime.GOARCH, CPUs: runtime.NumCPU(), Docker: dockerErr == nil}
		hb.MemoryBytes, hb.DiskFreeBytes = hostCapacity(dir)
		return call(ctx, client, id.URL, "/heartbeat", hb, nil, 204)
	}
	ticker := time.NewTicker(8 * time.Second)
	defer ticker.Stop()
	workCtx, stopWork := context.WithCancel(ctx)
	defer stopWork()
	type connection struct {
		client *http.Client
		url    string
	}
	connections := make(chan connection, 1)
	relayConnections := make(chan connection, 1)
	upgradeRestart := make(chan struct{}, 1)
	go func() {
		ex := executor{dir}
		current := <-connections
		for workCtx.Err() == nil {
			select {
			case current = <-connections:
			default:
			}
			var cmd Command
			err := call(workCtx, current.client, current.url, "/work", WorkRequest{Protocol: Protocol}, &cmd, 200)
			if err == nil && cmd.ID != "" {
				result := ex.executeWithArchive(workCtx, cmd, func(ctx context.Context, operation string, body io.Reader) (*http.Response, error) {
					httpClient := *current.client
					httpClient.Timeout = 0
					req, err := http.NewRequestWithContext(ctx, http.MethodPost, current.url+"/volume-archive/"+cmd.ID+"/"+operation, body)
					if err != nil {
						return nil, err
					}
					return httpClient.Do(req)
				})
				if err := call(workCtx, current.client, current.url, "/result", result, nil, 204); err == nil && cmd.Operation == "upgrade" && result.OK {
					upgradeRestart <- struct{}{}
					return
				}
			}
			select {
			case <-workCtx.Done():
			case <-time.After(time.Second):
			}
		}
	}()
	connections <- connection{client, id.URL}
	relayConnections <- connection{client, id.URL}
	go func() {
		current := <-relayConnections
		ex := executor{dir}
		slots := make(chan struct{}, 32)
		for workCtx.Err() == nil {
			select {
			case current = <-relayConnections:
			default:
			}
			var tunnel Tunnel
			err := call(workCtx, current.client, current.url, "/tunnels", WorkRequest{Protocol: Protocol}, &tunnel, 200)
			if err == nil && tunnel.ID != "" {
				select {
				case slots <- struct{}{}:
					go func(current connection) {
						defer func() { <-slots }()
						ex.relay(workCtx, current.client, current.url, tunnel)
					}(current)
				default:
				}
			}
			if err != nil {
				select {
				case <-workCtx.Done():
				case <-time.After(time.Second):
				}
			}
		}
	}()
	for {
		previous := client
		if err := beat(); err != nil && ctx.Err() == nil {
			log.Print(err)
		}
		if previous != client {
			select {
			case <-connections:
			default:
			}
			connections <- connection{client, id.URL}
			select {
			case <-relayConnections:
			default:
			}
			relayConnections <- connection{client, id.URL}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-upgradeRestart:
			return ErrUpgradeRestart
		case <-ticker.C:
		}
	}
}
