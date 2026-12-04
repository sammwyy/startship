package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const telemetryHistorySize = 60

type hostCapacity struct {
	Used  uint64 `json:"used_bytes"`
	Total uint64 `json:"total_bytes"`
}

type telemetryPoint struct {
	At     time.Time     `json:"at"`
	CPU    *float64      `json:"cpu_percent"`
	Memory *hostCapacity `json:"memory"`
	Disk   *hostCapacity `json:"disk"`
}

type dockerStorage struct {
	Type        string `json:"type"`
	Size        uint64 `json:"size_bytes"`
	Reclaimable uint64 `json:"reclaimable_bytes"`
}

type telemetryContainer struct {
	Name      string  `json:"name"`
	Owner     string  `json:"owner"`
	OwnerType string  `json:"owner_type"`
	CPU       float64 `json:"cpu_percent"`
	Memory    uint64  `json:"memory_bytes"`
}

type telemetryDocker struct {
	At           time.Time            `json:"at"`
	Storage      []dockerStorage      `json:"storage"`
	BuilderCache *dockerStorage       `json:"builder_cache"`
	Containers   []telemetryContainer `json:"containers"`
}

type telemetrySnapshot struct {
	DiskPath string           `json:"disk_path"`
	History  []telemetryPoint `json:"history"`
	Docker   *telemetryDocker `json:"docker"`
}

type hostTelemetry struct {
	root      string
	mu        sync.Mutex
	watchers  int
	stop      context.CancelFunc
	refresh   chan struct{}
	history   []telemetryPoint
	docker    *telemetryDocker
	runDocker func(context.Context, ...string) ([]byte, error)
	prune     sync.Mutex
}

func (t *hostTelemetry) snapshot() telemetrySnapshot {
	t.mu.Lock()
	defer t.mu.Unlock()
	return telemetrySnapshot{DiskPath: t.root, History: append([]telemetryPoint{}, t.history...), Docker: t.docker}
}

func (a *Server) subscribeTelemetry() context.CancelFunc {
	t := &a.telemetry
	t.mu.Lock()
	t.watchers++
	if t.stop == nil {
		a.startTelemetry()
	}
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.watchers--
		if t.watchers == 0 {
			t.stop()
		}
	}
}

func (a *Server) startTelemetry() {
	t := &a.telemetry
	ctx, cancel := context.WithCancel(context.Background())
	t.stop = cancel
	t.refresh = make(chan struct{}, 1)
	go func(refresh <-chan struct{}) {
		a.sampleTelemetry(ctx, refresh)
		t.mu.Lock()
		defer t.mu.Unlock()
		t.stop, t.refresh = nil, nil
		if t.watchers > 0 {
			a.startTelemetry()
		}
	}(t.refresh)
}

func (t *hostTelemetry) refreshDocker() {
	t.mu.Lock()
	defer t.mu.Unlock()
	select {
	case t.refresh <- struct{}{}:
	default:
	}
}

func (a *Server) sampleTelemetry(ctx context.Context, refresh <-chan struct{}) {
	t := &a.telemetry
	hostTick := time.NewTicker(2 * time.Second)
	defer hostTick.Stop()
	dockerTick := time.NewTicker(20 * time.Second)
	defer dockerTick.Stop()
	notify := func() { a.live.publish(liveEvent{changeKey: "system_telemetry"}) }
	var last cpuTimes
	hostSample := func() {
		point, cpu := readHostTelemetry(t.root, last)
		last = cpu
		t.mu.Lock()
		if len(t.history) == telemetryHistorySize {
			copy(t.history, t.history[1:])
			t.history = t.history[:telemetryHistorySize-1]
		}
		t.history = append(t.history, point)
		t.mu.Unlock()
		notify()
	}
	results := make(chan telemetryDocker, 1)
	sampling, pending := false, false
	startDocker := func() {
		if sampling {
			pending = true
			return
		}
		sampling, pending = true, false
		go func() { results <- a.readDockerTelemetry(ctx) }()
	}
	if ctx.Err() != nil {
		return
	}
	hostSample()
	startDocker()
	for {
		select {
		case <-ctx.Done():
			if sampling {
				<-results
			}
			return
		case <-hostTick.C:
			hostSample()
		case <-dockerTick.C:
			startDocker()
		case <-refresh:
			startDocker()
		case result := <-results:
			sampling = false
			t.mu.Lock()
			t.docker = &result
			t.mu.Unlock()
			notify()
			if pending && ctx.Err() == nil {
				startDocker()
			}
		}
	}
}

type cpuTimes struct{ total, idle uint64 }

func parseHostCPU(data []byte) cpuTimes {
	line, _, _ := strings.Cut(string(data), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTimes{}
	}
	var times cpuTimes
	for i, field := range fields[1:min(len(fields), 9)] {
		value, err := strconv.ParseUint(field, 10, 64)
		if err != nil {
			return cpuTimes{}
		}
		times.total += value
		if i == 3 || i == 4 {
			times.idle += value
		}
	}
	return times
}

func parseHostMemory(data []byte) *hostCapacity {
	var total, available uint64
	valid := false
	for _, line := range strings.Split(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[2] != "kB" {
			continue
		}
		switch fields[0] {
		case "MemTotal:":
			total, _ = strconv.ParseUint(fields[1], 10, 54)
		case "MemAvailable:":
			var err error
			available, err = strconv.ParseUint(fields[1], 10, 54)
			valid = err == nil
		}
	}
	if total == 0 || !valid || available > total {
		return nil
	}
	return &hostCapacity{Used: (total - available) * 1024, Total: total * 1024}
}

func readHostTelemetry(root string, last cpuTimes) (telemetryPoint, cpuTimes) {
	result := telemetryPoint{At: time.Now().UTC()}
	stat, _ := os.ReadFile("/proc/stat")
	cpu := parseHostCPU(stat)
	if last.total > 0 && cpu.total > last.total && cpu.idle >= last.idle && cpu.idle-last.idle <= cpu.total-last.total {
		usage := 100 * (1 - float64(cpu.idle-last.idle)/float64(cpu.total-last.total))
		result.CPU = &usage
	}
	memory, _ := os.ReadFile("/proc/meminfo")
	result.Memory = parseHostMemory(memory)
	if root == "/" {
		if _, err := os.Stat("/.dockerenv"); err == nil {
			return result, cpu
		}
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(root, &fs) == nil && fs.Bsize > 0 && fs.Blocks > 0 && fs.Blocks >= fs.Bfree {
		result.Disk = &hostCapacity{Used: (fs.Blocks - fs.Bfree) * uint64(fs.Bsize), Total: fs.Blocks * uint64(fs.Bsize)}
	}
	return result, cpu
}

func (t *hostTelemetry) dockerCommand(ctx context.Context, args ...string) ([]byte, error) {
	if t.runDocker != nil {
		return t.runDocker(ctx, args...)
	}
	return exec.CommandContext(ctx, "docker", args...).Output()
}

func telemetryBytes(s string) (uint64, error) {
	n, err := memoryBytes(s)
	if err != nil || n < 0 || math.IsNaN(n) || n >= math.Exp2(64) {
		return 0, fmt.Errorf("invalid Docker byte count %q", s)
	}
	return uint64(math.Round(n)), nil
}

func parseDockerStorage(out []byte) ([]dockerStorage, error) {
	rows := []dockerStorage{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		var item struct{ Type, Size, Reclaimable string }
		if err := json.Unmarshal([]byte(line), &item); err != nil {
			return nil, err
		}
		size, err := telemetryBytes(item.Size)
		if err != nil {
			return nil, err
		}
		raw, _, _ := strings.Cut(item.Reclaimable, " (")
		reclaimable, err := telemetryBytes(raw)
		if err != nil {
			return nil, err
		}
		rows = append(rows, dockerStorage{Type: item.Type, Size: size, Reclaimable: reclaimable})
	}
	return rows, nil
}

func (a *Server) readDockerTelemetry(parent context.Context) telemetryDocker {
	result := telemetryDocker{At: time.Now().UTC()}
	var wg sync.WaitGroup
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		defer cancel()
		if out, err := a.telemetry.dockerCommand(ctx, "system", "df", "--format", "{{json .}}"); err == nil {
			result.Storage, _ = parseDockerStorage(out)
		}
	})
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		defer cancel()
		result.Containers, _ = a.readTelemetryContainers(ctx)
	})
	wg.Go(func() {
		ctx, cancel := context.WithTimeout(parent, 12*time.Second)
		defer cancel()
		result.BuilderCache = a.readBuilderCache(ctx)
	})
	wg.Wait()
	return result
}

func (a *Server) readBuilderCache(ctx context.Context) *dockerStorage {
	_, builders, err := a.telemetry.dockerBuilders(ctx)
	if err != nil {
		return nil
	}
	result := &dockerStorage{Type: "Project builder cache"}
	for _, b := range builders {
		if b.Driver != "docker-container" {
			continue
		}
		if b.Nodes[0].Status != "running" {
			return nil
		}
		out, err := a.telemetry.dockerCommand(ctx, "buildx", "du", "--builder", b.Name)
		if err != nil {
			return nil
		}
		total, err := dockerReportedBytes(out, "Total:")
		reclaimable, reclaimErr := dockerReportedBytes(out, "Reclaimable:")
		if err != nil || reclaimErr != nil {
			return nil
		}
		result.Size += total
		result.Reclaimable += reclaimable
	}
	return result
}

func (a *Server) readTelemetryContainers(ctx context.Context) ([]telemetryContainer, error) {
	rows := []telemetryContainer{}
	const format = `{{json .Names}}	{{json (.Label "startship.app")}}	{{json (.Label "startship.recipe-app")}}	{{json (.Label "startship.service")}}`
	out, err := a.telemetry.dockerCommand(ctx, "ps", "--filter", "label=startship.managed=true", "--format", format)
	if err != nil {
		return nil, err
	}
	owners := map[string]telemetryContainer{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) != 4 {
			continue
		}
		var name, projectApp, installedApp, service string
		for i, field := range []*string{&name, &projectApp, &installedApp, &service} {
			_ = json.Unmarshal([]byte(fields[i]), field)
		}
		if name == "" {
			continue
		}
		row := telemetryContainer{Name: name}
		switch {
		case projectApp != "":
			row.OwnerType, row.Owner = "Project", projectApp
			if app, err := a.store.Get(projectApp); err == nil && app.Kind == "apps" {
				row.Owner = app.ProjectID
				if project, err := a.store.Get(app.ProjectID); err == nil && project.Kind == "projects" {
					row.Owner = project.Name
				}
			}
		case installedApp != "":
			row.OwnerType, row.Owner = "App", installedApp
			if app, err := getResource[recipeApp](a, "recipe_apps", installedApp); err == nil {
				row.Owner = app.Name
			}
		case service != "":
			row.OwnerType, row.Owner = "Service", service
			if svc, err := getResource[Service](a, "services", service); err == nil {
				row.Owner = svc.Name
			}
		default:
			continue
		}
		owners[name] = row
	}
	if len(owners) == 0 {
		return rows, nil
	}
	args := []string{"stats", "--no-stream", "--format", "{{json .}}", "--"}
	for name := range owners {
		args = append(args, name)
	}
	sort.Strings(args[5:])
	out, err = a.telemetry.dockerCommand(ctx, args...)
	if err != nil {
		return nil, err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name, usage, err := parseContainerUsage([]byte(line))
		row, ok := owners[name]
		if err == nil && ok {
			row.CPU, row.Memory = usage.CPU, uint64(usage.Memory)
			rows = append(rows, row)
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].CPU != rows[j].CPU {
			return rows[i].CPU > rows[j].CPU
		}
		if rows[i].Memory != rows[j].Memory {
			return rows[i].Memory > rows[j].Memory
		}
		return rows[i].Name < rows[j].Name
	})
	return rows[:min(len(rows), 10)], nil
}
