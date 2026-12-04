# Environments and deployment history

Each project gets a Production environment. Add Development, Staging, or any custom target from the dashboard's Environment page or [the CLI](cli.md#environments-and-deployment-history). Use the environment selector to switch targets without changing projects. Branch previews remain separate from persistent targets.

Persistent targets share the project's source but can pin a branch or tag, use their own build/runtime variables and per-container resource limits, and deploy on matching branch pushes. Runtime secrets are write-only and versioned. Service bindings attach a workspace service to the selected target and require explicit acknowledgement that the service's credentials and data are shared. Deploy to apply changes; each target has its own release history and active deployment.

The read endpoints below require `project.view`. The API returns `404` for invisible projects or IDs outside the requested project or environment. Personal access tokens must include the project's workspace.

| GET endpoint | Response |
| --- | --- |
| `/api/projects/{project}/environments` | Array of project environments |
| `/api/projects/{project}/environments/{environment}` | One environment, addressed by ID |
| `/api/projects/{project}/environments/{environment}/deployments` | Page of deployment history with state, error code, generation, artifact ID, active flag, and observed outputs |
| `/api/projects/{project}/environments/{environment}/deployments/{deployment}` | One deployment with observed outputs, the sealed artifact manifest when available, and a redacted input snapshot |

The history endpoint returns `{"deployments":[...],"next_cursor":"..."}` in newest-first order. The default `limit` is 25; valid values are 1–100. Pass the returned `next_cursor` as `cursor` to fetch the next page. No cursor is returned on the last page. Snapshots expose environment variable names, never their values or hashes, Git credentials, or build and test commands.

Use [the CLI](cli.md#environments-and-deployment-history) with `--json` for the same response over HTTP or the local Unix socket.

Use `POST` on the environment collection to create a target, and `PATCH` or `DELETE` on a target to update or archive it. Use `GET` and `PUT` on `/inputs` to read and replace build/runtime variables; updates to target settings and inputs require the current environment `version`. Use `/secrets` for version metadata and `PUT` or `DELETE` on `/secrets/{name}` to write or revoke a secret. Use `GET` and `POST` on `/service-bindings` to list or create bindings, and `DELETE` on `/service-bindings/{binding}` to remove one. Deploy with `POST` on the target's deployment collection. Roll back with `POST` on a deployment's `/rollback` endpoint and `{"confirm_compatibility":true}`.

### Environment permissions

The Permissions tab and `GET,PUT /api/projects/{project}/environments/{environment}/access` manage deny-only restrictions. A PUT replaces the restrictions and takes the current `version` and a `denies` array of `subject_type` (`user` or `role`), `subject_id`, and `permission` objects. Rules apply to existing project or inherited assignments. They do not grant permissions or widen token scopes. The Platform Admin's interactive session retains emergency access; changes to policy are audited.

Promotion and configuration synchronization are not included in P1.

## Docker Compose

Compose requires the Docker Compose CLI plugin. The daemon image ships it; native installations report if the service user cannot find it. The system version endpoint reports the detected Compose version and availability. Standard deployments remain available without the plugin.

Choose Docker Compose in the project's Pipeline page. The daemon needs the Docker Compose plugin. Specify a repository-relative directory/file or let Startship detect `compose.yaml`, `compose.yml`, `docker-compose.yml`, or `docker-compose.yaml`. Select any profiles to enable, and optionally a service and declared `expose` port for HTTP routing. Validate against the selected target before deploying. The equivalent API endpoints are `GET`/`PUT /api/projects/{project}/strategy` and `POST /api/projects/{project}/strategy/compose/validate`.

Each persistent environment runs a separate Compose project with its own containers, networks, and named volumes. Host port publication, privileged containers, host namespaces, external Compose resources, and writable bind mounts are not supported. Use a Startship domain to route HTTP to the configured service, and the deployment and container logs to inspect builds, deployment progress, and runtime output.

Compose updates run in place. Rollback reuses the earlier release's saved configuration and local image IDs, not the latest branch or tags. Named volumes are retained and their data is **not** rolled back; confirm data compatibility before restoring an earlier release.
