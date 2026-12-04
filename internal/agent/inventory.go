package agent

import (
	"context"
	"errors"
	"strconv"
	"strings"
)

const (
	placementLabel = "com.startship.agent.placement"
)

var errInventoryUnsupported = errors.New("controller does not accept inventory")

func readInventory(ctx context.Context) (Inventory, error) {
	fields := `{{.Label "com.startship.agent.placement"}} {{.Label "com.startship.agent.workspace"}} {{.Label "com.startship.agent.generation"}}`
	containers, err := docker(ctx, nil, "container", "ls", "--all", "--filter", "label="+placementLabel,
		"--format", fields+` {{if eq (.Label "com.startship.agent.kind") "service"}}service{{else}}deployment{{end}} {{.State}}`)
	if err != nil {
		return Inventory{}, err
	}
	volumes, err := docker(ctx, nil, "volume", "ls", "--filter", "label="+placementLabel, "--format", fields+" volume")
	if err != nil {
		return Inventory{}, err
	}
	result := Inventory{Entries: []InventoryEntry{}}
	for line := range strings.SplitSeq(string(containers)+string(volumes), "\n") {
		if line == "" {
			continue
		}
		parts := strings.Fields(line)
		if len(parts) < 4 || len(parts) > 5 || !ValidID(parts[0]) || !ValidID(parts[1]) || len(result.Entries) == MaxInventory {
			return Inventory{}, errors.New("invalid or oversized Docker inventory")
		}
		generation, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil || generation < 1 {
			return Inventory{}, errors.New("invalid Docker inventory generation")
		}
		result.Entries = append(result.Entries, InventoryEntry{ID: parts[0], WorkspaceID: parts[1], Generation: generation,
			Kind: parts[3], Running: len(parts) == 5 && parts[4] == "running"})
	}
	return result, nil
}
