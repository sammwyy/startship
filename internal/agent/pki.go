package agent

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"time"
)

const CertificateLifetime = 24 * time.Hour

type authority struct {
	Cert []byte
	Key  ed25519.PrivateKey
}

type Authority struct {
	authority
	cert *x509.Certificate
}

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
}

func OpenAuthority(dir string) (*Authority, error) {
	path := filepath.Join(dir, "authority.json")
	var material authority
	data, err := ReadPrivate(path)
	if errors.Is(err, os.ErrNotExist) {
		pub, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		s, err := serial()
		if err != nil {
			return nil, err
		}
		now := time.Now()
		t := &x509.Certificate{SerialNumber: s, Subject: pkix.Name{CommonName: "Startship agents"}, NotBefore: now.Add(-5 * time.Minute), NotAfter: now.AddDate(10, 0, 0), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
		der, err := x509.CreateCertificate(rand.Reader, t, t, pub, priv)
		if err != nil {
			return nil, err
		}
		material = authority{Cert: der, Key: priv}
		data, err = json.Marshal(material)
		if err != nil {
			return nil, err
		}
		if err := WritePrivate(path, data); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, &material); err != nil {
		return nil, errors.New("invalid agent authority")
	}
	cert, err := x509.ParseCertificate(material.Cert)
	if err != nil || len(material.Key) != ed25519.PrivateKeySize || !cert.IsCA {
		return nil, errors.New("invalid agent authority")
	}
	pub, ok := cert.PublicKey.(ed25519.PublicKey)
	if !ok || !pub.Equal(material.Key.Public()) {
		return nil, errors.New("agent authority key does not match certificate")
	}
	return &Authority{authority: material, cert: cert}, nil
}

func (a *Authority) PEM() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.Cert})
}

func (a *Authority) SignInvitation(payload []byte) []byte {
	return ed25519.Sign(a.Key, payload)
}

func (a *Authority) VerifyInvitation(payload, signature []byte) bool {
	return ed25519.Verify(a.cert.PublicKey.(ed25519.PublicKey), payload, signature)
}

func (a *Authority) ServerTLS(host string, now time.Time) (*tls.Config, error) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	s, err := serial()
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{SerialNumber: s, NotBefore: now.Add(-5 * time.Minute), NotAfter: a.cert.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		t.IPAddresses = []net.IP{ip}
	} else {
		t.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, a.cert, pub, a.Key)
	if err != nil {
		return nil, err
	}
	cas := x509.NewCertPool()
	cas.AddCert(a.cert)
	return &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}, ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: cas}, nil
}

func (a *Authority) IssueNode(id string, csr []byte, now time.Time) ([]byte, string, int64, error) {
	req, err := x509.ParseCertificateRequest(csr)
	if err != nil || req.CheckSignature() != nil || req.PublicKeyAlgorithm != x509.Ed25519 || !ValidID(id) {
		return nil, "", 0, errors.New("invalid node certificate request")
	}
	s, err := serial()
	if err != nil {
		return nil, "", 0, err
	}
	expires := now.Add(CertificateLifetime)
	t := &x509.Certificate{SerialNumber: s, Subject: pkix.Name{CommonName: id}, NotBefore: now.Add(-5 * time.Minute), NotAfter: expires, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}
	der, err := x509.CreateCertificate(rand.Reader, t, a.cert, req.PublicKey, a.Key)
	return der, Digest(req.RawSubjectPublicKeyInfo), expires.Unix(), err
}

func ReadPrivate(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > MaxMessage {
		return nil, fmt.Errorf("%s must be a private regular file", path)
	}
	return os.ReadFile(path)
}

func WritePrivate(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}
