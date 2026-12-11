package server

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sammwyy/startship/internal/store"
)

const (
	deploymentLogBytes = 256 << 10
	deploymentLogBatch = 32 << 10
	deploymentLogDelay = 250 * time.Millisecond
)

type logWriter struct {
	a      *Server
	id     string
	group  string
	secret string
	values map[string]string

	mu      sync.Mutex
	pending strings.Builder
	timer   *time.Timer
	err     error
}

func appendDeploymentLog(r *Record, text string) bool {
	if len(r.Log)+len(text) <= deploymentLogBytes {
		r.Log += text
		return false
	}
	// Reclaim some headroom so live clients don't need a reset on every batch.
	drop := len(r.Log) + len(text) - (deploymentLogBytes * 3 / 4)
	r.LogStart += drop
	head := r.Log
	if drop >= len(head) {
		head, text, drop = text, "", drop-len(head)
	}
	for drop < len(head) && !utf8.RuneStart(head[drop]) {
		drop++
		r.LogStart++
	}
	if text == "" {
		r.Log = strings.Clone(head[drop:])
	} else {
		r.Log = head[drop:] + text
	}
	return true
}

func (l *logWriter) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.err != nil {
		return 0, l.err
	}
	s := string(b)
	if l.secret != "" {
		s = strings.ReplaceAll(s, l.secret, "[REDACTED]")
	}
	s = strings.ToValidUTF8(redactRuntimeValues(s, l.values), "\uFFFD")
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

func (l *logWriter) flush() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.flushLocked()
}

func (l *logWriter) flushLocked() error {
	if l.timer != nil {
		l.timer.Stop()
		l.timer = nil
	}
	if l.pending.Len() == 0 {
		return l.err
	}
	text := l.pending.String()
	l.pending.Reset()
	if l.a.live != nil {
		l.a.live.logMu.Lock()
		defer l.a.live.logMu.Unlock()
	}
	var events [2]liveEvent
	l.err = l.a.store.Tx(func(tx *store.Tx) error {
		for i, id := range [2]string{l.id, l.group} {
			if i == 1 && (id == "" || id == l.id) {
				break
			}
			r, err := tx.Get(id)
			if err != nil {
				return err
			}
			reset := appendDeploymentLog(&r, text)
			event := liveEvent{id: id, text: text, end: r.LogStart + len(r.Log), reset: reset}
			if reset {
				event.text = r.Log
			}
			events[i] = event
			if err := tx.Save(r); err != nil {
				return err
			}
		}
		return nil
	})
	if l.err == nil {
		for _, event := range events {
			if event.id != "" {
				l.a.live.publish(event)
			}
		}
	}
	return l.err
}
