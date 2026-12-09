package router

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
	"time"
)

const ReplayResponseLimit = 64 << 10

type replayMark struct{ of, id string }

type replayKey struct{}

func replayMarkOf(ctx context.Context) *replayMark {
	mark, _ := ctx.Value(replayKey{}).(*replayMark)
	return mark
}

func replayOf(ctx context.Context) string {
	if mark := replayMarkOf(ctx); mark != nil {
		return mark.of
	}
	return ""
}

type ReplayResult struct {
	Status     int              `json:"status"`
	DurationMS float64          `json:"duration_ms"`
	Headers    []CapturedHeader `json:"headers"`
	Body       *CapturedBody    `json:"body,omitempty"`
	RequestID  string           `json:"request_id,omitempty"`
}

var ErrNotReplayable = errors.New("request cannot be replayed")

// replaySkipped are headers the transport derives itself or the proxy adds.
func replaySkipped(name string) bool {
	switch strings.ToLower(name) {
	case "host", "content-length", "connection", "transfer-encoding", "upgrade", "te", "trailer",
		"keep-alive", "proxy-connection", "accept-encoding", "x-forwarded-for", "x-forwarded-host", "x-forwarded-proto", "forwarded":
		return true
	}
	return false
}

// ReplayBlocker explains why an entry cannot be replayed, or returns "".
func ReplayBlocker(e *CapturedRequest) string {
	switch {
	case e.Upgrade:
		return "WebSocket and upgraded connections cannot be replayed."
	case e.RequestSize > 0 && e.RequestBody == nil:
		return "The request had a body, but body capture was off."
	case e.RequestBody != nil && e.RequestBody.Truncated:
		return "The request body was larger than the capture limit."
	}
	return ""
}

func requestBody(e *CapturedRequest) ([]byte, error) {
	if e.RequestBody == nil {
		return nil, nil
	}
	if e.RequestBody.Encoding == "base64" {
		return base64.StdEncoding.DecodeString(e.RequestBody.Data)
	}
	return []byte(e.RequestBody.Data), nil
}

func requestURL(e *CapturedRequest) string {
	u := e.Scheme + "://" + e.Host + e.Path
	if e.Query != "" {
		u += "?" + e.Query
	}
	return u
}

// Replay sends a captured request through the router again, from loopback,
// without the credentials redaction removed. Its response is bounded.
func (a *Router) Replay(ctx context.Context, e *CapturedRequest) (ReplayResult, error) {
	if reason := ReplayBlocker(e); reason != "" {
		return ReplayResult{}, errors.Join(ErrNotReplayable, errors.New(reason))
	}
	body, err := requestBody(e)
	if err != nil {
		return ReplayResult{}, err
	}
	mark := &replayMark{of: e.ID}
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, replayKey{}, mark), 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, e.Method, requestURL(e), bytes.NewReader(body))
	if err != nil {
		return ReplayResult{}, err
	}
	if len(body) == 0 {
		req.Body = http.NoBody
	}
	req.Host, req.RemoteAddr = e.Host, "127.0.0.1:0"
	if e.Scheme == "https" {
		req.TLS = &tls.ConnectionState{HandshakeComplete: true, ServerName: e.Host}
	}
	for _, h := range e.RequestHeaders {
		if !h.Redacted && !replaySkipped(h.Name) {
			req.Header.Add(h.Name, h.Value)
		}
	}
	rec := &replayRecorder{header: http.Header{}}
	started := time.Now()
	a.ServeHTTP(rec, req)
	if rec.status == 0 {
		rec.status = http.StatusOK
	}
	result := ReplayResult{Status: rec.status, DurationMS: float64(time.Since(started).Microseconds()) / 1000, RequestID: mark.id}
	result.Headers, _ = CaptureHeaders(rec.header)
	if rec.size > 0 {
		result.Body = encodeBody(rec.body.Bytes(), rec.size, rec.header.Get("Content-Type"))
		if result.Body.Truncated {
			result.Body.Redacted = false
		}
	}
	return result, nil
}

type replayRecorder struct {
	header http.Header
	status int
	body   bytes.Buffer
	size   int64
}

func (r *replayRecorder) Header() http.Header { return r.header }
func (r *replayRecorder) WriteHeader(status int) {
	if r.status == 0 && (status < 100 || status > 199) {
		r.status = status
	}
}
func (r *replayRecorder) Write(b []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	r.size += int64(len(b))
	if room := ReplayResponseLimit - r.body.Len(); room > 0 {
		r.body.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}
func (r *replayRecorder) Flush() {}

// Curl renders an entry as a shell-safe curl command. Redacted values stay
// as placeholders so the command never carries captured credentials.
func Curl(e *CapturedRequest) string {
	var b strings.Builder
	b.WriteString("curl")
	body, _ := requestBody(e)
	if e.Method != http.MethodGet || len(body) > 0 {
		b.WriteString(" -X " + e.Method)
	}
	b.WriteString(" " + shellQuote(requestURL(e)))
	for _, h := range e.RequestHeaders {
		if !replaySkipped(h.Name) {
			b.WriteString(" \\\n  -H " + shellQuote(h.Name+": "+h.Value))
		}
	}
	switch {
	case e.RequestBody != nil && e.RequestBody.Encoding == "base64":
		b.WriteString(" \\\n  --data-binary @body.bin")
	case len(body) > 0:
		b.WriteString(" \\\n  --data-raw " + shellQuote(string(body)))
	}
	return b.String()
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
