package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
)

func (c *cli) runSystem(args []string) error {
	usage := errors.New("system telemetry | system prune [--yes] | system policies [show | totp-impact | set ...]")
	if len(args) == 0 {
		return usage
	}
	switch args[0] {
	case "telemetry":
		if len(args) != 1 {
			return usage
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return c.followLive(ctx, map[string]string{"topic": "system_telemetry"}, c.printTelemetry)
	case "policies":
		return c.runSystemPolicies(args[1:])
	case "prune":
		if len(args) > 2 || len(args) == 2 && args[1] != "--yes" {
			return usage
		}
		if len(args) == 1 {
			answer, err := c.prompt("Prune dangling images and unused build cache? Containers and volumes are never deleted. [y/N]", false)
			if err != nil {
				return err
			}
			switch strings.ToLower(strings.TrimSpace(answer)) {
			case "y", "yes":
			default:
				return nil
			}
		}
		original := c.client
		client := *original
		client.Timeout = 130 * time.Second
		c.client = &client
		defer func() { c.client = original }()
		result, err := c.request("POST", "system/prune", map[string]bool{"confirm": true})
		if err != nil {
			return err
		}
		return c.print(result)
	default:
		return usage
	}
}

type telemetryCapacity struct {
	Used  uint64 `json:"used_bytes"`
	Total uint64 `json:"total_bytes"`
}

func telemetryCapacityText(capacity *telemetryCapacity) string {
	if capacity == nil {
		return "unavailable"
	}
	return fmt.Sprintf("%d / %d bytes", capacity.Used, capacity.Total)
}

func (c *cli) printTelemetry(data json.RawMessage) error {
	if c.raw {
		return json.NewEncoder(c.out).Encode(data)
	}
	type storage struct {
		Type        string `json:"type"`
		Size        uint64 `json:"size_bytes"`
		Reclaimable uint64 `json:"reclaimable_bytes"`
	}
	var snapshot struct {
		DiskPath string `json:"disk_path"`
		History  []struct {
			At     time.Time          `json:"at"`
			CPU    *float64           `json:"cpu_percent"`
			Memory *telemetryCapacity `json:"memory"`
			Disk   *telemetryCapacity `json:"disk"`
		}
		Docker *struct {
			Storage      []storage
			BuilderCache *storage `json:"builder_cache"`
			Containers   []struct {
				Name, Owner string
				OwnerType   string  `json:"owner_type"`
				CPU         float64 `json:"cpu_percent"`
				Memory      uint64  `json:"memory_bytes"`
			}
		}
	}
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return err
	}
	if len(snapshot.History) == 0 {
		return nil
	}
	point := snapshot.History[len(snapshot.History)-1]
	cpu := "unavailable"
	if point.CPU != nil {
		cpu = fmt.Sprintf("%.1f%%", *point.CPU)
	}
	w := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(w, "%s\tCPU %s\tMemory %s\tDisk %s (%s)\n", point.At.Format(time.RFC3339), cpu, telemetryCapacityText(point.Memory), telemetryCapacityText(point.Disk), snapshot.DiskPath)
	if docker := snapshot.Docker; docker != nil {
		if docker.Storage == nil {
			fmt.Fprintln(w, "Docker storage unavailable.")
		} else {
			fmt.Fprintln(w, "RESOURCE\tBYTES\tRECLAIMABLE BYTES")
			for _, entry := range docker.Storage {
				fmt.Fprintf(w, "%s\t%d\t%d\n", entry.Type, entry.Size, entry.Reclaimable)
			}
			if entry := docker.BuilderCache; entry != nil {
				fmt.Fprintf(w, "%s (separate; may overlap volumes)\t%d\t%d\n", entry.Type, entry.Size, entry.Reclaimable)
			}
		}
		switch {
		case docker.Containers == nil:
			fmt.Fprintln(w, "Container stats unavailable.")
		case len(docker.Containers) == 0:
			fmt.Fprintln(w, "No running Startship containers.")
		default:
			fmt.Fprintln(w, "CONTAINER\tOWNER\tCPU\tMEMORY BYTES")
			for _, item := range docker.Containers {
				fmt.Fprintf(w, "%s\t%s: %s\t%.1f%%\t%d\n", item.Name, item.OwnerType, item.Owner, item.CPU, item.Memory)
			}
		}
	}
	fmt.Fprintln(w)
	return w.Flush()
}
