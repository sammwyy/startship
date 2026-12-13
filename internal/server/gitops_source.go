package server

import (
	"context"
	"errors"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func (a *Server) gitOpsRepository(workspace string, config gitOpsConfig) (githubSourceAccess, error) {
	var source githubSourceAccess
	err := a.store.DB.QueryRow(`SELECT i.installation_id,r.full_name FROM github_integrations i
		JOIN github_repositories r ON r.integration_id=i.id
		WHERE i.id=? AND i.workspace_id=? AND i.status='active' AND r.repository_id=? AND r.available=1`,
		config.IntegrationID, workspace, config.RepositoryID).Scan(&source.installation, &source.repository)
	if err != nil || !githubRepoName.MatchString(source.repository) {
		return source, errors.New("GitHub repository unavailable in this workspace")
	}
	source.repositoryID = config.RepositoryID
	return source, nil
}

func (a *Server) validateGitOpsConfig(ctx context.Context, workspace string, config gitOpsConfig) error {
	if config.Mode != "detect" && config.Mode != "apply" {
		return errors.New("mode must be detect or apply")
	}
	if config.IntervalSeconds < gitOpsMinInterval || config.IntervalSeconds > gitOpsMaxInterval {
		return errors.New("interval must be between 60 and 86400 seconds")
	}
	if !validGitOpsPath(config.Path) {
		return errors.New("manifest path must be a clean repository-relative path")
	}
	if len(config.Branch) > 255 || strings.ContainsAny(config.Branch, "\x00\r\n\t") ||
		exec.CommandContext(ctx, "git", "check-ref-format", "refs/heads/"+config.Branch).Run() != nil {
		return errors.New("invalid branch name")
	}
	if config.IntegrationID != "" || config.RepositoryID != 0 {
		if config.RepositoryURL != "" || config.IntegrationID == "" || config.RepositoryID <= 0 {
			return errors.New("provide a repository URL or a GitHub integration and repository")
		}
		_, err := a.gitOpsRepository(workspace, config)
		return err
	}
	remote, err := url.Parse(config.RepositoryURL)
	if err != nil || len(config.RepositoryURL) > 2048 || remote == nil || remote.Opaque != "" || remote.ForceQuery ||
		remote.RawQuery != "" || remote.Fragment != "" || remote.User != nil && (remote.Scheme != "ssh" || remote.User.String() != "git") ||
		a.validateGitSourceWithPolicy(config.RepositoryURL, a.platformPolicies().GitSource, false) != nil {
		return errors.New("use a Git repository URL allowed by platform policy, without embedded credentials")
	}
	return nil
}

func (a *Server) fetchGitOpsBlueprint(ctx context.Context, ws Record, config gitOpsConfig) (string, stackBlueprint, string) {
	var manifest stackBlueprint
	const fetchFailed = "Could not fetch the configured repository branch."
	remote := config.RepositoryURL
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_COUNT=0", "GIT_LITERAL_PATHSPECS=1"}
	args := []string{"-c", "http.followRedirects=false"}
	if config.IntegrationID != "" {
		src, err := a.gitOpsRepository(ws.ID, config)
		if err != nil {
			return "", manifest, "The GitHub repository is no longer available in this workspace."
		}
		app, err := a.githubApp()
		if err != nil {
			return "", manifest, fetchFailed
		}
		token, err := a.githubToken(ctx, app, src.installation, src.repositoryID)
		if err != nil {
			return "", manifest, fetchFailed
		}
		env = append(env, githubGitEnv(token)...)
		remote = githubCloneURL(src.repository)
	} else {
		connection, err := a.gitSourceConnection(remote)
		if err != nil {
			return "", manifest, "The repository is unavailable under the platform Git source policy."
		}
		env = append(env, connection.env...)
		args = append(args, connection.args()...)
	}
	if !a.platformPolicies().GitSource.AllowLocal {
		args = append(args, "-c", "protocol.file.allow=never")
	}
	dir, err := os.MkdirTemp(a.data, "gitops-")
	if err != nil {
		return "", manifest, fetchFailed
	}
	defer os.RemoveAll(dir)
	git := func(params ...string) (string, error) {
		cmd := exec.CommandContext(ctx, "git", append(args, params...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), env...)
		cmd.WaitDelay = time.Second
		out, err := cmd.Output()
		return string(out), err
	}
	if _, err := git("init", "--bare", "--quiet"); err != nil {
		return "", manifest, fetchFailed
	}
	if _, err := git("fetch", "--quiet", "--depth=1", "--no-tags", "--", remote, "refs/heads/"+config.Branch); err != nil {
		return "", manifest, fetchFailed
	}
	rawCommit, err := git("rev-parse", "--verify", "FETCH_HEAD^{commit}")
	commit := strings.TrimSpace(rawCommit)
	if err != nil || !githubSHA(commit) {
		return "", manifest, fetchFailed
	}
	object := commit + ":" + config.Path
	entry, err := git("ls-tree", "--full-tree", commit, "--", config.Path)
	if err != nil || !(strings.HasPrefix(entry, "100644 blob ") || strings.HasPrefix(entry, "100755 blob ")) {
		return commit, manifest, "The configured manifest is not a regular file at the repository path."
	}
	rawSize, err := git("cat-file", "-s", object)
	size, sizeErr := strconv.Atoi(strings.TrimSpace(rawSize))
	if err != nil || sizeErr != nil || size < 0 || size > 1<<20 {
		return commit, manifest, "The manifest is unreadable or exceeds 1 MiB."
	}
	data, err := git("cat-file", "blob", object)
	if err != nil {
		return commit, manifest, "Could not read the blueprint manifest."
	}
	manifest, err = parseBlueprint(data)
	if err != nil {
		return commit, manifest, "The manifest is not a valid StackBlueprint."
	}
	return commit, manifest, ""
}
