package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

func ParsePrivateKey(raw string) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode([]byte(raw))
	if block != nil {
		if key, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
			return key, nil
		}
		if parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
			if key, ok := parsed.(*rsa.PrivateKey); ok {
				return key, nil
			}
		}
	}
	return nil, errors.New("invalid GitHub App private key")
}

func SignAppJWT(id int64, rawKey string) (string, error) {
	key, err := ParsePrivateKey(rawKey)
	if err != nil {
		return "", err
	}
	now := time.Now().Unix()
	claims, _ := json.Marshal(map[string]any{"iss": id, "iat": now - 60, "exp": now + 540})
	encode := base64.RawURLEncoding.EncodeToString
	message := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(message))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	return message + "." + encode(sig), err
}

type HTTPDoer interface {
	Do(*http.Request) (*http.Response, error)
}

func NewHTTPClient() *http.Client {
	return &http.Client{
		Timeout:       20 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

type Client struct {
	base string
	http HTTPDoer
}

func NewClient(base string, httpClient HTTPDoer) Client {
	if base == "" {
		base = "https://api.github.com"
	}
	return Client{base: base, http: httpClient}
}

type ResponseError struct{ Status int }

func (e ResponseError) Error() string {
	return fmt.Sprintf("GitHub API returned HTTP %d", e.Status)
}

func (c Client) Request(ctx context.Context, method, endpoint, token string, input, output any) error {
	var body io.Reader
	if input != nil {
		payload, err := json.Marshal(input)
		if err != nil {
			return err
		}
		body = strings.NewReader(string(payload))
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+endpoint, body)
	if err != nil {
		return errors.New("invalid GitHub request")
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if input != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return errors.New("GitHub API unavailable")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return ResponseError{res.StatusCode}
	}
	if output != nil && json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(output) != nil {
		return errors.New("invalid GitHub API response")
	}
	return nil
}

func (c Client) InstallationToken(ctx context.Context, appID int64, rawKey string, installation, repo int64) (string, error) {
	jwt, err := SignAppJWT(appID, rawKey)
	if err != nil {
		return "", err
	}
	body := map[string]any{}
	if repo != 0 {
		body["repository_ids"] = []int64{repo}
		body["permissions"] = map[string]string{"contents": "read"}
	}
	var result struct{ Token string }
	err = c.Request(ctx, "POST", fmt.Sprintf("/app/installations/%d/access_tokens", installation), jwt, body, &result)
	if err == nil && result.Token == "" {
		err = errors.New("GitHub returned an empty installation token")
	}
	return result.Token, err
}
