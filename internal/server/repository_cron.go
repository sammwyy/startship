package server

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"time"

	"github.com/sammwyy/startship/internal/cron"
	"github.com/sammwyy/startship/internal/pipeline"
)

var repositoryCronClient = &http.Client{
	Transport:     &http.Transport{DisableKeepAlives: true},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	Timeout:       30 * time.Second,
}

func (a *Server) tickRepositoryCron(ctx context.Context, now time.Time) {
	minute := now.Truncate(time.Minute).Unix()
	a.cron.mu.Lock()
	if minute == a.cron.httpMinute {
		a.cron.mu.Unlock()
		return
	}
	a.cron.httpMinute = minute
	a.cron.mu.Unlock()
	for _, project := range a.store.List("projects", "") {
		release, err := a.store.Get(project.Active)
		if err != nil || release.Status != "running" || project.Sleeping {
			continue
		}
		for _, id := range release.ContainerReleases {
			d, err := a.store.Get(id)
			if err != nil || d.Pipeline == nil || d.Status != "running" || d.Container == "" || d.Port < 1 || d.RemoteRuntime != "" {
				continue
			}
			var jobs []pipeline.HTTPJob
			for _, job := range d.Pipeline.Deploy.Cron {
				if schedule, err := cron.Parse(job.Schedule); err == nil && schedule.Matches(now.UTC()) {
					jobs = append(jobs, job)
				}
			}
			if len(jobs) == 0 || a.cronPausedByMaintenance(project.ID) {
				continue
			}
			go func() {
				ip, err := containerIP(d.Container, d.Network)
				if err != nil || net.ParseIP(ip) == nil {
					return
				}
				host := net.JoinHostPort(ip, fmt.Sprint(d.Port))
				for _, job := range jobs {
					if err := runRepositoryCron(ctx, repositoryCronClient, host, job.Path); err != nil && ctx.Err() == nil {
						log.Printf("repository HTTP cron for deployment %.12s: %v", d.ID, err)
					}
				}
			}()
		}
	}
}

func runRepositoryCron(ctx context.Context, client *http.Client, host, path string) error {
	target, err := url.ParseRequestURI(path)
	if err != nil || target.IsAbs() || target.Host != "" || len(target.Path) == 0 || target.Path[0] != '/' {
		return fmt.Errorf("invalid local cron path")
	}
	target.Scheme, target.Host = "http", host
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return fmt.Errorf("invalid HTTP cron request")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("could not reach the deployment")
	}
	resp.Body.Close()
	if resp.StatusCode >= http.StatusBadRequest {
		return fmt.Errorf("deployment returned HTTP %d", resp.StatusCode)
	}
	return nil
}
