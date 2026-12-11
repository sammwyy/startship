package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
)

// logFilter selects log lines for `startship logs`; it mirrors the dashboard's Logs explorer.
type logFilter struct {
	pattern *regexp.Regexp
	level   string
	json    bool
	active  bool
}

var ansiEscape = regexp.MustCompile(`\x1b\[[0-9;?]*[A-Za-z]`)

var logLevelWords = map[string]string{
	"error": "error", "err": "error", "fatal": "error", "critical": "error", "crit": "error", "panic": "error",
	"alert": "error", "emerg": "error", "emergency": "error", "severe": "error",
	"warn": "warn", "warning": "warn",
	"info": "info", "information": "info", "notice": "info",
	"debug": "debug", "trace": "debug", "verbose": "debug",
}

var logfmtLevel = regexp.MustCompile(`(?:^|\s)(?:level|lvl|severity)=["']?([A-Za-z]+)`)

// splitLogFilter removes --grep, --regex, --level and --json from args.
func splitLogFilter(args []string) (logFilter, []string, error) {
	var f logFilter
	var rest []string
	var grep string
	var regex, seenGrep bool
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; arg {
		case "--grep", "--level":
			if i+1 >= len(args) || args[i+1] == "" || strings.HasPrefix(args[i+1], "--") {
				return f, nil, fmt.Errorf("%s requires a value", arg)
			}
			i++
			if arg == "--grep" {
				if seenGrep {
					return f, nil, errors.New("duplicate option --grep")
				}
				grep, seenGrep = args[i], true
			} else {
				if f.level != "" {
					return f, nil, errors.New("duplicate option --level")
				}
				f.level = strings.ToLower(args[i])
				if f.level == "warning" {
					f.level = "warn"
				}
				if f.level != "error" && f.level != "warn" && f.level != "info" && f.level != "debug" {
					return f, nil, errors.New("--level expects error, warn, info or debug")
				}
			}
		case "--regex":
			if regex {
				return f, nil, errors.New("duplicate option --regex")
			}
			regex = true
		case "--json":
			f.json = true
		default:
			rest = append(rest, arg)
		}
	}
	if regex && !seenGrep {
		return f, nil, errors.New("--regex requires --grep")
	}
	if seenGrep {
		expr := regexp.QuoteMeta(grep)
		if regex {
			expr = grep
		}
		p, err := regexp.Compile("(?i)" + expr)
		if err != nil {
			return f, nil, fmt.Errorf("invalid --grep pattern: %w", err)
		}
		f.pattern = p
	}
	f.active = f.pattern != nil || f.level != "" || f.json
	return f, rest, nil
}

func normalizeLogLevel(v any) string {
	switch l := v.(type) {
	case float64:
		switch {
		case l >= 50:
			return "error"
		case l >= 40:
			return "warn"
		case l >= 30:
			return "info"
		}
		return "debug"
	case string:
		return logLevelWords[strings.ToLower(strings.TrimSpace(l))]
	}
	return ""
}

// parseLogLine reports a line's structured JSON object, if any, and its severity.
func parseLogLine(line string) (map[string]any, string) {
	line = strings.TrimSuffix(ansiEscape.ReplaceAllString(line, ""), "\r")
	trimmed := strings.TrimSpace(line)
	if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil && obj != nil {
			for _, key := range []string{"level", "severity", "lvl", "log.level", "loglevel"} {
				if l := normalizeLogLevel(obj[key]); l != "" {
					return obj, l
				}
			}
			return obj, ""
		}
	}
	return nil, plainLogLevel(line)
}

func plainLogLevel(line string) string {
	if m := logfmtLevel.FindStringSubmatch(line); m != nil {
		return logLevelWords[strings.ToLower(m[1])]
	}
	tokens := strings.Fields(line)
	if len(tokens) > 4 {
		tokens = tokens[:4]
	}
	for _, token := range tokens {
		bracketed := strings.ContainsAny(token[:1], "[(<")
		head, _, colon := strings.Cut(token, ":")
		word := strings.TrimRight(strings.TrimLeft(head, "[(<|"), "])>|!.,-")
		level := logLevelWords[strings.ToLower(word)]
		if level == "" {
			continue
		}
		if bracketed || colon || word == strings.ToUpper(word) {
			return level
		}
	}
	return ""
}

func (f logFilter) keep(line string) bool {
	if !f.active {
		return true
	}
	obj, level := parseLogLine(line)
	if f.json && obj == nil {
		return false
	}
	if f.level != "" && level != f.level {
		return false
	}
	return f.pattern == nil || f.pattern.MatchString(line)
}

// write prints the kept lines of text; prefix is prepended to each plain-text line.
func (f logFilter) write(w io.Writer, text, prefix string) error {
	text = strings.TrimSuffix(text, "\n")
	if text == "" {
		return nil
	}
	for _, line := range strings.Split(text, "\n") {
		if !f.keep(line) {
			continue
		}
		var err error
		if f.json {
			_, err = fmt.Fprintln(w, strings.TrimSpace(ansiEscape.ReplaceAllString(line, "")))
		} else {
			_, err = fmt.Fprintln(w, prefix+line)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
