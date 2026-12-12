package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRuntimeLogTail(t *testing.T) {
	tail := new(runtimeLogTail)
	for _, chunk := range []string{strings.Repeat("a", runtimeLogSnapshotBytes/2), strings.Repeat("b", runtimeLogSnapshotBytes/2)} {
		if n, err := tail.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
	}
	if tail.truncated || len(tail.text()) != runtimeLogSnapshotBytes || tail.text()[0] != 'a' {
		t.Fatal("a full buffer must not be reported as truncated")
	}
	tail.Write([]byte("end"))
	if got := tail.text(); !tail.truncated || got != strings.Repeat("a", runtimeLogSnapshotBytes/2-3)+strings.Repeat("b", runtimeLogSnapshotBytes/2)+"end" {
		t.Fatal("tail does not preserve the newest bytes in order")
	}
	tail.Write([]byte("oldé" + strings.Repeat("z", runtimeLogSnapshotBytes-1)))
	if got := boundRuntimeLogText(tail.text()); !utf8.ValidString(got) || got != strings.Repeat("z", runtimeLogSnapshotBytes-1) {
		t.Fatal("tail split a UTF-8 character or dropped newer output")
	}
}

func TestContainerLogTextBoundsCombinedOutput(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf 'discard me'\nhead -c 524288 /dev/zero | tr '\\000' x\nprintf 'latest stderr' >&2\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	a := testServer(t)
	for _, r := range []Record{
		{ID: "runtime", Kind: "releases", Container: "runtime", ReleaseID: "protected"},
		{ID: "plain", Kind: "releases", Container: "plain"},
		{ID: "protected", Kind: "releases", EnvironmentSecrets: map[string]string{"TOKEN": "fixture"}},
	} {
		if err := a.store.Save(r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := a.containerLogText(context.Background(), Record{Active: "plain"})
	if err != nil || len(got) != runtimeLogSnapshotBytes || strings.Contains(got, "discard me") || !strings.HasSuffix(got, "latest stderr") {
		t.Fatalf("unexpected combined tail: len=%d, err=%v", len(got), err)
	}
	got, err = a.containerLogText(context.Background(), Record{Active: "runtime"})
	if err != nil || got != "Logs are unavailable because truncated runtime output cannot be safely redacted." {
		t.Fatalf("unexpected protected tail: len=%d, err=%v", len(got), err)
	}
}
