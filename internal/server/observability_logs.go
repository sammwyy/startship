package server

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/server/deployment"
	"github.com/sammwyy/startship/internal/store"
)

const runtimeLogChunkBytes = 16 << 10

var logCredentialPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)(https?://)[^/\s:@]+:[^/\s@]+@`),
	regexp.MustCompile(`(?i)(\b(?:authorization\s*:\s*(?:bearer|basic)\s+|(?:password|passwd|api[_-]?key|access[_-]?token|secret)\s*[=:]\s*))(?:"[^"]*"|'[^']*'|[^\s,;&]+)`),
}

func redactArchivedLog(text string, release Record, secrets map[string]string) string {
	if release.GitToken != "" {
		text = strings.ReplaceAll(text, release.GitToken, "[REDACTED]")
	}
	text = deployment.RedactRuntimeValues(text, secrets)
	text = deployment.RedactRuntimeValues(text, release.Env)
	text = deployment.RedactRuntimeValues(text, release.BuildEnv)
	for _, pattern := range logCredentialPatterns {
		text = pattern.ReplaceAllString(text, "${1}[REDACTED]")
	}
	return text
}

type cappedLogBuffer struct {
	bytes.Buffer
	truncated bool
}

func (b *cappedLogBuffer) Write(p []byte) (int, error) {
	kept := min(len(p), runtimeLogChunkBytes-b.Len())
	_, _ = b.Buffer.Write(p[:kept])
	b.truncated = b.truncated || kept < len(p)
	return len(p), nil
}

func (a *Server) collectRuntimeLog(ctx context.Context, target store.LogTarget, now time.Time) {
	release, err := a.store.Get(target.Deployment)
	if err != nil || release.Kind != "releases" || len(release.EnvironmentBindings) != 0 {
		return
	}
	secrets, err := a.runtimeEnvironmentSecrets(release)
	if err != nil {
		return
	}
	var last int64
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		last, err = tx.LastLogCollection(target)
		return err
	}); err != nil {
		return
	}
	until := now.Truncate(time.Millisecond)
	since := time.UnixMilli(last)
	if last == 0 || since.Before(until.Add(-time.Minute)) {
		since = until.Add(-time.Minute)
	}
	if !since.Before(until) {
		return
	}
	commandCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	// Bound time range and output independently; a single stdout line can
	// exceed Docker's line count limit.
	cmd := exec.CommandContext(commandCtx, "docker", "logs", "--timestamps", "--tail", "200",
		"--since", since.UTC().Format(time.RFC3339Nano), "--until", until.UTC().Format(time.RFC3339Nano), "--", target.RuntimeID)
	var out cappedLogBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if cmd.Run() != nil || out.Len() == 0 {
		return
	}
	text := out.String()
	if out.truncated {
		if i := strings.LastIndexByte(text, '\n'); i >= 0 {
			text = text[:i+1]
		} else {
			text = "[Log line omitted: exceeded capture limit]\n"
		}
	}
	text = redactArchivedLog(text, release, secrets)
	if len(text) > runtimeLogChunkBytes {
		// Redaction has already completed; this prefix cannot contain a
		// partially captured credential.
		text, out.truncated = text[:runtimeLogChunkBytes], true
	}
	var committed bool
	if err := a.store.Tx(func(tx *store.Tx) error {
		var err error
		committed, err = tx.WriteRuntimeLogs(target, since.UnixMilli(), until.UnixMilli(), text, out.truncated)
		return err
	}); err == nil && committed {
		a.live.publish(liveEvent{changeKey: "log_tail:" + target.Environment})
		if e := a.metricsExporter; e != nil {
			e.offer(exportBatch{version: e.version.Load(), log: &logExport{target, store.LogEntry{
				At: until.UnixMilli(), Text: text, Truncated: out.truncated,
			}}})
		}
	}
}

func (a *Server) sampleRuntimeLogs(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	after := ""
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			var targets []store.LogTarget
			err := a.store.Tx(func(tx *store.Tx) error {
				var err error
				targets, err = tx.RuntimeLogTargets(after, 8)
				return err
			})
			if err != nil {
				continue
			}
			for _, t := range targets {
				if ctx.Err() != nil {
					return
				}
				a.collectRuntimeLog(ctx, t, time.Now())
				after = t.ID
			}
			if len(targets) < 8 {
				after = ""
			}
		}
	}
}

type logStreamsPage struct {
	Streams []store.LogTarget `json:"streams"`
	Next    string            `json:"next_cursor,omitempty"`
}

type logEntriesPage struct {
	Entries []store.LogEntry `json:"entries"`
	Next    string           `json:"next_cursor,omitempty"`
}

func (a *Server) environmentLogsAPI(w http.ResponseWriter, r *http.Request, x *access, project Record, env, stream string) {
	if r.Method != http.MethodGet {
		fail(w, 405, "method not allowed")
		return
	}
	now := time.Now()
	allowed := x.can(project, "logs.view")
	cursor, deployment := r.URL.Query().Get("cursor"), r.URL.Query().Get("deployment")
	var result any
	var bad bool
	err := a.store.Tx(func(tx *store.Tx) error {
		scope, err := a.environmentObservabilityScope(tx, project, x, env, "logs.view", allowed)
		if err != nil {
			return err
		}
		if len(cursor) > 64 || len(deployment) > 64 {
			bad = true
			return nil
		}
		if stream == "" {
			if deployment != "" {
				if _, err := tx.GetDeployment(scope.ID, deployment); err != nil {
					return err
				}
			}
			const limit = 40
			streams, err := tx.LogStreams(scope.Workspace, scope.ID, deployment, cursor, now, limit+1)
			if err != nil {
				return err
			}
			page := logStreamsPage{Streams: streams}
			if len(streams) > limit {
				page.Streams, page.Next = streams[:limit], streams[limit-1].ID
			}
			result = page
			return nil
		}
		var after int64
		if cursor != "" {
			after, err = strconv.ParseInt(cursor, 10, 64)
			if err != nil || after < 0 {
				bad = true
				return nil
			}
		}
		const limit = 16
		var entries []store.LogEntry
		if deploymentID, ok := strings.CutPrefix(stream, "build:"); ok {
			entries, err = tx.RetainedBuildLog(scope.ID, deploymentID)
			if err == nil && after == 0 {
				if entries[0].Truncated {
					if i := strings.LastIndexByte(entries[0].Text, '\n'); i >= 0 {
						entries[0].Text = entries[0].Text[:i+1]
					} else {
						entries[0].Text = "[Log line omitted: exceeded capture limit]"
					}
				}
				entries[0].Text = redactArchivedLog(entries[0].Text, Record{}, nil)
			} else if err == nil {
				entries = []store.LogEntry{}
			}
		} else {
			entries, err = tx.LogEntries(scope.Workspace, scope.ID, stream, after, now, limit+1)
		}
		if err != nil {
			return err
		}
		page := logEntriesPage{Entries: entries}
		if len(entries) > limit {
			page.Entries, page.Next = entries[:limit], strconv.FormatInt(entries[limit-1].Sequence, 10)
		}
		result = page
		return nil
	})
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fail(w, 404, "not found")
	case errors.Is(err, errObservabilityDenied):
		forbidden(w)
	case err != nil:
		fail(w, 500, "retained logs unavailable")
	case bad:
		reply(w, 400, map[string]string{"code": "invalid_log_cursor", "error": "Invalid log cursor or filter"})
	default:
		reply(w, 200, result)
	}
}
