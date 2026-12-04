package backup

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// S3Config is the non-secret part of an S3-compatible destination.
type S3Config struct {
	Endpoint  string `json:"endpoint"`
	Region    string `json:"region,omitempty"`
	Bucket    string `json:"bucket"`
	Prefix    string `json:"prefix,omitempty"`
	PathStyle bool   `json:"path_style,omitempty"`
	// IAM uses the host's workload identity instead of static credentials.
	IAM bool `json:"iam,omitempty"`
}

type S3Credentials struct {
	AccessKeyID     string `json:"access_key_id"`
	SecretAccessKey string `json:"secret_access_key"`
}

var (
	bucketPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)
	regionPattern = regexp.MustCompile(`^[a-z0-9-]{0,32}$`)
)

// EndpointPolicy controls which S3 endpoints a destination may reach.
type EndpointPolicy struct {
	// AllowPrivate permits loopback, private and plain-HTTP endpoints, for
	// operators who host object storage on their own network.
	AllowPrivate bool
}

// Normalize validates an S3 configuration and returns its endpoint URL.
func (c *S3Config) Normalize(policy EndpointPolicy) (*url.URL, error) {
	raw := strings.TrimSpace(c.Endpoint)
	if raw == "" {
		return nil, errors.New("endpoint is required")
	}
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("endpoint must be a host, optionally with https:// and a port")
	}
	if u.Scheme != "https" && !(u.Scheme == "http" && policy.AllowPrivate) {
		return nil, errors.New("endpoint must use https")
	}
	if !policy.AllowPrivate {
		if ip, err := netip.ParseAddr(u.Hostname()); err == nil && !publicIP(ip) {
			return nil, errors.New("private and loopback endpoints are disabled on this platform")
		}
		if h := strings.ToLower(u.Hostname()); h == "localhost" || strings.HasSuffix(h, ".localhost") {
			return nil, errors.New("private and loopback endpoints are disabled on this platform")
		}
	}
	if !bucketPattern.MatchString(c.Bucket) || strings.Contains(c.Bucket, "..") {
		return nil, errors.New("invalid bucket name")
	}
	if !regionPattern.MatchString(c.Region) {
		return nil, errors.New("invalid region")
	}
	if c.Prefix, err = CleanPrefix(c.Prefix); err != nil {
		return nil, err
	}
	c.Endpoint = u.Scheme + "://" + u.Host
	return u, nil
}

var reservedNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"),
	netip.MustParsePrefix("64:ff9b:1::/48"),
	netip.MustParsePrefix("2002::/16"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() {
		return false
	}
	for _, p := range reservedNetworks {
		if p.Contains(ip) {
			return false
		}
	}
	return true
}

// transport refuses non-public addresses at dial time, so DNS cannot be
// used to reach the host network, and always verifies TLS certificates.
func transport(policy EndpointPolicy) *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
			if err != nil {
				return nil, err
			}
			for _, ip := range ips {
				if !policy.AllowPrivate && !publicIP(ip) {
					continue
				}
				conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.Unmap().String(), port))
				if err == nil {
					return conn, nil
				}
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
			}
			return nil, errors.New("destination endpoint is not reachable from this platform")
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: time.Second,
		IdleConnTimeout:       90 * time.Second,
		MaxIdleConnsPerHost:   4,
	}
}

type S3 struct {
	client *minio.Client
	bucket string
}

const s3PartSize = 16 << 20

func NewS3(cfg S3Config, creds S3Credentials, policy EndpointPolicy) (*S3, error) {
	u, err := cfg.Normalize(policy)
	if err != nil {
		return nil, err
	}
	var provider *credentials.Credentials
	switch {
	case cfg.IAM:
		provider = credentials.NewIAM("")
	case creds.AccessKeyID != "" && creds.SecretAccessKey != "":
		provider = credentials.NewStaticV4(creds.AccessKeyID, creds.SecretAccessKey, "")
	default:
		return nil, errors.New("access key and secret are required")
	}
	lookup := minio.BucketLookupAuto
	if cfg.PathStyle {
		lookup = minio.BucketLookupPath
	}
	client, err := minio.New(u.Host, &minio.Options{Creds: provider, Secure: u.Scheme == "https", Region: cfg.Region, BucketLookup: lookup, Transport: transport(policy), MaxRetries: 1})
	if err != nil {
		return nil, err
	}
	return &S3{client: client, bucket: cfg.Bucket}, nil
}

func s3Error(err error) error {
	if err == nil {
		return nil
	}
	resp := minio.ToErrorResponse(err)
	switch {
	case resp.Code == "NoSuchKey" || resp.StatusCode == http.StatusNotFound && resp.Code != "NoSuchBucket":
		return ErrNotFound
	case resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 || resp.Code == "SlowDown" || resp.Code == "RequestTimeout":
		return TransientError{fmt.Errorf("object storage unavailable: %s", resp.Code)}
	case resp.StatusCode == http.StatusForbidden || resp.Code == "AccessDenied" || resp.Code == "InvalidAccessKeyId" || resp.Code == "SignatureDoesNotMatch":
		return errors.New("object storage denied access; check the credentials and bucket permissions")
	case resp.Code == "NoSuchBucket":
		return errors.New("bucket does not exist")
	case resp.Code != "":
		return fmt.Errorf("object storage error: %s", resp.Code)
	}
	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) {
		return TransientError{errors.New("object storage connection failed")}
	}
	return err
}

func (s *S3) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	if err := validKey(key); err != nil {
		return 0, err
	}
	info, err := s.client.PutObject(ctx, s.bucket, key, r, -1, minio.PutObjectOptions{PartSize: s3PartSize, ContentType: "application/octet-stream", DisableContentSha256: false})
	return info.Size, s3Error(err)
}

func (s *S3) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	if err := validKey(key); err != nil {
		return nil, err
	}
	obj, err := s.client.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, s3Error(err)
	}
	if _, err := obj.Stat(); err != nil {
		obj.Close()
		return nil, s3Error(err)
	}
	return obj, nil
}

func (s *S3) Stat(ctx context.Context, key string) (int64, error) {
	if err := validKey(key); err != nil {
		return 0, err
	}
	info, err := s.client.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	return info.Size, s3Error(err)
}

func (s *S3) Delete(ctx context.Context, key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	err := s3Error(s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}

func (s *S3) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix != "" {
		prefix += "/"
	}
	out := []string{}
	for obj := range s.client.ListObjects(ctx, s.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if obj.Err != nil {
			return nil, s3Error(obj.Err)
		}
		out = append(out, obj.Key)
	}
	return out, nil
}

func (s *S3) Abort(ctx context.Context, key string) error {
	if err := validKey(key); err != nil {
		return err
	}
	err := s3Error(s.client.RemoveIncompleteUpload(ctx, s.bucket, key))
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	return err
}
