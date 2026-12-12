package server

import (
	"strings"
	"unicode/utf8"
)

const runtimeLogSnapshotBytes = 256 << 10

type runtimeLogTail struct {
	buf       [runtimeLogSnapshotBytes]byte
	next      int
	full      bool
	truncated bool
}

func (t *runtimeLogTail) Write(p []byte) (int, error) {
	n := len(p)
	if n > len(t.buf)-t.next || (t.full && n > 0) {
		t.truncated = true
	}
	if n >= len(t.buf) {
		copy(t.buf[:], p[n-len(t.buf):])
		t.next, t.full = 0, true
		return n, nil
	}
	copied := copy(t.buf[t.next:], p)
	t.next += copied
	if t.next == len(t.buf) {
		t.full = true
		t.next = copy(t.buf[:], p[copied:])
	}
	return n, nil
}

func (t *runtimeLogTail) text() string {
	if !t.full {
		return string(t.buf[:t.next])
	}
	return string(t.buf[t.next:]) + string(t.buf[:t.next])
}

func boundRuntimeLogText(text string) string {
	text = strings.ToValidUTF8(text, "\uFFFD")
	if len(text) <= runtimeLogSnapshotBytes {
		return text
	}
	start := len(text) - runtimeLogSnapshotBytes
	for !utf8.RuneStart(text[start]) {
		start++
	}
	return text[start:]
}
