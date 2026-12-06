package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/sammwyy/startship/internal/cron"
)

const (
	defaultCronTimeout = 300
	minCronTimeout     = 5
	maxCronTimeout     = 86400
	maxCronLogBytes    = 256 * 1024
)

var (
	errCronAlreadyRunning = errors.New("scheduled job is already running")
	errCronNoActiveImage  = errors.New("project has no active deployed container image")
)

type CronJob struct {
	ID                  string   `json:"id"`
	ProjectID           string   `json:"project_id"`
	Name                string   `json:"name"`
	Schedule            string   `json:"schedule"`
	ScheduleDescription string   `json:"schedule_description,omitempty"`
	Command             string   `json:"command"`
	ContainerID         string   `json:"container_id,omitempty"`
	ContainerName       string   `json:"container_name,omitempty"`
	Timezone            string   `json:"timezone"`
	TimeoutSeconds      int      `json:"timeout_seconds"`
	Enabled             bool     `json:"enabled"`
	NextRunAt           string   `json:"next_run_at,omitempty"`
	NextRunHuman        string   `json:"next_run_human,omitempty"`
	Running             bool     `json:"running"`
	LastRun             *CronRun `json:"last_run,omitempty"`
	CreatedAt           string   `json:"created_at"`
	UpdatedAt           string   `json:"updated_at"`
}

type CronRun struct {
	ID         string `json:"id"`
	JobID      string `json:"job_id"`
	JobName    string `json:"job_name,omitempty"`
	ProjectID  string `json:"project_id"`
	Trigger    string `json:"trigger"`
	Status     string `json:"status"`
	ExitCode   *int   `json:"exit_code,omitempty"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	DurationMS int64  `json:"duration_ms"`
	Image      string `json:"image,omitempty"`
	Command    string `json:"command,omitempty"`
	Error      string `json:"error,omitempty"`
	Log        string `json:"log,omitempty"`
}

type CronContainerOption struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Image string `json:"image,omitempty"`
}

type CronSnapshot struct {
	Jobs           []CronJob             `json:"jobs"`
	Runs           []CronRun             `json:"runs"`
	Containers     []CronContainerOption `json:"containers"`
	ActiveImage    string                `json:"active_image,omitempty"`
	HasActiveImage bool                  `json:"has_active_image"`
	CanManage      bool                  `json:"can_manage"`
	CanRun         bool                  `json:"can_run"`
	// PausedByMaintenance is set while Production maintenance mode pauses scheduled runs.
	PausedByMaintenance bool `json:"paused_by_maintenance"`
}

type cronExecRequest struct {
	Project   Record
	App       Record
	Job       CronJob
	RunID     string
	Image     string
	Network   string
	Args      []string
	Container string
	Joins     []netJoin
}

type cronRuntime struct {
	mu         sync.Mutex
	running    map[string]context.CancelFunc
	lastMin    map[string]int64
	httpMinute int64
	run        func(ctx context.Context, req cronExecRequest, out io.Writer) (int, error)
}

func (a *Server) publishCron(projectID string) {
	a.live.publish(liveEvent{changeKey: "cron:" + projectID})
}

func (a *Server) publishCronRun(runID string) {
	a.live.publish(liveEvent{changeKey: "cron_run:" + runID})
}

func (a *Server) isCronJobRunning(jobID string) bool {
	a.cron.mu.Lock()
	defer a.cron.mu.Unlock()
	_, ok := a.cron.running[jobID]
	return ok
}

func (a *Server) recoverCronRuns() {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := a.store.DB.Exec(
		"UPDATE cron_runs SET status='failed', finished_at=?, error='interrupted by daemon restart' WHERE status='running'",
		now,
	)
	if err != nil {
		log.Printf("recover cron runs: %v", err)
	}
}

func (a *Server) watchCron(ctx context.Context) {
	a.recoverCronRuns()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			a.cron.mu.Lock()
			for _, cancel := range a.cron.running {
				cancel()
			}
			a.cron.mu.Unlock()
			return
		case now := <-ticker.C:
			a.tickCron(ctx, now)
			a.tickRepositoryCron(ctx, now)
		}
	}
}

func (a *Server) tickCron(ctx context.Context, now time.Time) {
	rows, err := a.store.DB.Query(
		"SELECT id,project_id,name,schedule,command,container_id,timezone,timeout_seconds,enabled,created_at,updated_at FROM cron_jobs WHERE enabled=1",
	)
	if err != nil {
		return
	}
	var jobs []CronJob
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err == nil {
			jobs = append(jobs, j)
		}
	}
	rows.Close()

	for _, job := range jobs {
		if ctx.Err() != nil {
			return
		}
		loc, err := time.LoadLocation(job.Timezone)
		if err != nil {
			loc = time.UTC
		}
		localNow := now.In(loc)
		sched, err := cron.Parse(job.Schedule)
		if err != nil || !sched.Matches(localNow) {
			continue
		}
		minuteKey := localNow.Truncate(time.Minute).Unix()
		a.cron.mu.Lock()
		if a.cron.lastMin == nil {
			a.cron.lastMin = map[string]int64{}
		}
		if a.cron.lastMin[job.ID] == minuteKey {
			a.cron.mu.Unlock()
			continue
		}
		if _, busy := a.cron.running[job.ID]; busy {
			a.cron.lastMin[job.ID] = minuteKey
			a.cron.mu.Unlock()
			continue
		}
		a.cron.lastMin[job.ID] = minuteKey
		a.cron.mu.Unlock()

		project, err := a.store.Get(job.ProjectID)
		if err != nil || project.Kind != "projects" {
			continue
		}
		if a.cronPausedByMaintenance(project.ID) {
			log.Printf("cron job %s (%s): skipped, paused by maintenance mode", job.ID, job.Name)
			continue
		}
		if _, err := a.triggerCronJob(ctx, project, job, "schedule"); err != nil && !errors.Is(err, errCronAlreadyRunning) {
			log.Printf("cron job %s (%s): %v", job.ID, job.Name, err)
		}
	}
}

func scanCronJob(s interface{ Scan(...any) error }) (CronJob, error) {
	var j CronJob
	var enabled int
	err := s.Scan(
		&j.ID, &j.ProjectID, &j.Name, &j.Schedule, &j.Command,
		&j.ContainerID, &j.Timezone, &j.TimeoutSeconds, &enabled,
		&j.CreatedAt, &j.UpdatedAt,
	)
	j.Enabled = enabled != 0
	return j, err
}

func scanCronRun(s interface{ Scan(...any) error }, withLog bool) (CronRun, error) {
	var r CronRun
	var exitCode sql.NullInt64
	var finishedAt sql.NullString
	var err error
	if withLog {
		err = s.Scan(
			&r.ID, &r.JobID, &r.ProjectID, &r.Trigger, &r.Status,
			&exitCode, &r.StartedAt, &finishedAt, &r.DurationMS,
			&r.Image, &r.Command, &r.Error, &r.Log,
		)
	} else {
		err = s.Scan(
			&r.ID, &r.JobID, &r.ProjectID, &r.Trigger, &r.Status,
			&exitCode, &r.StartedAt, &finishedAt, &r.DurationMS,
			&r.Image, &r.Command, &r.Error,
		)
	}
	if exitCode.Valid {
		v := int(exitCode.Int64)
		r.ExitCode = &v
	}
	if finishedAt.Valid {
		r.FinishedAt = finishedAt.String
	}
	return r, err
}

func (a *Server) decorateCronJob(job *CronJob, containerNames map[string]string, now time.Time) {
	if sched, err := cron.Parse(job.Schedule); err == nil {
		job.ScheduleDescription = sched.Describe()
		if job.Enabled {
			loc, err := time.LoadLocation(job.Timezone)
			if err != nil {
				loc = time.UTC
			}
			if next := sched.Next(now.In(loc)); !next.IsZero() {
				job.NextRunAt = next.UTC().Format(time.RFC3339)
				job.NextRunHuman = formatCronNextRun(next.Sub(now))
			}
		}
	}
	job.Running = a.isCronJobRunning(job.ID)
	if job.ContainerID != "" {
		job.ContainerName = containerNames[job.ContainerID]
	}
}

func formatCronNextRun(d time.Duration) string {
	if d <= 0 {
		return "now"
	}
	if d < time.Minute {
		return "in <1m"
	}
	mins := int(d.Minutes())
	days := mins / (60 * 24)
	hours := (mins % (60 * 24)) / 60
	remMins := mins % 60
	switch {
	case days > 0 && hours > 0:
		return fmt.Sprintf("in %dd %dh", days, hours)
	case days > 0:
		return fmt.Sprintf("in %dd", days)
	case hours > 0 && remMins > 0:
		return fmt.Sprintf("in %dh %dm", hours, remMins)
	case hours > 0:
		return fmt.Sprintf("in %dh", hours)
	default:
		return fmt.Sprintf("in %dm", remMins)
	}
}

func (a *Server) projectActiveContainers(project Record) ([]CronContainerOption, string) {
	var containers []CronContainerOption
	var primaryImage string
	appsByID := map[string]Record{}
	for _, app := range a.store.List("apps", "") {
		if app.ProjectID == project.ID {
			appsByID[app.ID] = app
		}
	}
	if project.Active != "" {
		if release, err := a.store.Get(project.Active); err == nil && release.Kind == "releases" {
			for _, depID := range release.ContainerReleases {
				d, err := a.store.Get(depID)
				if err != nil || d.StaticDir != "" || d.Image == "" {
					continue
				}
				app, ok := appsByID[d.AppID]
				name := d.AppID
				if ok && app.Name != "" {
					name = app.Name
				}
				containers = append(containers, CronContainerOption{ID: d.AppID, Name: name, Image: d.Image})
				if primaryImage == "" {
					primaryImage = d.Image
				}
			}
		}
	}
	if len(containers) == 0 {
		for _, app := range appsByID {
			img := ""
			if app.Active != "" {
				if d, err := a.store.Get(app.Active); err == nil && d.StaticDir == "" {
					img = d.Image
				}
			}
			containers = append(containers, CronContainerOption{ID: app.ID, Name: app.Name, Image: img})
			if primaryImage == "" && img != "" {
				primaryImage = img
			}
		}
	}
	sort.Slice(containers, func(i, j int) bool { return containers[i].Name < containers[j].Name })
	return containers, primaryImage
}

func (a *Server) resolveCronTarget(project Record, containerID string) (Record, string, error) {
	if project.Active != "" {
		if release, err := a.store.Get(project.Active); err == nil && release.Kind == "releases" && release.ProjectID == project.ID {
			for _, depID := range release.ContainerReleases {
				d, err := a.store.Get(depID)
				if err != nil {
					continue
				}
				if containerID != "" && d.AppID != containerID {
					continue
				}
				if d.StaticDir != "" || d.Image == "" {
					if containerID != "" {
						return Record{}, "", errors.New("selected container is static and has no runtime image")
					}
					continue
				}
				app, err := a.store.Get(d.AppID)
				if err != nil {
					continue
				}
				return app, d.Image, nil
			}
		}
	}
	apps := a.store.List("apps", "")
	sort.Slice(apps, func(i, j int) bool { return apps[i].Name < apps[j].Name })
	for _, app := range apps {
		if app.ProjectID != project.ID {
			continue
		}
		if containerID != "" && app.ID != containerID {
			continue
		}
		if app.Active == "" {
			continue
		}
		d, err := a.store.Get(app.Active)
		if err != nil {
			continue
		}
		if d.StaticDir != "" || d.Image == "" {
			if containerID != "" {
				return Record{}, "", errors.New("selected container is static and has no runtime image")
			}
			continue
		}
		return app, d.Image, nil
	}
	if containerID != "" {
		return Record{}, "", errors.New("selected container has no active deployed image")
	}
	return Record{}, "", errCronNoActiveImage
}

func (a *Server) cronCreateArgs(app Record, network, containerName string, job CronJob, runID, image string) []string {
	env := a.connectionEnv(Endpoint{"project", app.ProjectID})
	for k, v := range app.Env {
		env[k] = v
	}
	args := []string{
		"create",
		"--name", containerName,
		"--rm",
		"--network", network,
		"--network-alias", "cron-" + job.ID,
		"--memory", limitEnv("STARTSHIP_APP_MEMORY", "512m"),
		"--cpus", limitEnv("STARTSHIP_APP_CPUS", "1"),
		"--pids-limit", limitEnv("STARTSHIP_APP_PIDS", "512"),
		"--cap-drop", "ALL",
		"--cap-add", "CHOWN",
		"--cap-add", "SETUID",
		"--cap-add", "SETGID",
		"--cap-add", "NET_BIND_SERVICE",
		"--security-opt", "no-new-privileges",
		"--no-healthcheck",
		"--label", "startship.managed=true",
		"--label", "startship.cron=true",
		"--label", "startship.cron.job=" + job.ID,
		"--label", "startship.cron.run=" + runID,
		"--label", "startship.project=" + app.ProjectID,
	}
	if app.Port > 0 {
		args = append(args, "-e", fmt.Sprintf("PORT=%d", app.Port))
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		args = append(args, "-e", k+"="+env[k])
	}
	for _, v := range listResources[Volume](a, "volumes", "") {
		if v.ProjectID == app.ProjectID {
			args = append(args, "-v", volumeName(v.ID)+":"+v.MountPath)
		}
	}
	if externalEngine(app.Pipeline) {
		args = append(args, engineCommand(app.Pipeline, image, job.Command, app.Pipeline.Deploy.Image != "")...)
	} else {
		args = append(args, "--entrypoint", "/bin/sh", image, "-c", job.Command)
	}
	return args
}

type cronLogWriter struct {
	a         *Server
	runID     string
	mu        sync.Mutex
	length    int
	truncated bool
}

func (w *cronLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) == 0 {
		return 0, nil
	}
	if w.truncated {
		return len(p), nil
	}
	chunk := string(p)
	if w.length+len(chunk) > maxCronLogBytes {
		remaining := maxCronLogBytes - w.length
		if remaining < 0 {
			remaining = 0
		}
		chunk = chunk[:remaining] + "\n[output truncated at 256 KiB]\n"
		w.truncated = true
	}
	w.length += len(chunk)
	if w.a.live != nil {
		w.a.live.logMu.Lock()
		defer w.a.live.logMu.Unlock()
	}
	_, err := w.a.store.DB.Exec("UPDATE cron_runs SET log = log || ? WHERE id = ?", chunk, w.runID)
	if err == nil && w.a.live != nil {
		w.a.live.publish(liveEvent{id: "cron_run:" + w.runID, text: chunk, end: w.length})
	}
	return len(p), nil
}

func (a *Server) runCronContainer(ctx context.Context, req cronExecRequest, out io.Writer) (int, error) {
	if err := ensureNetwork(req.Network, io.Discard); err != nil {
		return -1, err
	}
	if err := command("", io.Discard, "docker", req.Args...); err != nil {
		return -1, err
	}
	defer func() {
		_ = exec.Command("docker", "rm", "-f", req.Container).Run()
	}()
	if err := a.joinWorkload(workload{Container: req.Container, Preview: true}, req.Joins); err != nil {
		return -1, err
	}
	cmd := exec.CommandContext(ctx, "docker", "start", "-a", req.Container)
	cmd.Stdout = out
	cmd.Stderr = out
	err := cmd.Run()
	if err == nil {
		return 0, nil
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		_ = exec.Command("docker", "rm", "-f", req.Container).Run()
		return -1, context.DeadlineExceeded
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), nil
	}
	return -1, err
}

func (a *Server) triggerCronJob(parentCtx context.Context, project Record, job CronJob, trigger string) (CronRun, error) {
	app, image, err := a.resolveCronTarget(project, job.ContainerID)
	if err != nil {
		if trigger == "schedule" {
			now := time.Now().UTC().Format(time.RFC3339)
			run := CronRun{
				ID:         randomID(),
				JobID:      job.ID,
				JobName:    job.Name,
				ProjectID:  project.ID,
				Trigger:    trigger,
				Status:     "failed",
				StartedAt:  now,
				FinishedAt: now,
				Command:    job.Command,
				Error:      err.Error(),
			}
			_, _ = a.store.DB.Exec(
				"INSERT INTO cron_runs(id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error,log) VALUES(?,?,?,?,?,NULL,?,?,0,'',?,?,'')",
				run.ID, run.JobID, run.ProjectID, run.Trigger, run.Status, run.StartedAt, run.FinishedAt, run.Command, run.Error,
			)
			a.publishCron(project.ID)
			return run, err
		}
		return CronRun{}, err
	}

	a.cron.mu.Lock()
	if a.cron.running == nil {
		a.cron.running = map[string]context.CancelFunc{}
	}
	if _, busy := a.cron.running[job.ID]; busy {
		a.cron.mu.Unlock()
		return CronRun{}, errCronAlreadyRunning
	}
	timeout := time.Duration(job.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = defaultCronTimeout * time.Second
	}
	runCtx, cancel := context.WithTimeout(parentCtx, timeout)
	a.cron.running[job.ID] = cancel
	a.cron.mu.Unlock()

	runID := randomID()
	started := time.Now().UTC()
	run := CronRun{
		ID:        runID,
		JobID:     job.ID,
		JobName:   job.Name,
		ProjectID: project.ID,
		Trigger:   trigger,
		Status:    "running",
		StartedAt: started.Format(time.RFC3339),
		Image:     image,
		Command:   job.Command,
	}
	if _, err := a.store.DB.Exec(
		"INSERT INTO cron_runs(id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error,log) VALUES(?,?,?,?,?,NULL,?,NULL,0,?,?,?,'')",
		run.ID, run.JobID, run.ProjectID, run.Trigger, run.Status, run.StartedAt, run.Image, run.Command, "",
	); err != nil {
		cancel()
		a.cron.mu.Lock()
		delete(a.cron.running, job.ID)
		a.cron.mu.Unlock()
		return CronRun{}, err
	}
	a.publishCron(project.ID)

	network := "startship-" + project.ID
	containerName := "startship-cron-" + runID
	req := cronExecRequest{
		Project:   project,
		App:       app,
		Job:       job,
		RunID:     runID,
		Image:     image,
		Network:   network,
		Args:      a.cronCreateArgs(app, network, containerName, job, runID, image),
		Container: containerName,
		Joins:     a.endpointJoins(Endpoint{"project", project.ID}),
	}

	go func() {
		defer func() {
			cancel()
			a.cron.mu.Lock()
			delete(a.cron.running, job.ID)
			a.cron.mu.Unlock()
			a.publishCron(project.ID)
			a.publishCronRun(runID)
		}()
		writer := &cronLogWriter{a: a, runID: runID}
		runner := a.cron.run
		if runner == nil {
			runner = a.runCronContainer
		}
		exitCode, runErr := runner(runCtx, req, writer)
		finished := time.Now().UTC()
		durationMS := finished.Sub(started).Milliseconds()
		status := "succeeded"
		errMsg := ""
		var exitArg any
		if errors.Is(runErr, context.DeadlineExceeded) {
			status = "timed_out"
			errMsg = fmt.Sprintf("timed out after %ds", job.TimeoutSeconds)
		} else if runErr != nil {
			status = "failed"
			errMsg = runErr.Error()
		} else {
			exitArg = exitCode
			if exitCode != 0 {
				status = "failed"
				errMsg = fmt.Sprintf("exited with code %d", exitCode)
			}
		}
		_, _ = a.store.DB.Exec(
			"UPDATE cron_runs SET status=?, exit_code=?, finished_at=?, duration_ms=?, error=? WHERE id=?",
			status, exitArg, finished.Format(time.RFC3339), durationMS, errMsg, runID,
		)
	}()

	return run, nil
}

func (a *Server) cronSnapshot(project Record, x *access) (CronSnapshot, error) {
	containers, primaryImage := a.projectActiveContainers(project)
	containerNames := map[string]string{}
	for _, c := range containers {
		containerNames[c.ID] = c.Name
	}
	now := time.Now().UTC()

	rows, err := a.store.DB.Query(
		"SELECT id,project_id,name,schedule,command,container_id,timezone,timeout_seconds,enabled,created_at,updated_at FROM cron_jobs WHERE project_id=? ORDER BY created_at ASC, rowid ASC",
		project.ID,
	)
	if err != nil {
		return CronSnapshot{}, err
	}
	jobs := []CronJob{}
	jobNames := map[string]string{}
	for rows.Next() {
		j, err := scanCronJob(rows)
		if err != nil {
			rows.Close()
			return CronSnapshot{}, err
		}
		a.decorateCronJob(&j, containerNames, now)
		jobNames[j.ID] = j.Name
		jobs = append(jobs, j)
	}
	rows.Close()

	runRows, err := a.store.DB.Query(
		"SELECT id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error FROM cron_runs WHERE project_id=? ORDER BY started_at DESC, rowid DESC LIMIT 60",
		project.ID,
	)
	if err != nil {
		return CronSnapshot{}, err
	}
	runs := []CronRun{}
	lastByJob := map[string]CronRun{}
	for runRows.Next() {
		r, err := scanCronRun(runRows, false)
		if err != nil {
			runRows.Close()
			return CronSnapshot{}, err
		}
		r.JobName = jobNames[r.JobID]
		runs = append(runs, r)
		if _, exists := lastByJob[r.JobID]; !exists {
			lastByJob[r.JobID] = r
		}
	}
	runRows.Close()

	for i := range jobs {
		if lr, ok := lastByJob[jobs[i].ID]; ok {
			copyRun := lr
			jobs[i].LastRun = &copyRun
		}
	}

	return CronSnapshot{
		Jobs:           jobs,
		Runs:           runs,
		Containers:     containers,
		ActiveImage:    primaryImage,
		HasActiveImage: primaryImage != "",
		CanManage:      x.canProduction(project, "project.settings"),
		CanRun:         x.productionAllows(project, "deploy") && (x.can(project, "deploy") || x.canProduction(project, "project.settings")),

		PausedByMaintenance: a.cronPausedByMaintenance(project.ID),
	}, nil
}

func (a *Server) getCronJob(projectID, jobID string) (CronJob, error) {
	row := a.store.DB.QueryRow(
		"SELECT id,project_id,name,schedule,command,container_id,timezone,timeout_seconds,enabled,created_at,updated_at FROM cron_jobs WHERE id=? AND project_id=?",
		jobID, projectID,
	)
	return scanCronJob(row)
}

func (a *Server) getCronRun(projectID, runID string, withLog bool) (CronRun, error) {
	q := "SELECT id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error FROM cron_runs WHERE id=? AND project_id=?"
	if withLog {
		q = "SELECT id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error,log FROM cron_runs WHERE id=? AND project_id=?"
	}
	r, err := scanCronRun(a.store.DB.QueryRow(q, runID, projectID), withLog)
	if err != nil {
		return CronRun{}, err
	}
	if j, err := a.getCronJob(projectID, r.JobID); err == nil {
		r.JobName = j.Name
	}
	return r, nil
}

type cronJobInput struct {
	Name           *string `json:"name"`
	Schedule       *string `json:"schedule"`
	Command        *string `json:"command"`
	ContainerID    *string `json:"container_id"`
	Timezone       *string `json:"timezone"`
	TimeoutSeconds *int    `json:"timeout_seconds"`
	Enabled        *bool   `json:"enabled"`
}

func (a *Server) validateCronJob(project Record, job *CronJob) error {
	job.Name = strings.TrimSpace(job.Name)
	if len(job.Name) < 1 || len(job.Name) > 80 {
		return errors.New("name must be between 1 and 80 characters")
	}
	job.Schedule = strings.TrimSpace(job.Schedule)
	if _, err := cron.Parse(job.Schedule); err != nil {
		return err
	}
	job.Command = strings.TrimSpace(job.Command)
	if len(job.Command) < 1 || len(job.Command) > 2048 {
		return errors.New("command must be between 1 and 2048 characters")
	}
	job.Timezone = strings.TrimSpace(job.Timezone)
	if job.Timezone == "" {
		job.Timezone = "UTC"
	}
	if _, err := time.LoadLocation(job.Timezone); err != nil {
		return fmt.Errorf("invalid timezone %q", job.Timezone)
	}
	if job.TimeoutSeconds == 0 {
		job.TimeoutSeconds = defaultCronTimeout
	}
	if job.TimeoutSeconds < minCronTimeout || job.TimeoutSeconds > maxCronTimeout {
		return fmt.Errorf("timeout_seconds must be between %d and %d", minCronTimeout, maxCronTimeout)
	}
	job.ContainerID = strings.TrimSpace(job.ContainerID)
	if job.ContainerID != "" {
		c, err := a.store.Get(job.ContainerID)
		if err != nil || c.Kind != "apps" || c.ProjectID != project.ID {
			return errors.New("container does not belong to this project")
		}
	}
	return nil
}

func (a *Server) projectCronAPI(w http.ResponseWriter, r *http.Request, project Record, x *access, uid string, rest []string) {
	// /api/projects/{id}/cron
	if len(rest) == 0 {
		switch r.Method {
		case "GET":
			if !x.can(project, "project.view") {
				forbidden(w)
				return
			}
			snap, err := a.cronSnapshot(project, x)
			if err != nil {
				fail(w, 500, "failed to load scheduled jobs")
				return
			}
			reply(w, 200, snap)
		case "POST":
			if !x.canProduction(project, "project.settings") {
				forbidden(w)
				return
			}
			var in cronJobInput
			if decode(w, r, &in) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			now := time.Now().UTC().Format(time.RFC3339)
			job := CronJob{
				ID:             randomID(),
				ProjectID:      project.ID,
				Timezone:       "UTC",
				TimeoutSeconds: defaultCronTimeout,
				Enabled:        true,
				CreatedAt:      now,
				UpdatedAt:      now,
			}
			if in.Name != nil {
				job.Name = *in.Name
			}
			if in.Schedule != nil {
				job.Schedule = *in.Schedule
			}
			if in.Command != nil {
				job.Command = *in.Command
			}
			if in.ContainerID != nil {
				job.ContainerID = *in.ContainerID
			}
			if in.Timezone != nil {
				job.Timezone = *in.Timezone
			}
			if in.TimeoutSeconds != nil {
				job.TimeoutSeconds = *in.TimeoutSeconds
			}
			if in.Enabled != nil {
				job.Enabled = *in.Enabled
			}
			if err := a.validateCronJob(project, &job); err != nil {
				fail(w, 400, err.Error())
				return
			}
			enabledInt := 0
			if job.Enabled {
				enabledInt = 1
			}
			if _, err := a.store.DB.Exec(
				"INSERT INTO cron_jobs(id,project_id,name,schedule,command,container_id,timezone,timeout_seconds,enabled,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)",
				job.ID, job.ProjectID, job.Name, job.Schedule, job.Command, job.ContainerID, job.Timezone, job.TimeoutSeconds, enabledInt, job.CreatedAt, job.UpdatedAt,
			); err != nil {
				fail(w, 500, "failed to create scheduled job")
				return
			}
			containers, _ := a.projectActiveContainers(project)
			names := map[string]string{}
			for _, c := range containers {
				names[c.ID] = c.Name
			}
			a.decorateCronJob(&job, names, time.Now().UTC())
			a.publishCron(project.ID)
			a.audit(r.Context(), uid, "cron.create", job.Name, scopeProject, project.ID, map[string]any{"job_id": job.ID, "schedule": job.Schedule})
			reply(w, 201, job)
		default:
			fail(w, 405, "method not allowed")
		}
		return
	}

	// /api/projects/{id}/cron/runs/{runId}
	if len(rest) == 2 && rest[0] == "runs" {
		if r.Method != "GET" {
			fail(w, 405, "method not allowed")
			return
		}
		if !x.canProduction(project, "logs.view") {
			forbidden(w)
			return
		}
		run, err := a.getCronRun(project.ID, rest[1], true)
		if err != nil {
			fail(w, 404, "run not found")
			return
		}
		reply(w, 200, run)
		return
	}

	// /api/projects/{id}/cron/{jobId}
	jobID := rest[0]
	job, err := a.getCronJob(project.ID, jobID)
	if err != nil {
		fail(w, 404, "scheduled job not found")
		return
	}

	if len(rest) == 1 {
		switch r.Method {
		case "GET":
			if !x.can(project, "project.view") {
				forbidden(w)
				return
			}
			containers, _ := a.projectActiveContainers(project)
			names := map[string]string{}
			for _, c := range containers {
				names[c.ID] = c.Name
			}
			a.decorateCronJob(&job, names, time.Now().UTC())
			reply(w, 200, job)
		case "PATCH":
			if !x.canProduction(project, "project.settings") {
				forbidden(w)
				return
			}
			var in cronJobInput
			if decode(w, r, &in) != nil {
				fail(w, 400, "invalid JSON")
				return
			}
			if in.Name != nil {
				job.Name = *in.Name
			}
			if in.Schedule != nil {
				job.Schedule = *in.Schedule
			}
			if in.Command != nil {
				job.Command = *in.Command
			}
			if in.ContainerID != nil {
				job.ContainerID = *in.ContainerID
			}
			if in.Timezone != nil {
				job.Timezone = *in.Timezone
			}
			if in.TimeoutSeconds != nil {
				job.TimeoutSeconds = *in.TimeoutSeconds
			}
			if in.Enabled != nil {
				job.Enabled = *in.Enabled
			}
			if err := a.validateCronJob(project, &job); err != nil {
				fail(w, 400, err.Error())
				return
			}
			job.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
			enabledInt := 0
			if job.Enabled {
				enabledInt = 1
			}
			if _, err := a.store.DB.Exec(
				"UPDATE cron_jobs SET name=?,schedule=?,command=?,container_id=?,timezone=?,timeout_seconds=?,enabled=?,updated_at=? WHERE id=? AND project_id=?",
				job.Name, job.Schedule, job.Command, job.ContainerID, job.Timezone, job.TimeoutSeconds, enabledInt, job.UpdatedAt, job.ID, project.ID,
			); err != nil {
				fail(w, 500, "failed to update scheduled job")
				return
			}
			containers, _ := a.projectActiveContainers(project)
			names := map[string]string{}
			for _, c := range containers {
				names[c.ID] = c.Name
			}
			a.decorateCronJob(&job, names, time.Now().UTC())
			a.publishCron(project.ID)
			a.audit(r.Context(), uid, "cron.update", job.Name, scopeProject, project.ID, map[string]any{"job_id": job.ID, "enabled": job.Enabled, "schedule": job.Schedule})
			reply(w, 200, job)
		case "DELETE":
			if !x.canProduction(project, "project.settings") {
				forbidden(w)
				return
			}
			a.cron.mu.Lock()
			if cancel, ok := a.cron.running[job.ID]; ok {
				cancel()
			}
			delete(a.cron.lastMin, job.ID)
			a.cron.mu.Unlock()
			if _, err := a.store.DB.Exec("DELETE FROM cron_jobs WHERE id=? AND project_id=?", job.ID, project.ID); err != nil {
				fail(w, 500, "failed to delete scheduled job")
				return
			}
			a.publishCron(project.ID)
			a.audit(r.Context(), uid, "cron.delete", job.Name, scopeProject, project.ID, map[string]any{"job_id": job.ID})
			reply(w, 200, map[string]bool{"deleted": true})
		default:
			fail(w, 405, "method not allowed")
		}
		return
	}

	// /api/projects/{id}/cron/{jobId}/run
	if len(rest) == 2 && rest[1] == "run" {
		if r.Method != "POST" {
			fail(w, 405, "method not allowed")
			return
		}
		if !x.productionAllows(project, "deploy") || !x.can(project, "deploy") && !x.canProduction(project, "project.settings") {
			forbidden(w)
			return
		}
		run, err := a.triggerCronJob(context.Background(), project, job, "manual")
		if err != nil {
			if errors.Is(err, errCronAlreadyRunning) || errors.Is(err, errCronNoActiveImage) {
				fail(w, 409, err.Error())
				return
			}
			fail(w, 400, err.Error())
			return
		}
		a.audit(r.Context(), uid, "cron.run", job.Name, scopeProject, project.ID, map[string]any{"job_id": job.ID, "run_id": run.ID})
		reply(w, 202, run)
		return
	}

	// /api/projects/{id}/cron/{jobId}/runs
	if len(rest) == 2 && rest[1] == "runs" {
		if r.Method != "GET" {
			fail(w, 405, "method not allowed")
			return
		}
		if !x.can(project, "project.view") {
			forbidden(w)
			return
		}
		rows, err := a.store.DB.Query(
			"SELECT id,job_id,project_id,trigger,status,exit_code,started_at,finished_at,duration_ms,image,command,error FROM cron_runs WHERE project_id=? AND job_id=? ORDER BY started_at DESC, rowid DESC LIMIT 50",
			project.ID, job.ID,
		)
		if err != nil {
			fail(w, 500, "failed to load runs")
			return
		}
		defer rows.Close()
		runs := []CronRun{}
		for rows.Next() {
			rr, err := scanCronRun(rows, false)
			if err == nil {
				rr.JobName = job.Name
				runs = append(runs, rr)
			}
		}
		reply(w, 200, runs)
		return
	}

	fail(w, 404, "not found")
}
