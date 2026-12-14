package server

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/sammwyy/startship/internal/detect"
)

func nodeStaticCandidate(root string) bool {
	var pkg struct {
		Scripts                                map[string]string
		Main, Module, Exports, Bin, Workspaces json.RawMessage
	}
	b, err := os.ReadFile(filepath.Join(root, "package.json"))
	return err == nil && json.Unmarshal(b, &pkg) == nil && pkg.Scripts["build"] != "" &&
		pkg.Scripts["start"] == "" && pkg.Main == nil && pkg.Module == nil &&
		pkg.Exports == nil && pkg.Bin == nil && pkg.Workspaces == nil &&
		detect.ProcfileWeb(root) == "" && !hasServerEntry(root)
}

func hasServerEntry(root string) bool {
	for _, dir := range []string{".", "src", "lib"} {
		for _, name := range []string{"server", "app"} {
			for _, ext := range []string{".js", ".mjs", ".cjs", ".ts", ".mts", ".cts"} {
				if _, err := os.Lstat(filepath.Join(root, dir, name+ext)); err == nil {
					return true
				}
			}
		}
		if _, err := os.Lstat(filepath.Join(root, dir, "server")); err == nil {
			return true
		}
	}
	return false
}

var staticOutputDirs = []string{"dist", "build", "out", "public"}

func (a *Server) logStaticOutputOnRuntimeFailure(checkout string, built Record, out io.Writer) {
	p := built.Pipeline
	if built.Image == "" || p == nil || p.Deploy.Command != "npm start" ||
		p.Build.Dockerfile != "" || externalEngine(p) {
		return
	}
	root, err := checkoutRoot(checkout, built.RootDir)
	if err != nil || !nodeStaticCandidate(root) {
		return
	}
	extract := filepath.Join(a.data, "builds", built.ID+"-diagnosis")
	defer os.RemoveAll(extract)
	artifact, err := detectStaticArtifact(root, extract, built.Image, "startship-diagnosis-"+built.ID)
	if err == nil && artifact == "dist" {
		fmt.Fprintln(out, verifiedStaticDistLog)
	}
}

func detectStaticArtifact(source, extract, image, name string) (string, error) {
	if err := os.MkdirAll(extract, 0700); err != nil {
		return "", err
	}
	if err := command("", nil, "docker", "create", "--name", name, image, "sh"); err != nil {
		return "", err
	}
	defer command("", nil, "docker", "rm", "-f", name)
	for _, dir := range staticOutputDirs {
		_ = command("", nil, "docker", "cp", name+":/app/"+dir, extract)
	}
	return staticArtifact(source, extract)
}

func staticArtifact(source, extract string) (string, error) {
	const guidance = "choose a pipeline and artifact path in Configuration → Pipeline"
	var found string
	for _, dir := range staticOutputDirs {
		root := filepath.Join(extract, dir)
		info, err := os.Lstat(root)
		if err != nil || !info.IsDir() {
			continue
		}
		if hasServerEntry(root) {
			return "", fmt.Errorf("build output %s includes a server entrypoint; %s", dir, guidance)
		}
		if _, err := os.Lstat(filepath.Join(root, "package.json")); err == nil {
			return "", fmt.Errorf("build output %s contains a package manifest; %s", dir, guidance)
		}
		index, err := os.Lstat(filepath.Join(root, "index.html"))
		if err != nil || !index.Mode().IsRegular() || index.Size() == 0 {
			continue
		}
		if _, err := os.Lstat(filepath.Join(source, dir, "index.html")); !os.IsNotExist(err) {
			continue
		}
		if found != "" {
			return "", fmt.Errorf("multiple build outputs contain index.html; %s", guidance)
		}
		found = dir
	}
	if found == "" {
		return "", fmt.Errorf("no static build output with index.html found in dist, build, out or public; %s", guidance)
	}
	return found, nil
}
