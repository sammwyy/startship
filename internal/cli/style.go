package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	bold   = "1"
	dim    = "2"
	red    = "31"
	green  = "32"
	yellow = "33"
	cyan   = "36"
)

func (c *cli) colorAllowed() bool {
	return !c.raw && !c.noColor && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

func (c *cli) useColor() bool {
	return c.colorAllowed() && c.stdoutTerminal()
}

func tint(text, code string, enabled bool) string {
	if !enabled || text == "" {
		return text
	}
	return "\x1b[" + code + "m" + text + "\x1b[0m"
}

func (c *cli) styleStatus(status string) string {
	if !c.useColor() {
		return status
	}
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "running", "active", "healthy", "online", "ready", "ok", "succeeded", "success", "enabled", "connected":
		return tint(status, green, true)
	case "building", "deploying", "pending", "starting", "queued", "degraded", "warning", "sleeping", "paused", "draining":
		return tint(status, yellow, true)
	case "failed", "error", "crashed", "unhealthy", "offline", "disabled", "stopped", "revoked", "disconnected":
		return tint(status, red, true)
	default:
		return status
	}
}

func (c *cli) styleField(key, value string) string {
	switch strings.ToLower(key) {
	case "status", "state", "health":
		return c.styleStatus(value)
	default:
		return value
	}
}

var ansiCSI = regexp.MustCompile("\x1b\\[[0-?]*[ -/]*[@-~]")

func visibleWidth(s string) int {
	width := 0
	for _, r := range ansiCSI.ReplaceAllString(s, "") {
		switch {
		case unicode.IsControl(r), unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
		case r >= 0x1100 && (r <= 0x115f || r == 0x2329 || r == 0x232a ||
			r >= 0x2e80 && r <= 0xa4cf && r != 0x303f ||
			r >= 0xac00 && r <= 0xd7a3 || r >= 0xf900 && r <= 0xfaff ||
			r >= 0xfe10 && r <= 0xfe19 || r >= 0xfe30 && r <= 0xfe6f ||
			r >= 0xff01 && r <= 0xff60 || r >= 0xffe0 && r <= 0xffe6 ||
			r >= 0x1f300 && r <= 0x1faff || r >= 0x20000 && r <= 0x3fffd):
			width += 2
		default:
			width++
		}
	}
	return width
}

var tableSpaces = strings.NewReplacer("\t", " ", "\n", " ", "\r", " ")

func (c *cli) printTable(headers []string, rows [][]string) error {
	if len(headers) == 0 {
		return nil
	}
	widths := make([]int, len(headers))
	measure := func(row []string) {
		for i, cell := range row[:min(len(row), len(headers))] {
			widths[i] = max(widths[i], visibleWidth(tableSpaces.Replace(cell)))
		}
	}
	measure(headers)
	for _, row := range rows {
		measure(row)
	}
	var out strings.Builder
	color := c.useColor()
	writeRow := func(row []string, header bool) {
		for i, width := range widths {
			cell := ""
			if i < len(row) {
				cell = tableSpaces.Replace(row[i])
			}
			if header {
				out.WriteString(tint(cell, bold+";"+dim, color))
			} else {
				out.WriteString(cell)
			}
			if i < len(widths)-1 {
				out.WriteString(strings.Repeat(" ", width-visibleWidth(cell)+2))
			}
		}
		out.WriteByte('\n')
	}
	writeRow(headers, true)
	for _, row := range rows {
		writeRow(row, false)
	}
	_, err := io.WriteString(c.out, out.String())
	return err
}

func (c *cli) printRecords(rows []any, columns ...string) error {
	headers := make([]string, len(columns))
	for i, key := range columns {
		headers[i] = strings.ToUpper(key)
	}
	cells := make([][]string, 0, len(rows))
	for _, row := range rows {
		record, ok := row.(map[string]any)
		if !ok {
			continue
		}
		line := make([]string, len(columns))
		for i, key := range columns {
			value, exists := record[key]
			if !exists {
				continue
			}
			if s, ok := value.(string); ok {
				line[i] = c.styleField(key, s)
			} else {
				b, err := json.Marshal(value)
				if err != nil {
					return fmt.Errorf("format %s: %w", key, err)
				}
				line[i] = string(b)
			}
		}
		cells = append(cells, line)
	}
	return c.printTable(headers, cells)
}

func (c *cli) printObject(object map[string]any) error {
	keys := make([]string, 0, len(object))
	width := 0
	if c.stdoutTerminal() {
		for key := range object {
			width = max(width, visibleWidth(key))
		}
	}
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)

	var out strings.Builder
	color := c.useColor()
	for _, key := range keys {
		value, ok := object[key].(string)
		if !ok {
			var err error
			value, err = formatObjectValue(object[key])
			if err != nil {
				return fmt.Errorf("format %s: %w", key, err)
			}
		}
		padding := max(0, width-visibleWidth(key))
		out.WriteString(tint(key+":", bold, color))
		out.WriteString(strings.Repeat(" ", padding+1))
		if !ok {
			indent := visibleWidth(key) + padding + 2
			value = strings.ReplaceAll(value, "\n", "\n"+strings.Repeat(" ", indent))
		}
		out.WriteString(c.styleField(key, value))
		out.WriteByte('\n')
	}
	if out.Len() == 0 {
		return nil
	}
	_, err := io.WriteString(c.out, out.String())
	return err
}

func formatObjectValue(value any) (string, error) {
	if list, ok := value.([]any); ok {
		stringsOnly := make([]string, 0, len(list))
		for _, entry := range list {
			s, ok := entry.(string)
			if !ok || s == "" || strings.ContainsAny(s, " \t\r\n") {
				break
			}
			stringsOnly = append(stringsOnly, s)
		}
		if len(stringsOnly) == len(list) {
			return "[" + strings.Join(stringsOnly, " ") + "]", nil
		}
	}
	b, err := json.MarshalIndent(value, "", "  ")
	return string(b), err
}
