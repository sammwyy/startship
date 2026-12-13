# Portable stack blueprints

Blueprints copy and reconcile Startship configuration between
workspaces or onto a fresh server. Export from **Blueprint** on a workspace's
Projects page or a project's overview. On the destination, open **Blueprint →
Import**, paste or upload the YAML, and preview the changes before applying.
When opened from a project, Import and Sync still target its workspace.

```sh
startship blueprint export --workspace "My Workspace" --output startship.yaml
startship blueprint validate --workspace Staging --prefix staging-
startship blueprint apply --workspace Staging --prefix staging- --secrets-file secrets.json
startship blueprint sync --workspace Staging --prefix staging- --dry-run
startship blueprint sync --workspace Staging --prefix staging- --secrets-file secrets.json
```

Use `--project NAME_OR_ID` instead of `--workspace` to export a single project
and its directly referenced services and volumes. Export writes YAML to stdout
by default. Validate/apply read `startship.yaml` by default; use `--file -` for
stdin. `--json` prints the validation or apply result as JSON.

The `startship.io/v1alpha1` manifest includes project source and build settings,
persistent environments, variable keys, service definitions, volume mounts,
service bindings and connections between included resources. It also supports
workspace domain coverage and grants, persistent environment access denies,
backup destinations and managed-service backup policies, recipe apps and
their routes, and project GitHub App repository bindings. References are
local to the file, not database IDs. Variable values, service credentials
and Git tokens are replaced by `${secret:KEY}` placeholders. Provide the keys
listed by validation in a local JSON object mapping keys to string values.
Keep that file private and out of version control. Repeatable
`--secret KEY=VALUE` flags also work, but can expose values in shell history
and process listings.

Apply recomputes the dry run inside a database transaction. The default
`--conflict fail` prevents writes if a name or external port is in use.
`--conflict skip` skips the conflicting resource and its dependents; it
never links new resources to an existing resource of the same name.
`--conflict rename` picks a free numeric suffix for colliding names and
updates references, but does not change external ports. Edit conflicting
ports in the YAML or choose Skip.

Choose **Sync existing resources** in the dashboard or use `blueprint sync`
to create missing resources and update matching resources in place. The
workspace and prefixed names determine matches; blueprint keys only link
resources within the file. Production environments match by their production
role; other persistent environments match by name. The diff shows creates,
updates, unchanged resources and conflicts without exposing secret values.
Existing placeholder values can be reused, or replaced by supplying values
explicitly. Resources omitted from the manifest are not pruned.

The API uses `POST /api/workspaces/{id}/blueprint/validate` for the diff and
`POST /api/workspaces/{id}/blueprint/apply` for reconciliation. Both accept
`{"yaml":"…","mode":"sync","prefix":"","secrets":{}}`. Requests without
`mode` retain the original import behavior and conflict strategies.

GitHub bindings require an already connected, active integration with access
to the named repository in the destination workspace. Access rules reference
usernames or roles already assigned at the destination. Local backup paths are
derived from the destination host's backup root; S3 access keys are redacted.

Blueprints do not deploy code or start workloads. Start imported managed
services and recipe apps explicitly and deploy projects when ready. Volumes
are created empty. Blueprints omit backup data and history, deployment history,
preview instances, environment routes to deployed containers, certificates,
agent placement, local source archives and GitHub App credentials. Review
commands and other free-form settings before sharing a manifest.

## Continuous GitOps

In **Workspace settings → GitOps**, choose a repository, branch and manifest
path, then enable reconciliation. Use a Git URL allowed by the platform's Git
source policy or select a repository accessible through this workspace's
GitHub App connection. GitOps is off by default. The default branch is
`main`, the default path is `startship.yaml`, and the default interval is
five minutes (configurable from one minute to one day).

- **Detect drift only** is the default. It compares the manifest with current
  workspace state without making changes.
- **Apply changes automatically** runs the same sync as `blueprint sync` when
  the comparison finds actionable drift. It creates and updates resources
  without pruning omissions or deploying workloads. Use a trusted repository
  and restrict who can push to the configured branch.

Every check compares against live state, even if the revision did not change.
Failures are retried with backoff. The settings tab shows the last revision,
check, success, drift counts and any errors. **Sync now** queues a check using
the configured mode; it never switches from detect to apply.

GitOps uses the configuring user's current workspace and resource permissions;
if those permissions are revoked, checks can no longer access or change those
resources. A suitably authorized user can save or enable the configuration to
take over. Changes are audited as GitOps system actions. Keep secret values
out of Git: existing blueprint secret placeholders can reuse Startship's
saved values, but manifests needing new secrets are blocked until those values
are available. Run a manual blueprint sync with a private secrets file when
bootstrapping such resources.

```sh
startship gitops set --workspace team --repo https://github.com/example/infra.git
startship gitops enable --workspace team
startship gitops sync --workspace team
startship gitops status --workspace team
startship gitops disable --workspace team
```

Use `--mode apply` when setting up automatic apply, or `--integration ID
--repository ID` instead of `--repo` to use a workspace GitHub App repository.
Configuration changes that authorize reconciliation require a signed-in user
or access via the local socket. The API uses
`GET|PUT|PATCH /api/workspaces/{id}/gitops` and
`POST /api/workspaces/{id}/gitops/sync`. PUT replaces configuration, PATCH
accepts an `enabled` boolean, and sync returns HTTP 202 when queued. The
dashboard receives status through the workspace-scoped `gitops` live topic.
