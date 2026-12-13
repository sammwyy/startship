# Backups

Service backups are written to a workspace **destination** outside Startship's database, so a fresh host can find and restore them without the original data directory.

## Destinations

- **S3-compatible** buckets (AWS S3, MinIO, R2, Ceph, …). Endpoints must use HTTPS unless `STARTSHIP_BACKUP_PRIVATE_ENDPOINTS=1` allows private addresses. Keys are encrypted at rest and never returned by the API, live topics, logs or MCP.
- **Local directories** under a root the operator lists in `STARTSHIP_BACKUP_LOCAL_ROOTS`. They share the host's failure domain and are labelled "same host" in the dashboard.

Each workspace writes under its own prefix. Every backup is a pair of objects:

```
<prefix>/<workspace>/<backup>/data.tar.gz
<prefix>/<workspace>/<backup>/manifest.json
```

The archive is uploaded and checked first; the manifest is published last, so a backup only exists once it is complete. The manifest is versioned, secret-free JSON with the archive SHA-256 digest, sizes, entry count, engine and version, consistency mode and timestamps.

## Policies and runs

A policy sets the destination, a cron schedule and timezone, retention (keep at least N copies, remove scheduled copies older than D days) and consistency (`paused` freezes the container while copying, `stopped` stops it). Pinned and manual backups are never removed by retention. Runs move through `queued → capturing → uploading → verifying → completed` and are retried with backoff on transient destination errors; a daemon restart resumes or fails them explicitly.

## Restore

A restore verifies the archive, unpacks it into a **new** volume, attaches it to the service and checks the service starts. The previous volume is kept until you **Keep** the restored data or **Roll back**. Restores require the same engine and version as the backup.

The host performing the restore needs temporary disk space for the compressed archive in addition to Docker volume space. For a local restore, the archive is staged and verified in the daemon's data directory before Docker extracts it.

## Recovering on a fresh host

1. Install Startship and create the workspace and an empty service with the same engine and version.
2. Add the same destination, then **Import** (or `startship backups import WORKSPACE DESTINATION`). Valid manifests are added to the catalog; invalid ones are reported and skipped.
3. Restore the imported backup into the new service.

Without any Startship server, `startship backups inspect FILE` verifies a downloaded bundle (or a directory holding `manifest.json` and `data.tar.gz`) and `startship backups unpack FILE DIR` extracts it safely: absolute paths, `..`, links escaping the target and oversized expansion are rejected.

Service backups are not control-plane backups. If you back up the control plane, preserve the data directory's `secrets.key` alongside its matching database snapshot. Keep the key in a protected, encrypted backup with access separate from the database backup. Restore the key with owner-only permissions before starting the daemon. Startship cannot recover encrypted credentials from a database snapshot without its original key, and replacing the key is not a supported rotation procedure.

## Permissions

| Permission | Allows |
| --- | --- |
| `backups.view` | See destinations (without credentials), policies, runs and restores |
| `backup_destinations.manage` | Add, edit, test and delete destinations |
| `backups.manage` | Run, verify, pin, delete and import backups; edit policies |
| `backups.restore` | Start, confirm and roll back restores |
| `backups.download` | Download backup bundles |

MCP tokens cannot download backups or manage destinations.
