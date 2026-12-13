package backup

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type entry struct {
	name, body, link string
	typ              byte
}

func tarStream(t *testing.T, entries ...entry) *bytes.Buffer {
	t.Helper()
	var b bytes.Buffer
	tw := tar.NewWriter(&b)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: 0o644, Typeflag: e.typ, Linkname: e.link}
		if e.typ == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		io.WriteString(tw, e.body)
	}
	tw.Close()
	return &b
}

func sample(t *testing.T) *bytes.Buffer {
	return tarStream(t, entry{name: "./", typ: tar.TypeDir}, entry{name: "./PG_VERSION", body: "17\n"}, entry{name: "./base/1", body: strings.Repeat("x", 4096)}, entry{name: "./current", typ: tar.TypeSymlink, link: "base/1"})
}

func testManifest(id string) Manifest {
	return Manifest{Format: Format, Version: ManifestVersion, BackupID: id, WorkspaceID: "ws", CreatedAt: time.Unix(1700000000, 0).UTC(), Trigger: "manual", Adapter: "service-volume", Consistency: ConsistencyPaused,
		Target: Target{Kind: "managed_service", ResourceID: "svc", Name: "db", Engine: "postgresql", EngineVersion: "17"}, Encryption: Encryption{Mode: "none"}}
}

func TestUnsafeEntriesRejected(t *testing.T) {
	for name, e := range map[string]entry{
		"traversal":     {name: "../etc/passwd", body: "x"},
		"absolute":      {name: "/etc/passwd", body: "x"},
		"symlink out":   {name: "a/link", typ: tar.TypeSymlink, link: "../../etc"},
		"symlink abs":   {name: "link", typ: tar.TypeSymlink, link: "/etc/shadow"},
		"hardlink out":  {name: "hl", typ: tar.TypeLink, link: "../x"},
		"device":        {name: "dev", typ: tar.TypeChar},
		"nested escape": {name: "a/../../b", body: "x"},
	} {
		if _, err := Compress(io.Discard, tarStream(t, e), DefaultLimits); !errors.Is(err, ErrUnsafeArchive) {
			t.Fatalf("%s: got %v", name, err)
		}
	}
	if _, err := Compress(io.Discard, sample(t), Limits{MaxBytes: 100, MaxEntries: 100}); !errors.Is(err, ErrUnsafeArchive) {
		t.Fatalf("expansion limit not enforced: %v", err)
	}
	if _, err := Compress(io.Discard, sample(t), Limits{MaxBytes: 1 << 20, MaxEntries: 2}); !errors.Is(err, ErrUnsafeArchive) {
		t.Fatalf("entry limit not enforced: %v", err)
	}
}

func TestManifestValidation(t *testing.T) {
	m := testManifest("abc")
	if _, err := m.Marshal(); err == nil {
		t.Fatal("manifest without an archive accepted")
	}
	m.Archive = Archive{Object: ArchiveName, Format: "tar", Compression: "gzip", Digest: "sha256:" + strings.Repeat("a", 64), SizeBytes: 10}
	b, err := m.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseManifest(bytes.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		strings.Replace(string(b), `"startship-backup"`, `"other"`, 1),
		strings.Replace(string(b), `"backup_id": "abc"`, `"backup_id": "../x"`, 1),
		strings.Replace(string(b), `"format": "startship-backup",`, `"format": "startship-backup", "secret": "x",`, 1),
		strings.Replace(string(b), `"mode": "none"`, `"mode": "aes"`, 1),
	} {
		if _, err := ParseManifest(strings.NewReader(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	for _, p := range []string{"../x", "a//b", "a/./b", "a\\b"} {
		if _, err := CleanPrefix(p); err == nil {
			t.Fatalf("prefix %q accepted", p)
		}
	}
}

// flaky fails the first Put after limit bytes, like an interrupted upload.
type flaky struct {
	Store
	mu    sync.Mutex
	fails int
	limit int64
}

func (f *flaky) Put(ctx context.Context, key string, r io.Reader) (int64, error) {
	f.mu.Lock()
	fail := f.fails > 0
	if fail {
		f.fails--
	}
	f.mu.Unlock()
	if fail {
		return f.Store.Put(ctx, key, io.MultiReader(io.LimitReader(r, f.limit), errReader{}))
	}
	return f.Store.Put(ctx, key, r)
}

type errReader struct{}

type storageFaultReader struct{ err error }

func (r storageFaultReader) Read([]byte) (int, error) { return 0, r.err }

func TestLocalPutPreservesPublishedObjectOnStorageFault(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	st := Local{Dir: dir}
	const key = "fixture/manifest.json"
	if _, err := st.Put(ctx, key, strings.NewReader("previous")); err != nil {
		t.Fatal(err)
	}
	for _, fault := range []error{syscall.ENOSPC, syscall.EACCES} {
		input := io.MultiReader(strings.NewReader("partial"), storageFaultReader{fault})
		if _, err := st.Put(ctx, key, input); !errors.Is(err, fault) {
			t.Fatalf("storage fault %v: %v", fault, err)
		}
		data, err := os.ReadFile(filepath.Join(dir, key))
		if err != nil || string(data) != "previous" {
			t.Fatalf("published object corrupted: %q, %v", data, err)
		}
		names, err := os.ReadDir(filepath.Join(dir, "fixture"))
		if err != nil || len(names) != 1 {
			t.Fatalf("staging left after error: %v, %v", names, err)
		}
	}
}

func (errReader) Read([]byte) (int, error) { return 0, TransientError{errors.New("connection reset")} }

func publishSample(t *testing.T, st Store, prefix, id string) (Manifest, error) {
	m, err := Publish(context.Background(), st, prefix, testManifest(id), sample(t), DefaultLimits)
	if err == nil {
		err = Commit(context.Background(), st, prefix, m)
	}
	return m, err
}

func TestLocalPublishInterruptRetryAndRemove(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	st := &flaky{Store: Local{Dir: dir}, fails: 1, limit: 20}
	if _, err := publishSample(t, st, "startship/ws", "b1"); !IsTransient(err) {
		t.Fatalf("interrupted upload: %v", err)
	}
	ids, _ := Discover(ctx, st, "startship/ws")
	files, _ := filepath.Glob(filepath.Join(dir, "startship/ws/b1/*"))
	if len(ids) != 0 || len(files) != 0 {
		t.Fatalf("interrupted upload left %v %v", ids, files)
	}
	m, err := publishSample(t, st, "startship/ws", "b1")
	if err != nil {
		t.Fatal(err)
	}
	if m.Archive.Entries != 4 || m.Archive.UncompressedBytes != 4099 || !strings.HasPrefix(m.Archive.Digest, "sha256:") {
		t.Fatalf("manifest %+v", m.Archive)
	}
	if ids, _ = Discover(ctx, st, "startship/ws"); len(ids) != 1 || ids[0] != "b1" {
		t.Fatalf("discover %v", ids)
	}
	got, err := ReadManifest(ctx, st, "startship/ws", "b1")
	if err != nil || got.Archive.Digest != m.Archive.Digest {
		t.Fatalf("read manifest %v %+v", err, got)
	}
	if err := Verify(ctx, st, "startship/ws", got, true, DefaultLimits); err != nil {
		t.Fatal(err)
	}
	// Corrupt one byte: a quick check passes, a full check does not.
	path := filepath.Join(dir, "startship/ws/b1", ArchiveName)
	b, _ := os.ReadFile(path)
	b[len(b)/2] ^= 0xff
	os.WriteFile(path, b, 0o600)
	if err := Verify(ctx, st, "startship/ws", got, false, DefaultLimits); err != nil {
		t.Fatal(err)
	}
	if err := Verify(ctx, st, "startship/ws", got, true, DefaultLimits); err == nil {
		t.Fatal("corrupted archive verified")
	}
	if err := Remove(ctx, st, "startship/ws", "b1"); err != nil {
		t.Fatal(err)
	}
	if ids, _ = Discover(ctx, st, "startship/ws"); len(ids) != 0 {
		t.Fatalf("removed backup still listed: %v", ids)
	}
	if _, err := (Local{Dir: "relative"}).Stat(ctx, "x"); err == nil {
		t.Fatal("relative local destination accepted")
	}
}

func TestBundleVerifyAndUnpack(t *testing.T) {
	ctx, st := context.Background(), Local{Dir: t.TempDir()}
	m, err := publishSample(t, st, "", "b2")
	if err != nil {
		t.Fatal(err)
	}
	r, _ := st.Get(ctx, ArchiveKey("", "b2"))
	var bundle bytes.Buffer
	if err := WriteBundle(&bundle, m, r); err != nil {
		t.Fatal(err)
	}
	r.Close()
	path := filepath.Join(t.TempDir(), BundleName(m))
	os.WriteFile(path, bundle.Bytes(), 0o600)
	got, data, closer, err := OpenArtifact(path)
	if err != nil {
		t.Fatal(err)
	}
	out := t.TempDir()
	stats, err := Unpack(got, data, out, DefaultLimits)
	closer.Close()
	if err != nil || stats.Entries != 4 {
		t.Fatalf("unpack %v %+v", err, stats)
	}
	if b, _ := os.ReadFile(filepath.Join(out, "PG_VERSION")); string(b) != "17\n" {
		t.Fatalf("PG_VERSION %q", b)
	}
	if link, _ := os.Readlink(filepath.Join(out, "current")); link != "base/1" {
		t.Fatalf("symlink %q", link)
	}
	if _, err := Unpack(got, bytes.NewReader(nil), out, DefaultLimits); err == nil {
		t.Fatal("unpacked into a non-empty directory")
	}
	// The destination layout (a directory with both objects) is also an artifact.
	got, data, closer, err = OpenArtifact(filepath.Join(st.Dir, "b2"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyArchive(got, data, DefaultLimits); err != nil {
		t.Fatal(err)
	}
	closer.Close()
	tampered := testManifest("b2")
	tampered.Archive = m.Archive
	tampered.Archive.UncompressedBytes = 10
	r, _ = st.Get(ctx, ArchiveKey("", "b2"))
	defer r.Close()
	if _, err := VerifyArchive(tampered, r, DefaultLimits); err == nil {
		t.Fatal("archive expanding beyond its manifest verified")
	}
}

// fakeS3 implements the object calls minio-go makes for small objects.
type fakeS3 struct {
	mu      sync.Mutex
	objects map[string][]byte
	parts   map[string]map[int][]byte
}

func (f *fakeS3) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKID/") {
		w.WriteHeader(403)
		io.WriteString(w, `<Error><Code>AccessDenied</Code></Error>`)
		return
	}
	bucket, key, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if bucket != "backups" {
		w.WriteHeader(404)
		io.WriteString(w, `<Error><Code>NoSuchBucket</Code></Error>`)
		return
	}
	q := r.URL.Query()
	switch {
	case r.Method == "GET" && key == "" && q.Has("uploads"):
		io.WriteString(w, `<ListMultipartUploadsResult></ListMultipartUploadsResult>`)
	case r.Method == "GET" && key == "":
		type content struct{ Key string }
		res := struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []content
		}{}
		keys := []string{}
		for k := range f.objects {
			if strings.HasPrefix(k, q.Get("prefix")) {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			res.Contents = append(res.Contents, content{k})
		}
		xml.NewEncoder(w).Encode(res)
	case r.Method == "POST" && q.Has("uploads"):
		if f.parts == nil {
			f.parts = map[string]map[int][]byte{}
		}
		f.parts[key] = map[int][]byte{}
		io.WriteString(w, `<InitiateMultipartUploadResult><Bucket>backups</Bucket><Key>`+key+`</Key><UploadId>`+key+`</UploadId></InitiateMultipartUploadResult>`)
	case r.Method == "PUT" && q.Has("uploadId"):
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING") {
			b = decodeChunked(b)
		}
		n, _ := strconv.Atoi(q.Get("partNumber"))
		f.parts[q.Get("uploadId")][n] = b
		w.Header().Set("ETag", `"part"`)
	case r.Method == "POST" && q.Has("uploadId"):
		parts := f.parts[q.Get("uploadId")]
		var all []byte
		for i := 1; i <= len(parts); i++ {
			all = append(all, parts[i]...)
		}
		f.objects[key] = all
		delete(f.parts, q.Get("uploadId"))
		io.WriteString(w, `<CompleteMultipartUploadResult><Bucket>backups</Bucket><Key>`+key+`</Key><ETag>"etag"</ETag></CompleteMultipartUploadResult>`)
	case r.Method == "PUT":
		b, _ := io.ReadAll(r.Body)
		if strings.Contains(r.Header.Get("X-Amz-Content-Sha256"), "STREAMING") {
			b = decodeChunked(b)
		}
		f.objects[key] = b
		w.Header().Set("ETag", `"etag"`)
	case r.Method == "HEAD" || r.Method == "GET":
		b, ok := f.objects[key]
		if !ok {
			w.WriteHeader(404)
			if r.Method == "GET" {
				io.WriteString(w, `<Error><Code>NoSuchKey</Code></Error>`)
			}
			return
		}
		w.Header().Set("Content-Length", itoa(len(b)))
		w.Header().Set("Last-Modified", time.Now().UTC().Format(http.TimeFormat))
		w.Header().Set("ETag", `"etag"`)
		if r.Method == "GET" {
			w.Write(b)
		}
	case r.Method == "DELETE":
		delete(f.objects, key)
		w.WriteHeader(204)
	default:
		w.WriteHeader(501)
	}
}

func itoa(n int) string { return strconv.Itoa(n) }

// decodeChunked strips aws-chunked signature framing.
func decodeChunked(b []byte) []byte {
	var out []byte
	for len(b) > 0 {
		line, rest, ok := bytes.Cut(b, []byte("\r\n"))
		if !ok {
			break
		}
		sizeHex, _, _ := strings.Cut(string(line), ";")
		var n int
		for _, c := range sizeHex {
			n *= 16
			switch {
			case c >= '0' && c <= '9':
				n += int(c - '0')
			case c >= 'a' && c <= 'f':
				n += int(c-'a') + 10
			}
		}
		if n == 0 {
			break
		}
		out = append(out, rest[:n]...)
		b = rest[n+2:]
	}
	return out
}

func TestS3Store(t *testing.T) {
	fake := &fakeS3{objects: map[string][]byte{}}
	srv := httptest.NewServer(fake)
	defer srv.Close()
	cfg := S3Config{Endpoint: srv.URL, Region: "us-east-1", Bucket: "backups", Prefix: "/team/", PathStyle: true}
	if _, err := NewS3(cfg, S3Credentials{"AKID", "secret"}, EndpointPolicy{}); err == nil {
		t.Fatal("plain-HTTP loopback endpoint accepted without the platform opt-in")
	}
	for _, endpoint := range []string{"https://10.0.0.5", "https://localhost:9000", "https://user:pw@s3.example.com", "https://s3.example.com/path"} {
		c := cfg
		c.Endpoint = endpoint
		if _, err := c.Normalize(EndpointPolicy{}); err == nil {
			t.Fatalf("endpoint %s accepted", endpoint)
		}
	}
	st, err := NewS3(cfg, S3Credentials{"AKID", "secret"}, EndpointPolicy{AllowPrivate: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	m, err := publishSample(t, st, "team", "b3")
	if err != nil {
		t.Fatal(err)
	}
	if ids, err := Discover(ctx, st, "team"); err != nil || len(ids) != 1 {
		t.Fatalf("discover %v %v", ids, err)
	}
	if err := Verify(ctx, st, "team", m, true, DefaultLimits); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Stat(ctx, "team/missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing object: %v", err)
	}
	if err := Remove(ctx, st, "team", "b3"); err != nil || len(fake.objects) != 0 {
		t.Fatalf("remove %v %v", err, fake.objects)
	}
	bad, _ := NewS3(cfg, S3Credentials{"OTHER", "secret"}, EndpointPolicy{AllowPrivate: true})
	if _, err := bad.Stat(ctx, "team/x"); err == nil || IsTransient(err) {
		t.Fatalf("denied credentials: %v", err)
	}
}
