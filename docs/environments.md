# Environments and deployment history

Each project gets a Production environment. Add Development, Staging, or any custom target from the dashboard's Environment page or [the CLI](cli.md#environments-and-deployment-history). Use the environment selector to switch targets without changing projects. Branch previews remain separate from persistent targets.

Persistent targets share the project's source but can pin a branch or tag, use their own build/runtime variables and per-container resource limits, and deploy on matching branch pushes. Runtime secrets are write-only and versioned. Service bindings attach a workspace service to the selected target and require explicit acknowledgement that the service's credentials and data are shared. Deploy to apply changes; each target has its own release history and active deployment.

## Workspace Env Groups and Environment Diff

Workspace managers create named groups in **Workspace → Env Groups**, add or
paste `.env` assignments, and see which environments inherit them. Values use
the same on-disk encryption key as environment secrets. The group view masks
values by default; only workspace managers can explicitly reveal a value.
In **Project → Environment → Variables**, attach groups in order of increasing
precedence. An explicit build or runtime value overrides the group value in its
own scope; runtime secrets override inherited runtime values. A deployment takes
an encrypted snapshot, so editing, rotating, or unlinking a group never starts a
deployment or changes a running container. Choose a clean deployment if a build
input changed.

Only attach a group to environments whose source code and operators you trust:
builds and containers can read attached variables. Repository Dockerfiles must
declare the relevant `ARG` names. Build tooling can embed variables in images
and outputs; don't put credentials in files you publish from a build.

Use **Compare** in the Variables tab to see missing and different effective inputs
side by side. **Sync missing** copies keys from source to target without replacing
target values. A copied secret is encrypted and independent of its source.
Copying secrets requires workspace management and permission to manage secrets
in both environments.

The API exposes workspace group CRUD at `/api/workspaces/{workspace}/env-groups`.
Read an individual group for masked keys and linked environments; use
`GET|PUT|DELETE /{group}/variables/{key}` to reveal, set, or unset a key, or
`POST /{group}/import` with `{"content":"KEY=value"}`.
Under `/api/projects/{project}/environments/{environment}`, use
`GET /env-groups` for ordered links and their override states,
`PUT|DELETE /env-groups/{group}` to attach or detach, and
`GET /diff?target={environment}` or `POST /diff/sync?target={environment}`
to compare or copy missing keys.

## Edge routing rules

Select an environment and open **Project → Domains → Routing Rules**. Rules apply live to that environment's connected domains; they do not create a route or require a redeployment. Editing requires permission to manage the environment.

- **Redirects** send a 301, 302, 307, or 308 response. The target can be a path or an absolute HTTP(S) URL with a fixed host. Opt in to preserve the incoming query string.
- **Rewrites** change the path sent to the app without changing the browser's URL or selecting another route. Use a target starting with `/`. The incoming query string is preserved.
- **Response Headers** can set, append, or remove headers on the response from the selected app or static site.

Rules match the original request path, not its query string. An exact match uses the whole path; a prefix matches a path and its subpaths. A wildcard contains one `*`, captured as `$1` for use in a redirect or rewrite target. The first matching redirect or rewrite wins in saved order. Header rules can accumulate, but are not applied to an edge redirect.

Use **Rule Tester** to evaluate a path (optionally with a query string) against saved rules without contacting your app. It shows the rule result, not whether the request will pass access policies or receive a successful app response. See [routing commands](cli.md#edge-routing-rules) to list, test, or edit rules from a terminal.

## Deployment protection

In **Project → Environment → Deployment protection**, choose the selected
persistent environment or **All Branch Previews**. The policies are independent,
default to **Off**, and apply to visitor traffic on the Startship router without a
redeploy. They do not protect container ports or other ways to reach an application
directly. Access via the CLI or dashboard is not affected.

- **Password** stores a bcrypt hash. Visitors unlock each route with a signed,
  HTTP-only cookie that lasts up to 12 hours. Rotate a password by entering a new
  one; switching away from Password clears it.
- **Startship Login** requires a browser session and project access, including
  environment visibility. Configure the public dashboard origin with
  `STARTSHIP_PROTECTION_DASHBOARD_URL` (for example, `https://dashboard.example.com`)
  if Startship is not already hosted at a dedicated `STARTSHIP_DASHBOARD_DOMAIN`.
  Active dashboard sessions and permissions are rechecked on subsequent visits.

Use HTTPS on the dashboard and the deployment routes; applications that do not
trust each other should not share a browser origin. Saving a policy or restarting
the daemon invalidates unlock cookies. After enabling protection on an existing
public deployment, purge any cached content serving traffic outside Startship.

For CI or webhooks, generate a random token (e.g. `openssl rand -hex 32`). Send
it as an `x-startship-protection-bypass` header or query parameter. Prefer the
header to avoid exposing it in browser history and intermediary URL logs; the
router removes it before forwarding the request. Neither the token nor password
can be retrieved after saving. Public paths match the incoming URL path before
any route-prefix stripping, for example exact `/health` or prefix
`/api/webhooks/*` and `/.well-known/*`. Public paths are accessible to everyone.
Neither option bypasses firewall rules or maintenance mode.

Use `startship protection status` or `startship protection set` for CLI access.
The management API exposes GET and PUT at
`/api/projects/{project}/environments/{environment}/protection` and
`/api/projects/{project}/previews/protection`.

## Environment and deployment API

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

## Promotion and configuration sync

On the destination's **Deployments** page, choose a source environment and a sealed deployment. Promotion uses the same images or static files without cloning or rebuilding. The destination supplies runtime variables, secret versions, service bindings, routes, resource limits and hooks; normal deploy permission is required, and Production additionally requires `environment.promote`. Preview artifacts cannot be promoted. A mismatch in build inputs, strategy or platform returns `promotion_requires_build`. Opt in to a clearly separate build using the destination ref if that is the intended recovery.

`POST /promotions` takes `source_environment_id`, `source_deployment_id`, and optional `rebuild_if_incompatible`. The accepted response includes a deployment ID and a `Location` for its status. The optional `Idempotency-Key` matches repeated requests from the same actor and workspace.

In **Environment**, preview configuration changes from another persistent target before applying. Sync adds or updates explicitly configured non-secret build and runtime variables. Destination-only variables, refs, policies, secrets, routes and service bindings stay in place. Sync doesn't start a deployment. `POST /config-sync/preview` takes `source_environment_id` and returns the diff and both versions. Send `source_environment_id`, `source_version`, and `target_version` to `POST /config-sync`. A stale preview returns `409`.

```sh
startship --json config sync api --from Staging --to Production
startship config sync api --from Staging --to Production --apply 5 3
startship promote api --from Staging --to Production --release RELEASE_ID --confirm --wait
```

## Deployment lifecycle hooks

Manage hooks in **Pipeline** for a persistent environment. The daemon snapshots hooks at enqueue and runs them once per deployment, in phase and order, not once per container:

- **Pre-deploy** runs checks after all build outputs have passed their tests.
- **Release** blocks runtime startup and activation. Use migrations that are compatible with the old application while it still serves traffic.
- **Post-deploy** runs after activation. A failure is a warning, not a rollback.

A hook runs in a temporary non-root container without host mounts, a Docker socket, or the project's runtime network. Use a candidate output (a Compose service name or standard output root), or provide an explicit registry image pinned by a SHA-256 digest. Static-only releases need an explicit image. Configure argv as an executable and arguments, one per line. Hooks get target non-secret runtime variables and only the environment secrets or service aliases explicitly listed. Hook environment values must be single-line. Logs are bounded and redact exact configured values; don't print secrets or transform them into output. Service-bound hooks serialize access to the same bound service. There is no network when no service is selected.

In **Deployments**, inspect the hook phase, attempt, exit status, logs and operator decisions. A nonzero exit or timeout blocks activation for pre-deploy and release hooks. Only hooks declared idempotent can be manually retried, and the retry retains `STARTSHIP_HOOK_KEY` across attempts. A daemon interruption after a hook may have started records an unknown result. Once the executor has been fenced, an authorized operator must attest completion or abandon the run. Verify data before deciding: application rollback never downgrades the database. Rollbacks use prior runtime inputs and do not replay mutation hooks; only checks explicitly opted in to rollback may run. Rehearse migrations and verify a separate off-host backup before making destructive changes.

Use `GET,PUT /hooks` with the environment version to manage specifications under `deployment_hooks.manage`. Inspect `GET /deployments/{deployment}/hook-runs`; get redacted output from `GET /deployments/{deployment}/hook-runs/{run}/logs` with `logs.view`. `POST .../{run}/retry` takes `{"confirm":true}`. `POST .../{run}/resolve` also takes `decision` equal to `attest_completed` or `abandon`. Overrides require both `deployment_hooks.retry` and `deploy` in the target.

```sh
startship --json hooks get api Production
startship hooks set api Production - < hooks.json
startship --json hooks runs api Production RELEASE_ID
startship hooks tail api Production RELEASE_ID RUN_ID --wait
startship hooks retry api Production RELEASE_ID RUN_ID --confirm
startship hooks resolve api Production RELEASE_ID RUN_ID attest_completed --confirm
```

## Canary rollouts (prototype)

Select a persistent environment and open **Deployments → Set up canary**. Build the current source or reuse a successful sealed release from that environment. The candidate starts alongside the stable release and must pass its readiness checks before it receives any traffic. This prototype supports local standard projects with matching application outputs, not Compose or remote-node placements. Both releases must be compatible with shared data, volumes, and services.

Start at **0%** to keep ordinary traffic on stable, or choose a canary weight up to **100%**. Sticky assignment uses the `__startship_canary` session cookie to keep a browser in the same traffic bucket. If QA override is enabled, any request passing the router's normal firewall and protection checks can set `x-startship-release: canary` or `x-startship-release: stable` to supersede the split. Leave it off unless QA needs it. Routed rollout responses are marked private and non-cacheable.

The comparison shows request counts, 5xx rates, and histogram-estimated p95 latency for both variants since the current rollout started (or the daemon last restarted). QA requests count toward the comparison and guardrail. Optional auto-rollback aborts the canary if its cumulative 5xx percentage exceeds the configured threshold after the minimum number of canary requests. **Promote canary** switches the environment to the candidate release without another build; **Abort canary** returns all traffic to stable and removes the candidate containers. Resolve the rollout before deploying a different release to the same environment.

```sh
startship canary start my-project --environment Staging --weight 0 --header-override
startship canary set-weight my-project --environment Staging --weight 15
startship canary configure my-project --environment Staging --sticky --max-5xx 5 --min-requests 100
startship canary status my-project --environment Staging
startship canary promote my-project --environment Staging
# Or, instead of promoting:
startship canary abort my-project --environment Staging
```

Omit `--environment` for Production. Use `--source RELEASE_ID` with `start` to reuse a sealed release, and `configure --no-guardrail` to turn off auto-rollback.

## Resource limits and OOM guard (prototype)

Each persistent environment can set its own memory (MiB), CPU (cores), and process (PIDs) limit under **Environment → Resources**. The limits are opt-in: an empty field keeps the platform default from `STARTSHIP_APP_MEMORY`, `STARTSHIP_APP_CPUS`, and `STARTSHIP_APP_PIDS` for standard deployments and leaves Compose services unlimited. Set a platform default to `0` to make it unlimited. New limits apply on the next deploy, to every app and test container in the environment (as Compose `mem_limit`, `cpus`, and `pids_limit`).

```sh
startship limits get my-project --environment Staging
startship limits set my-project --environment Staging --memory 1g --cpus 1.5 --pids 256
startship limits clear my-project --environment Staging --pids
startship limits clear my-project --environment Staging
```

The API is `GET`, `PUT`, and `DELETE /api/projects/{project}/environments/{environment}/limits`. `PUT` changes only the supplied `memory_mb`, `cpus`, and `pids_limit` fields (`0` clears one) and accepts the environment `version` for optimistic concurrency. Memory must be at least 6 MiB and PIDs at least 16.

Startship watches the local Docker daemon and records a container whose state reports `OOMKilled` when it stops. **Containers** shows the kill and live CPU, memory, and process usage against the limits; **Deployments** marks the affected release; **Resources** lists the 200 most recent kills for the project. Select **Container out of memory** (`container.oom_killed`) on a workspace notification channel to receive webhook, Slack, or Discord messages. Containers on remote agents are not watched yet.

## Docker Compose

Compose requires the Docker Compose CLI plugin. The daemon image ships it; native installations report if the service user cannot find it. The system version endpoint reports the detected Compose version and availability. Standard deployments remain available without the plugin.

Choose Docker Compose in the project's Pipeline page. The daemon needs the Docker Compose plugin. Specify a repository-relative directory/file or let Startship detect `compose.yaml`, `compose.yml`, `docker-compose.yml`, or `docker-compose.yaml`. Select any profiles to enable, and optionally a service and declared `expose` port for HTTP routing. Validate against the selected target before deploying. The equivalent API endpoints are `GET`/`PUT /api/projects/{project}/strategy` and `POST /api/projects/{project}/strategy/compose/validate`.

Each persistent environment runs a separate Compose project with its own containers, networks, and named volumes. Host port publication, privileged containers, host namespaces, external Compose resources, and writable bind mounts are not supported. Use a Startship domain to route HTTP to the configured service, and the deployment and container logs to inspect builds, deployment progress, and runtime output.

Compose updates run in place. Rollback reuses the earlier release's saved configuration and local image IDs, not the latest branch or tags. Named volumes are retained and their data is **not** rolled back; confirm data compatibility before restoring an earlier release.
