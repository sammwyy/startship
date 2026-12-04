package compose

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var logicalName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

func fields(value any, scope, allowed string) (map[string]any, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a map", scope)
	}
	for key := range m {
		if !strings.Contains(" "+allowed+" ", " "+key+" ") || strings.ContainsAny(key, " \t\n") {
			return nil, fmt.Errorf("%s: %q is not supported by Startship", scope, key)
		}
	}
	return m, nil
}

func named(value any, scope string) (map[string]any, error) {
	m, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s must be a map", scope)
	}
	for key := range m {
		if !logicalName.MatchString(key) {
			return nil, fmt.Errorf("%s: invalid name %q", scope, key)
		}
	}
	return m, nil
}

func checkedPath(root, base string, value any, directory bool) (string, error) {
	name, ok := value.(string)
	if !ok || name == "" || filepath.IsAbs(name) || strings.ContainsAny(name, "\\$:\x00") || filepath.VolumeName(name) != "" {
		return "", fmt.Errorf("path must be a literal checkout-relative path")
	}
	full, err := filepath.EvalSymlinks(filepath.Join(base, name))
	if err != nil || !contained(root, full) {
		return "", fmt.Errorf("path must exist inside the checkout")
	}
	info, err := os.Stat(full)
	if err != nil || directory && !info.IsDir() || !directory && !info.Mode().IsRegular() {
		return "", fmt.Errorf("path has the wrong file type")
	}
	return full, nil
}

func contained(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func validateModel(model map[string]any, root, dir string) error {
	if _, err := fields(model, "compose file", "version services networks volumes secrets configs"); err != nil {
		return err
	}
	services, err := named(model["services"], "services")
	if err != nil || len(services) == 0 {
		return fmt.Errorf("compose file requires named services")
	}
	for name, raw := range services {
		scope := "service " + name
		service, err := fields(raw, scope, "image build command entrypoint environment expose depends_on healthcheck networks volumes profiles restart init user working_dir hostname stop_signal stop_grace_period read_only cap_drop mem_limit cpus secrets configs")
		if err != nil {
			return err
		}
		if build, ok := service["build"]; ok {
			if err := validateBuild(root, dir, scope, build); err != nil {
				return err
			}
		}
		if mounts, ok := service["volumes"]; ok {
			items, ok := mounts.([]any)
			if !ok {
				return fmt.Errorf("%s: volumes must be an array", scope)
			}
			for _, item := range items {
				if err := validateVolume(root, dir, scope, item); err != nil {
					return err
				}
			}
		}
	}
	for _, kind := range []string{"networks", "volumes", "secrets", "configs"} {
		raw, ok := model[kind]
		if !ok || raw == nil {
			continue
		}
		items, err := named(raw, kind)
		if err != nil {
			return err
		}
		for key, entry := range items {
			scope := kind + "." + key
			switch kind {
			case "networks":
				if entry != nil {
					if _, err := fields(entry, scope, "internal enable_ipv6"); err != nil {
						return err
					}
				}
			case "volumes":
				if entry != nil {
					if _, err := fields(entry, scope, ""); err != nil {
						return err
					}
				}
			default:
				item, err := fields(entry, scope, "file")
				if err != nil {
					return err
				}
				if _, err := checkedPath(root, dir, item["file"], false); err != nil {
					return fmt.Errorf("%s: %w", scope, err)
				}
			}
		}
	}
	return nil
}

func validateBuild(root, dir, scope string, value any) error {
	if short, ok := value.(string); ok {
		value = map[string]any{"context": short}
	}
	build, err := fields(value, scope+".build", "context dockerfile args target")
	if err != nil {
		return err
	}
	context := build["context"]
	if context == nil {
		context = "."
	}
	base, err := checkedPath(root, dir, context, true)
	if err != nil {
		return fmt.Errorf("%s.build.context: %w", scope, err)
	}
	dockerfile := build["dockerfile"]
	if dockerfile == nil {
		dockerfile = "Dockerfile"
	}
	if _, err := checkedPath(root, base, dockerfile, false); err != nil {
		return fmt.Errorf("%s.build.dockerfile: %w", scope, err)
	}
	return nil
}

func validateVolume(root, dir, scope string, value any) error {
	if short, ok := value.(string); ok {
		parts := strings.Split(short, ":")
		if len(parts) >= 2 && len(parts) <= 3 && logicalName.MatchString(parts[0]) &&
			(len(parts) == 2 || parts[2] == "ro" || parts[2] == "rw") {
			return nil
		}
		return fmt.Errorf("%s: use a named volume or a read-only checkout bind in long syntax", scope)
	}
	mount, err := fields(value, scope+".volumes", "type source target read_only")
	if err != nil {
		return err
	}
	switch mount["type"] {
	case "volume":
		name, ok := mount["source"].(string)
		if !ok || !logicalName.MatchString(name) {
			return fmt.Errorf("%s: volumes require a literal named source", scope)
		}
	case "bind":
		if mount["read_only"] != true {
			return fmt.Errorf("%s: checkout bind mounts must be read-only", scope)
		}
		_, err := checkedPath(root, dir, mount["source"], true)
		if err != nil {
			_, err = checkedPath(root, dir, mount["source"], false)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", scope, err)
		}
	default:
		return fmt.Errorf("%s: mount must be a named volume or a read-only checkout bind", scope)
	}
	return nil
}
