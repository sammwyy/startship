# Environments and deployment history

Each project gets a Production environment. Branch previews have separate environments and deployment histories.

All endpoints below are read-only and require `project.view`. The API returns `404` for invisible projects or IDs outside the requested project or environment. Personal access tokens must include the project's workspace.

| GET endpoint | Response |
| --- | --- |
| `/api/projects/{project}/environments` | Array of project environments |
| `/api/projects/{project}/environments/{environment}` | One environment, addressed by ID |
| `/api/projects/{project}/environments/{environment}/deployments` | Page of deployment history with state, error code, generation, artifact ID, active flag, and observed outputs |
| `/api/projects/{project}/environments/{environment}/deployments/{deployment}` | One deployment with observed outputs, the sealed artifact manifest when available, and a redacted input snapshot |

The history endpoint returns `{"deployments":[...],"next_cursor":"..."}` in newest-first order. The default `limit` is 25; valid values are 1–100. Pass the returned `next_cursor` as `cursor` to fetch the next page. No cursor is returned on the last page. Snapshots expose environment variable names, never their values or hashes, Git credentials, or build and test commands.

Use [the CLI](cli.md#environments-and-deployment-history) with `--json` for the same response over HTTP or the local Unix socket.
