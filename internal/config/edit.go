package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/BurntSushi/toml"
)

func Get(b []byte, key string) (string, error) {
	if _, ok := environment[key]; !ok {
		return "", fmt.Errorf("unknown daemon setting %q", key)
	}
	var values map[string]any
	if _, err := toml.Decode(string(b), &values); err != nil {
		return "", err
	}
	v, ok := values[key]
	if !ok {
		return "", fmt.Errorf("%s is not set in this file", key)
	}
	encoded, err := json.Marshal(v)
	return string(encoded), err
}

func Edit(path, key string, values []string, unset bool) error {
	d := Defaults()
	if _, ok := d.lists()[key]; ok && !unset {
		list := []string{}
		for _, v := range values {
			list = append(list, strings.Split(v, ",")...)
		}
		values = list
	}
	if unset {
		values = nil
	} else if values == nil {
		values = []string{}
	}
	return EditSettings(path, map[string][]string{key: values})
}

// EditSettings writes all changes atomically. A nil value unsets a key.
func EditSettings(path string, changes map[string][]string) error {
	return editSettings(path, changes, false)
}

// CheckSettings validates an edit and stages a temporary file without replacing the configuration.
func CheckSettings(path string, changes map[string][]string) error {
	return editSettings(path, changes, true)
}

func editSettings(path string, changes map[string][]string, checkOnly bool) error {
	b, err := Read(path)
	if err != nil {
		return err
	}
	content, err := renderSettings(b, changes)
	if err != nil {
		return err
	}
	if !checkOnly {
		return writeSettings(path, content)
	}
	tmp, err := stageWrite(path, path, []byte(content), 0644)
	if err != nil {
		return err
	}
	return os.Remove(tmp)
}

func renderSettings(b []byte, changes map[string][]string) (string, error) {
	d := Defaults()
	if err := Parse(b, &d); err != nil {
		return "", err
	}
	for key, values := range changes {
		if _, ok := environment[key]; !ok {
			return "", fmt.Errorf("unknown daemon setting %q", key)
		}
		if values == nil {
			continue
		}
		switch {
		case d.strings()[key] != nil:
			if len(values) != 1 {
				return "", fmt.Errorf("%s requires exactly one value", key)
			}
			*d.strings()[key] = values[0]
		case d.bools()[key] != nil:
			if len(values) != 1 {
				return "", fmt.Errorf("%s requires exactly one value", key)
			}
			value, err := strconv.ParseBool(values[0])
			if err != nil {
				return "", fmt.Errorf("%s: %w", key, err)
			}
			*d.bools()[key] = value
		default:
			*d.lists()[key] = append([]string{}, values...)
		}
	}
	content := string(b)
	for key, values := range changes {
		var replacement string
		if values != nil {
			var value any
			switch {
			case d.strings()[key] != nil:
				value = *d.strings()[key]
			case d.bools()[key] != nil:
				value = *d.bools()[key]
			default:
				list := *d.lists()[key]
				for i := range list {
					list[i] = strings.TrimSpace(list[i])
				}
				value = list
			}
			var out bytes.Buffer
			if err := toml.NewEncoder(&out).Encode(map[string]any{key: value}); err != nil {
				return "", err
			}
			replacement = out.String()
		}
		content = replaceSetting(content, key, replacement)
	}
	check := Defaults()
	if err := Parse([]byte(content), &check); err != nil {
		return "", err
	}
	if err := check.Validate(); err != nil {
		return "", err
	}
	return content, nil
}

func replaceSetting(content, key, replacement string) string {
	lines := strings.SplitAfter(content, "\n")
	start, end := -1, -1
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		for j := i; j < len(lines); j++ {
			var v map[string]any
			if _, err := toml.Decode(strings.Join(lines[i:j+1], ""), &v); err == nil {
				if _, ok := v[key]; ok {
					start, end = i, j+1
				}
				i = j
				break
			}
		}
		if start >= 0 {
			break
		}
	}
	if start >= 0 {
		return strings.Join(lines[:start], "") + replacement + strings.Join(lines[end:], "")
	}
	if replacement != "" && content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	return content + replacement
}

func writeSettings(path, content string) error {
	return writeLike(path, path, []byte(content), 0644)
}

// WriteSetupSettings stages both first-run files before replacing either one.
func WriteSetupSettings(path string, changes map[string][]string, policies []byte) error {
	policyPath := SetupPoliciesPath(path)
	if filepath.Clean(path) == policyPath {
		return fmt.Errorf("config path %s conflicts with the pending policies path", path)
	}
	old, err := os.ReadFile(path)
	exists := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	content, err := renderSettings(old, changes)
	if err != nil {
		return err
	}
	if info, err := os.Lstat(policyPath); err == nil && info.IsDir() {
		return fmt.Errorf("pending policies path %s is a directory", policyPath)
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	configTemp, err := stageWrite(path, path, []byte(content), 0644)
	if err != nil {
		return err
	}
	defer os.Remove(configTemp)
	policiesTemp, err := stageWrite(policyPath, path, policies, 0640)
	if err != nil {
		return err
	}
	defer os.Remove(policiesTemp)
	var backup string
	if exists {
		backupDir, err := os.MkdirTemp(filepath.Dir(path), ".startship-backup-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(backupDir)
		backup = filepath.Join(backupDir, "config")
		if err := os.Link(path, backup); err != nil {
			return err
		}
	}
	return commitSetupSettings(path, configTemp, policyPath, policiesTemp, backup)
}

func commitSetupSettings(path, configTemp, policyPath, policiesTemp, backup string) error {
	if err := os.Rename(configTemp, path); err != nil {
		return err
	}
	if err := os.Rename(policiesTemp, policyPath); err != nil {
		writeErr := fmt.Errorf("write pending policies: %w", err)
		var restoreErr error
		if backup == "" {
			restoreErr = os.Remove(path)
		} else {
			restoreErr = os.Rename(backup, path)
		}
		if restoreErr != nil {
			return errors.Join(writeErr, fmt.Errorf("partial setup: configuration at %s was not restored: %w", path, restoreErr))
		}
		return fmt.Errorf("%w (configuration rolled back)", writeErr)
	}
	return nil
}

// writeLike atomically replaces path, keeping the mode and owner of ref when
// it exists.
func writeLike(path, ref string, b []byte, defaultMode os.FileMode) error {
	tmp, err := stageWrite(path, ref, b, defaultMode)
	if err != nil {
		return err
	}
	defer os.Remove(tmp)
	return os.Rename(tmp, path)
}

func stageWrite(path, ref string, b []byte, defaultMode os.FileMode) (string, error) {
	mode := defaultMode
	var owner *syscall.Stat_t
	if stat, err := os.Stat(ref); err == nil {
		if ref == path {
			mode = stat.Mode().Perm()
		}
		owner, _ = stat.Sys().(*syscall.Stat_t)
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".startship-*.toml")
	if err != nil {
		return "", err
	}
	if owner != nil && os.Geteuid() == 0 {
		err = f.Chown(int(owner.Uid), int(owner.Gid))
	}
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	err = errors.Join(err, f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}
