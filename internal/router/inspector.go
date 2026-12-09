package router

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// Request inspection keeps a bounded, redacted, in-memory ring of recent
// routed requests per project environment. Nothing is persisted: entries are
// lost on restart and capture is off until an operator enables it.
const (
	InspectorCapacity    = 200
	InspectorBodyLimit   = 8 << 10
	inspectorHeaderLimit = 8 << 10
	inspectorValueLimit  = 2 << 10
	inspectorURLLimit    = 2 << 10
	redacted             = "[redacted]"
)

type InspectorSettings struct {
	Enabled       bool `json:"enabled"`
	CaptureBodies bool `json:"capture_bodies"`
}

type CapturedHeader struct {
	Name     string `json:"name"`
	Value    string `json:"value"`
	Redacted bool   `json:"redacted,omitempty"`
}

type CapturedBody struct {
	Encoding  string `json:"encoding"`
	Data      string `json:"data"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated,omitempty"`
	Redacted  bool   `json:"redacted,omitempty"`
}

type RequestSummary struct {
	ID            string    `json:"id"`
	Seq           uint64    `json:"seq"`
	At            time.Time `json:"at"`
	ProjectID     string    `json:"project_id"`
	EnvironmentID string    `json:"environment_id"`
	Method        string    `json:"method"`
	Scheme        string    `json:"scheme"`
	Host          string    `json:"host"`
	Path          string    `json:"path"`
	Query         string    `json:"query,omitempty"`
	Status        int       `json:"status"`
	DurationMS    float64   `json:"duration_ms"`
	RequestSize   int64     `json:"request_size"`
	ResponseSize  int64     `json:"response_size"`
	ClientIP      string    `json:"client_ip,omitempty"`
	ReplayOf      string    `json:"replay_of,omitempty"`
	Upgrade       bool      `json:"upgrade,omitempty"`
}

type CapturedRequest struct {
	RequestSummary
	Proto           string           `json:"proto"`
	RequestHeaders  []CapturedHeader `json:"request_headers"`
	ResponseHeaders []CapturedHeader `json:"response_headers"`
	RequestBody     *CapturedBody    `json:"request_body,omitempty"`
	ResponseBody    *CapturedBody    `json:"response_body,omitempty"`
	HeadersTrimmed  bool             `json:"headers_trimmed,omitempty"`
}

// InspectorView is a consistent copy of one environment's ring, oldest first.
type InspectorView struct {
	InspectorSettings
	Generation uint64             `json:"generation"`
	Capacity   int                `json:"capacity"`
	BodyLimit  int                `json:"body_limit"`
	Requests   []*CapturedRequest `json:"-"`
}

type inspectorRing struct {
	settings   InspectorSettings
	generation uint64
	entries    []*CapturedRequest
	next       int
}

type Inspector struct {
	mu     sync.RWMutex
	rings  map[string]*inspectorRing
	seq    atomic.Uint64
	notify func(projectID, environmentID string)
}

func inspectorKey(project, environment string) string { return project + "\x00" + environment }

func newInspector(notify func(string, string)) *Inspector {
	return &Inspector{rings: map[string]*inspectorRing{}, notify: notify}
}

func (i *Inspector) Settings(project, environment string) InspectorSettings {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if ring := i.rings[inspectorKey(project, environment)]; ring != nil {
		return ring.settings
	}
	return InspectorSettings{}
}

// Configure changes capture for one environment; disabling keeps captured
// entries readable until they are cleared.
func (i *Inspector) Configure(project, environment string, settings InspectorSettings) {
	i.mu.Lock()
	key := inspectorKey(project, environment)
	ring := i.rings[key]
	if ring == nil {
		if !settings.Enabled {
			i.mu.Unlock()
			return
		}
		ring = &inspectorRing{generation: i.seq.Add(1)}
		i.rings[key] = ring
	}
	ring.settings = settings
	i.mu.Unlock()
	i.changed(project, environment)
}

func (i *Inspector) Clear(project, environment string) {
	i.mu.Lock()
	key := inspectorKey(project, environment)
	ring := i.rings[key]
	if ring == nil {
		i.mu.Unlock()
		return
	}
	if ring.settings.Enabled {
		ring.entries, ring.next, ring.generation = nil, 0, i.seq.Add(1)
	} else {
		delete(i.rings, key)
	}
	i.mu.Unlock()
	i.changed(project, environment)
}

func (i *Inspector) View(project, environment string) InspectorView {
	i.mu.RLock()
	defer i.mu.RUnlock()
	view := InspectorView{Capacity: InspectorCapacity, BodyLimit: InspectorBodyLimit}
	ring := i.rings[inspectorKey(project, environment)]
	if ring == nil {
		return view
	}
	view.InspectorSettings, view.Generation = ring.settings, ring.generation
	if len(ring.entries) < InspectorCapacity {
		view.Requests = append(view.Requests, ring.entries...)
	} else {
		view.Requests = append(append(view.Requests, ring.entries[ring.next:]...), ring.entries[:ring.next]...)
	}
	return view
}

func (i *Inspector) Get(project, environment, id string) (*CapturedRequest, bool) {
	i.mu.RLock()
	defer i.mu.RUnlock()
	if ring := i.rings[inspectorKey(project, environment)]; ring != nil {
		for _, entry := range ring.entries {
			if entry.ID == id {
				return entry, true
			}
		}
	}
	return nil, false
}

func (i *Inspector) add(entry *CapturedRequest) {
	i.mu.Lock()
	ring := i.rings[inspectorKey(entry.ProjectID, entry.EnvironmentID)]
	if ring == nil || !ring.settings.Enabled {
		i.mu.Unlock()
		return
	}
	entry.Seq = i.seq.Add(1)
	entry.ID = strconv.FormatUint(entry.Seq, 36) + "-" + strconv.FormatInt(entry.At.UnixMilli()%1e6, 36)
	if len(ring.entries) < InspectorCapacity {
		ring.entries = append(ring.entries, entry)
	} else {
		ring.entries[ring.next] = entry
		ring.next = (ring.next + 1) % InspectorCapacity
	}
	i.mu.Unlock()
	i.changed(entry.ProjectID, entry.EnvironmentID)
}

func (i *Inspector) changed(project, environment string) {
	if i.notify != nil {
		i.notify(project, environment)
	}
}

// capture is the per-request recorder started by ServeHTTP.
type capture struct {
	entry       *CapturedRequest
	requestBody *boundedBody
	contentType string
	bodies      bool
	ctx         context.Context
}

func (a *Router) startCapture(r *http.Request, project, environment string) *capture {
	settings := a.inspector.Settings(project, environment)
	if !settings.Enabled {
		return nil
	}
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	ip := r.RemoteAddr
	if host, _, err := net.SplitHostPort(ip); err == nil {
		ip = host
	}
	entry := &CapturedRequest{
		RequestSummary: RequestSummary{
			At: time.Now().UTC(), ProjectID: project, EnvironmentID: environment, Method: r.Method,
			Scheme: scheme, Host: r.Host, Path: clip(r.URL.EscapedPath(), inspectorURLLimit),
			Query: clip(RedactQuery(r.URL.RawQuery), inspectorURLLimit), ClientIP: ip,
			ReplayOf: replayOf(r.Context()), Upgrade: r.Header.Get("Upgrade") != "",
			RequestSize: max(r.ContentLength, 0),
		},
		Proto: r.Proto,
	}
	entry.RequestHeaders, entry.HeadersTrimmed = CaptureHeaders(r.Header)
	c := &capture{entry: entry, contentType: r.Header.Get("Content-Type"), bodies: settings.CaptureBodies, ctx: r.Context()}
	if settings.CaptureBodies && r.Body != nil && r.Body != http.NoBody {
		c.requestBody = &boundedBody{ReadCloser: r.Body}
		r.Body = c.requestBody
	}
	return c
}

func (a *Router) finishCapture(c *capture, w *responseWriter, started time.Time) {
	e := c.entry
	e.Status, e.DurationMS = w.statusCode(), float64(time.Since(started).Microseconds())/1000
	var trimmed bool
	e.ResponseHeaders, trimmed = CaptureHeaders(w.Header())
	e.HeadersTrimmed = e.HeadersTrimmed || trimmed
	e.ResponseSize = w.written
	if w.hijacked {
		e.Upgrade = true
	}
	if c.requestBody != nil {
		if c.requestBody.size > e.RequestSize {
			e.RequestSize = c.requestBody.size
		}
		e.RequestBody = encodeBody(c.requestBody.buf.Bytes(), e.RequestSize, c.contentType)
	}
	if w.body != nil {
		e.ResponseBody = encodeBody(w.body.Bytes(), w.written, w.Header().Get("Content-Type"))
	}
	a.inspector.add(e)
	if mark := replayMarkOf(c.ctx); mark != nil {
		mark.id = e.ID
	}
}

type boundedBody struct {
	io.ReadCloser
	buf  bytes.Buffer
	size int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	b.size += int64(n)
	if room := InspectorBodyLimit - b.buf.Len(); room > 0 && n > 0 {
		b.buf.Write(p[:min(n, room)])
	}
	return n, err
}

func encodeBody(data []byte, size int64, contentType string) *CapturedBody {
	if size == 0 && len(data) == 0 {
		return nil
	}
	body := &CapturedBody{Size: max(size, int64(len(data))), Truncated: int64(len(data)) < size}
	if !body.Truncated {
		if redactedBody, ok := redactBody(data, contentType); ok {
			data, body.Redacted = redactedBody, true
		}
	}
	if utf8.Valid(data) {
		body.Encoding, body.Data = "text", string(data)
	} else {
		body.Encoding, body.Data = "base64", base64.StdEncoding.EncodeToString(data)
	}
	return body
}

var sensitiveHeaderNames = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true,
	"x-api-key": true, "api-key": true, "apikey": true, "x-auth-token": true, "x-csrf-token": true,
	"x-xsrf-token": true, "x-amz-security-token": true, "x-hub-signature": true,
	"x-hub-signature-256": true, "x-startship-bypass": true, "x-vercel-protection-bypass": true,
}

var sensitiveFragments = []string{"token", "secret", "password", "passwd", "apikey", "api-key", "api_key", "signature", "session", "credential", "private", "auth"}

var sensitiveKeys = map[string]bool{"key": true, "sig": true, "code": true, "jwt": true, "otp": true, "pin": true}

// SensitiveName reports whether a header, query parameter or body field name
// looks like it carries a credential.
func SensitiveName(name string) bool {
	name = strings.ToLower(strings.TrimSpace(name))
	if sensitiveHeaderNames[name] || sensitiveKeys[name] {
		return true
	}
	for _, fragment := range sensitiveFragments {
		if strings.Contains(name, fragment) {
			return true
		}
	}
	return false
}

// CaptureHeaders copies headers in a stable order, redacting credentials and
// bounding the total size. Cookie names stay visible; their values do not.
func CaptureHeaders(h http.Header) ([]CapturedHeader, bool) {
	names := make([]string, 0, len(h))
	for name := range h {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []CapturedHeader
	total, trimmed := 0, false
	for _, name := range names {
		for _, value := range h[name] {
			header := CapturedHeader{Name: name, Value: clip(value, inspectorValueLimit)}
			switch lower := strings.ToLower(name); {
			case lower == "cookie":
				header.Value, header.Redacted = redactCookies(value, ";"), true
			case lower == "set-cookie":
				cookie, _, _ := strings.Cut(value, ";")
				header.Value, header.Redacted = redactCookies(cookie, ";"), true
			case SensitiveName(name):
				header.Value, header.Redacted = redacted, true
			}
			if total += len(header.Name) + len(header.Value); total > inspectorHeaderLimit {
				trimmed = true
				continue
			}
			out = append(out, header)
		}
	}
	return out, trimmed
}

func redactCookies(value, separator string) string {
	parts := strings.Split(value, separator)
	for i, part := range parts {
		name, _, _ := strings.Cut(strings.TrimSpace(part), "=")
		parts[i] = name + "=" + redacted
	}
	return strings.Join(parts, separator+" ")
}

// RedactQuery hides the values of credential-like parameters while keeping
// parameter order and every other byte of the query intact.
func RedactQuery(raw string) string {
	if raw == "" {
		return ""
	}
	parts := strings.Split(raw, "&")
	for i, part := range parts {
		key, _, hasValue := strings.Cut(part, "=")
		name, err := url.QueryUnescape(key)
		if err != nil {
			name = key
		}
		if hasValue && SensitiveName(name) {
			parts[i] = key + "=" + url.QueryEscape(redacted)
		}
	}
	return strings.Join(parts, "&")
}

func redactBody(data []byte, contentType string) ([]byte, bool) {
	media := strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0]))
	switch {
	case media == "application/x-www-form-urlencoded":
		out := RedactQuery(string(data))
		return []byte(out), out != string(data)
	case media == "application/json" || strings.HasSuffix(media, "+json"):
		var v any
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		if decoder.Decode(&v) != nil || !redactJSON(v) {
			return nil, false
		}
		out, err := json.Marshal(v)
		return out, err == nil
	}
	return nil, false
}

func redactJSON(v any) bool {
	changed := false
	switch t := v.(type) {
	case map[string]any:
		for key, value := range t {
			if _, nested := value.(map[string]any); !nested && SensitiveName(key) {
				if _, list := value.([]any); !list {
					t[key], changed = redacted, true
					continue
				}
			}
			changed = redactJSON(value) || changed
		}
	case []any:
		for _, value := range t {
			changed = redactJSON(value) || changed
		}
	}
	return changed
}

func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	for limit > 0 && !utf8.RuneStart(s[limit]) {
		limit--
	}
	return s[:limit] + "…"
}
