package server

import (
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sammwyy/startship/internal/server/deployment"
)

func TestNoisyDeploymentLogsAreBatchedAndBounded(t *testing.T) {
	a := testServer(t)
	for _, r := range []Record{{ID: "child", Kind: "deployments"}, {ID: "parent", Kind: "releases", Log: "header"}} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	chunk := strings.Repeat("界", 341)
	count := 0
	a.store.OnChange = func(r Record, _ bool) {
		count++
		if len(r.Log) > deployment.LogLimit || !utf8.ValidString(r.Log) {
			t.Errorf("invalid retained tail: length=%d", len(r.Log))
		}
	}
	l := a.newDeploymentLog("child", "parent", "")
	l.SetRedactions(map[string]string{"secret": "hide-me"})
	for range 1000 {
		if _, err := l.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := l.Write([]byte("hide-me")); err != nil {
		t.Fatal(err)
	}
	if err := l.Flush(); err != nil {
		t.Fatal(err)
	}
	if count >= 100 {
		t.Fatalf("expected batched writes, got %d record updates for 1001 chunks", count)
	}
	for _, id := range []string{"child", "parent"} {
		want := strings.Repeat(chunk, 1000) + "[REDACTED]"
		if id == "parent" {
			want = "header" + want
		}
		r, err := a.store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.LogStart <= 0 || r.LogStart+len(r.Log) != len(want) || r.Log != want[r.LogStart:] {
			t.Fatalf("%s: invalid retained tail (start=%d, length=%d, total=%d)", id, r.LogStart, len(r.Log), len(want))
		}
	}
}

func BenchmarkDeploymentLogWriteVolume(b *testing.B) {
	s, err := openStore(filepath.Join(b.TempDir(), "bench.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer s.DB.Close()
	a := &Server{store: s}
	if err := s.Save(Record{ID: "release", Kind: "releases"}); err != nil {
		b.Fatal(err)
	}
	var writes, bytes int64
	s.OnChange = func(r Record, _ bool) {
		writes++
		bytes += int64(len(r.Log))
	}
	chunk := []byte(strings.Repeat("x", 1024))
	const chunks = 512
	b.SetBytes(int64(len(chunk) * chunks))
	for b.Loop() {
		l := a.newDeploymentLog("release", "", "")
		for range chunks {
			if _, err := l.Write(chunk); err != nil {
				b.Fatal(err)
			}
		}
		if err := l.Flush(); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(writes)/float64(b.N), "record-writes/op")
	b.ReportMetric(float64(bytes)/float64(b.N), "log-B-written/op")
}
