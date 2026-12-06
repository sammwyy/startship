# Portable stack blueprints

Blueprints are an opt-in prototype for copying Startship configuration between
workspaces or onto a fresh server. Export from **Blueprint** on a workspace's
Projects page or a project's overview. On the destination, open **Blueprint →
Import**, paste or upload the YAML, and preview the changes before applying.
When opened from a project, Import still creates new resources in its workspace;
it does not modify that project.

```sh
startship blueprint export --workspace "My Workspace" --output startship.yaml
startship blueprint validate --workspace Staging --prefix staging-
startship blueprint apply --workspace Staging --prefix staging- --secrets-file secrets.json
```

Use `--project NAME_OR_ID` instead of `--workspace` to export a single project
and its directly referenced services and volumes. Export writes YAML to stdout
by default. Validate/apply read `startship.yaml` by default; use `--file -` for
stdin. `--json` prints the validation or apply result as JSON.

The `startship.io/v1alpha1` manifest includes project source and build settings,
persistent environments, variable keys, service definitions, volume mounts,
service bindings and connections between included resources. References are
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

Blueprints do not deploy code or start services. Start the imported managed
services explicitly and deploy projects when ready. Volumes are created empty.
There is no schema migration. Blueprints are not backups: they omit data,
deployment history, preview instances, domains, access policies, agent
placement, recipes, local source archives and GitHub App bindings. Reconnect
non-portable sources separately. Review commands and other free-form settings
before sharing a manifest; do not put credentials in commands or Git URLs.
