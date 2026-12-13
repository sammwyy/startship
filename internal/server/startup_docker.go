package server

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"os/exec"
	"strings"
	"time"

	"github.com/sammwyy/startship/internal/store"
)

func startupDocker(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", args...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(string(out)))
	}
	return strings.TrimSpace(string(out)), nil
}

func (a *Server) restoreDocker(parent context.Context, deployments []Record, docker func(context.Context, ...string) (string, error)) ([]Record, error) {
	ctx, cancel := context.WithTimeout(parent, 10*time.Second)
	defer cancel()
	if _, err := docker(ctx, "version", "--format", "{{.Server.Version}}"); err != nil {
		return deployments, err
	}
	if _, err := docker(ctx, "network", "inspect", "startship"); err != nil {
		if _, err := docker(ctx, "network", "create", "startship"); err != nil {
			return deployments, err
		}
	}
	self := selfContainer()
	attach := func(network string) error {
		if self == "" {
			return nil
		}
		if ip, err := inspectStartupIP(ctx, docker, self, network); err == nil && net.ParseIP(ip) != nil {
			return nil
		}
		_, err := docker(ctx, "network", "connect", network, self)
		return err
	}
	if err := attach("startship"); err != nil {
		log.Printf("Attach startshipd to startship network: %v", err)
	}
	for i, d := range deployments {
		if d.Status != "running" {
			for _, name := range []string{"startship-" + d.AppID + "-" + d.ID, "startship-test-" + d.ID, "startship-artifact-" + d.ID} {
				if _, err := docker(ctx, "rm", "-f", name); err != nil && !missingContainer(err) {
					return deployments[i:], err
				}
			}
			continue
		}
		current, err := a.store.Get(d.ID)
		if err != nil || current.Status != "running" || current.Container != d.Container || a.skipRuntimeRestore(current) {
			continue
		}
		network := current.Network
		if network == "" {
			network = "startship"
		}
		ip, err := inspectStartupIP(ctx, docker, current.Container, network)
		if err != nil && !missingContainer(err) {
			return deployments[i:], err
		}
		health := "missing"
		if net.ParseIP(ip) != nil {
			health = "ready"
			if network != "startship" {
				if err := attach(network); err != nil {
					log.Printf("Attach startshipd to project network: %v", err)
				}
			}
		}
		err = a.store.Tx(func(tx *store.Tx) error {
			record, err := tx.Get(d.ID)
			if err != nil {
				return err
			}
			if record.Status != current.Status || record.Container != current.Container || record.Network != current.Network ||
				record.IP != current.IP || record.MaintenanceStopped {
				return nil
			}
			if err := writeProjectRuntime(tx, record, ip, health); err != nil || health != "missing" || record.ReleaseID == "" {
				return err
			}
			release, err := tx.Get(record.ReleaseID)
			if err != nil || release.Status != "running" {
				return nil
			}
			release.Status = "failed"
			appendDeploymentLog(&release, "\nProject deployment interrupted by restart or a missing container\n")
			now := time.Now().UTC()
			release.Finished = &now
			return tx.Save(release)
		})
		if err != nil {
			return deployments[i:], err
		}
		a.refresh()
	}
	return nil, nil
}

func inspectStartupIP(ctx context.Context, docker func(context.Context, ...string) (string, error), container, network string) (string, error) {
	ip, err := docker(ctx, "container", "inspect", "--format", fmt.Sprintf("{{with index .NetworkSettings.Networks %q}}{{.IPAddress}}{{end}}", network), container)
	if err != nil {
		return "", err
	}
	if net.ParseIP(ip) == nil {
		return "", nil
	}
	return ip, nil
}

func (a *Server) retryStartupDocker(ctx context.Context, pending []Record, recovered func()) {
	for delay := time.Second; ; delay = min(delay*2, time.Minute) {
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		var err error
		pending, err = a.restoreDocker(ctx, pending, startupDocker)
		if err == nil {
			log.Print("Docker startup reconciliation completed")
			recovered()
			return
		}
		if !errors.Is(err, context.Canceled) {
			log.Printf("Docker startup reconciliation deferred: %v", err)
		}
	}
}
