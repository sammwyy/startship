package deployment

import (
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"
)

func TestLogWriterBatchesAndRedactsBeforeAppend(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		batches := make(chan string, 2)
		l := NewLogWriter("", func(text string) error {
			batches <- text
			return nil
		})
		l.SetSecret("token")
		l.AddRedactions(map[string]string{"key": "secret"})
		for _, input := range []string{"token ", "secret\xff"} {
			if n, err := l.Write([]byte(input)); n != len(input) || err != nil {
				t.Fatalf("write returned %d, %v", n, err)
			}
		}
		synctest.Wait()
		select {
		case batch := <-batches:
			t.Fatalf("flushed before the timer: %q", batch)
		default:
		}
		time.Sleep(deploymentLogDelay)
		synctest.Wait()
		select {
		case batch := <-batches:
			if batch != "[REDACTED] [REDACTED]�" || len(batches) != 0 {
				t.Fatalf("timer did not flush one redacted, valid UTF-8 batch: %q", batch)
			}
		default:
			t.Fatal("timer did not flush")
		}
	})
}

func TestLogWriterPersistsAppendError(t *testing.T) {
	want := errors.New("append failed")
	calls := 0
	l := NewLogWriter("", func(string) error {
		calls++
		return want
	})
	body := []byte(strings.Repeat("x", deploymentLogBatch))
	if n, err := l.Write(body); n != len(body) || !errors.Is(err, want) {
		t.Fatalf("first write returned %d, %v", n, err)
	}
	if n, err := l.Write(body); n != 0 || !errors.Is(err, want) {
		t.Fatalf("second write returned %d, %v", n, err)
	}
	if err := l.Flush(); !errors.Is(err, want) || calls != 1 {
		t.Fatalf("flush returned %v with %d append calls", err, calls)
	}
}

func TestAppendLogRetainsUTF8AndOffsets(t *testing.T) {
	log, start := "header", 5
	chunk := strings.Repeat("界", LogLimit/3)
	if reset := AppendLog(&log, &start, chunk); !reset || !utf8.ValidString(log) || len(log) > LogLimit ||
		start+len(log) != 5+len("header")+len(chunk) || !strings.HasSuffix(chunk, log) {
		t.Fatalf("unexpected retained tail: reset=%t, start=%d, length=%d", reset, start, len(log))
	}
}
