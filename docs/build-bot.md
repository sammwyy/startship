# Build Bot

In a workspace, open **Workflows → Build Bot** and select **New build project**. Build Bot clones a repository, runs shell jobs, and publishes files without creating a deployment or route.

- **Runs** shows build history and live logs. Use **Run build** to build the default branch, a different branch, or a tag.
- **Workflow** configures dashboard jobs or selects a workflow stored in the repository. Each job gets a fresh Linux Docker container on the control-plane host. Pick a Linux image with the tools you need, or choose a Windows cross-compilation image for Windows outputs. Native Windows and macOS runners are not supported.
- **Artifacts** lists published versions, downloadable files, SHA-256 and MD5 digests, and copyable URLs.
- **Settings** configures the source, automatic triggers, versioning, artifact access, and GitHub reporting.

Workspace managers configure jobs and trigger builds. Workspace-level project read access is required to view runs, logs, and private files. Only build repositories and images you trust. Jobs can access the network and ordinary environment variables are not a secret store. Avoid putting credentials in workflow settings or logging them from a build.

## Workflow definitions

Dashboard jobs accept a runner, optional image, shell steps, environment variables, and output globs such as `dist/**/*.zip`. Steps run in separate shells in the same working directory; filesystem changes survive between steps, shell variables do not.

For **startship.json**, add a `build_bot.tasks` array at the repository root:

```json
{
  "build_bot": {
    "tasks": [
      {
        "name": "Linux package",
        "runner": "custom",
        "image": "golang:1.26",
        "steps": ["go test ./...", "mkdir -p dist && go build -o dist/tool ./cmd/tool"],
        "env": { "CGO_ENABLED": "0" },
        "artifacts": ["dist/tool"]
      }
    ]
  }
}
```

The **GitHub Actions YAML** source supports a subset: independent jobs, simple `runs-on` or a one-axis runner matrix, literal workflow/job environment variables, and unconditional `sh` steps. An initial `actions/checkout@v4` or `@v5` step without inputs is optional; Build Bot checks out the source itself. Other actions, expressions, conditional steps, and job dependencies are not supported. The Build Bot trigger setting, not YAML's `on` block, controls scheduling.

```yaml
jobs:
  package:
    strategy:
      matrix:
        os: [ubuntu-24.04, ubuntu-22.04]
    runs-on: ${{ matrix.os }}
    steps:
      - run: sh ci/test.sh
```

Set `x-startship-artifacts` to a list of output globs under a YAML job to publish files. Names must be distinct across jobs after applying the path preservation setting.

## Triggers and versions

Use manual builds, pushes to the default branch, tag pushes, or both. GitHub App projects listen on the platform GitHub App's existing webhook. For an HTTPS GitHub repository without an App connection, configure the project-specific webhook URL and signing secret shown in Settings, with JSON payloads and push events.

Versions can use the triggered tag (or latest reachable tag, with a commit SHA fallback), the checked-out commit SHA, a trimmed file, the first capture group of a regex matched against a file, or a version supplied at manual trigger time. Versions must be single URL-safe segments.

For GitHub App repositories, optional Commit statuses report pending, success, or failure. To enable reporting, set **Commit statuses: Read and write** on the existing GitHub App. To publish to a tag's GitHub Release, also give the App **Contents: Read and write** and accept the permission update on its installation. Release assets use their basenames; they must be unique and Startship does not overwrite a different existing asset.

## Artifact URLs

`/artifacts/WORKSPACE_ID/PROJECT_ID/VERSION/FILE` serves files in the dashboard. The project and version URLs return JSON listings. Private artifacts require an authenticated session or an API-enabled Startship token that has workspace access. Public downloads require no account.

Startship computes SHA-256 and MD5 on all files; use SHA-256 for integrity verification. **Publish checksum** (`sha256_summary` in the API) adds a SHA-256 manifest that can be verified with `sha256sum -c checksum`. **Publish checksum.csv** (`md5_summary` in the API) adds a CSV with `path`, `sha256`, and `md5` columns. Both manifests cover every build output in the version, excluding the generated manifests themselves. Previously published versions keep their original filenames.

To serve Maven-style paths, publish the complete Maven repository layout and enable **Keep artifact directory structure**; use the version URL as the repository base. Build Bot does not generate Maven metadata or accept uploads on the artifact endpoint.

Versions are immutable: a build may republish byte-identical outputs, but different files require a new version. A run without output patterns can be used for tests only. A configured pattern set that matches no regular files fails the job.

## CLI

```sh
startship build-bot list WORKSPACE
startship build-bot create WORKSPACE project.json
startship build-bot update WORKSPACE PROJECT project.json
startship build-bot trigger WORKSPACE PROJECT --tag v1.2.3
startship build-bot runs WORKSPACE PROJECT
startship build-bot logs WORKSPACE PROJECT RUN_ID
startship build-bot artifacts WORKSPACE PROJECT
startship build-bot download WORKSPACE PROJECT v1.2.3 app.zip ./app.zip
```

`PROJECT` is the build project ID. The config file contains `name`, `git_url` (or `github` with `integration_id` and numeric `repository_id`), optional `branch`, and the `build_bot` object with settings and task definitions. Use `build-bot show` to examine a project's configuration and `--json` for machine-readable output. Do not share a configuration containing a webhook signing secret.
