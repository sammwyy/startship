package deployment

import (
	"maps"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	LogLimit           = 256 << 10
	deploymentLogBatch = 32 << 10
	deploymentLogDelay = 250 * time.Millisecond
)

type LogWriter struct {
	append func(string) error
	secret string
	values map[string]string

	mu      sync.Mutex
	pending strings.Builder
	timer   *time.Timer
	err     error
}

func NewLogWriter(secret string, appendBatch func(string) error) *LogWriter {
	return &LogWriter{append: appendBatch, secret: secret}
}

func AppendLog(log *string, start *int, text string) bool {
	if len(*log)+len(text) <= LogLimit {
		*log += text
		return false
	}
	// Reclaim some headroom so live clients don't need a reset on every batch.
	drop := len(*log) + len(text) - (LogLimit * 3 / 4)
	*start += drop
	head := *log
	if drop >= len(head) {
		head, text, drop = text, "", drop-len(head)
	}
	for drop < len(head) && !utf8.RuneStart(head[drop]) {
		drop++
		*start += 1
	}
	if text == "" {
		*log = strings.Clone(head[drop:])
	} else {
		*log = head[drop:] + text
	}
	return true
}

func (l *LogWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return 0, l.err
	}
	s := string(b)
	if l.secret != "" {
		s = strings.ReplaceAll(s, l.secret, "[REDACTED]")
	}
	s = strings.ToValidUTF8(RedactRuntimeValues(s, l.values), "\uFFFD")
	if s == "" {
		return len(b), nil
	}
	l.pending.WriteString(s)
	if l.pending.Len() >= deploymentLogBatch {
		return len(b), l.flushLocked()
	}
	if l.timer == nil {
		var timer *time.Timer
		timer = time.AfterFunc(deploymentLogDelay, func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			if l.timer == timer {
				l.flushLocked()
			}
		})
		l.timer = timer
	}
	return len(b), nil
}

func (l *LogWriter) Flush() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flushLocked()
}

func (l *LogWriter) flushLocked() error {
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.pending.Len() == 0 {
		return l.err
	}
	text := l.pending.String()
	l.pending.Reset()
	l.err = l.append(text)
	return l.err
}

func (l *LogWriter) SetSecret(secret string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.secret = secret
}

func (l *LogWriter) SetRedactions(values map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.values = values
}

func (l *LogWriter) AddRedactions(values map[string]string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.values == nil {
		l.values = make(map[string]string)
	}
	maps.Copy(l.values, values)
}

func RedactRuntimeValues(s string, values map[string]string) string {
	for _, value := range values {
		if value != "" {
			s = strings.ReplaceAll(s, value, "[REDACTED]")
		}
	}
	return s
}
