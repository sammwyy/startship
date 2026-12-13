# Operational recovery

Startship has a single control plane. Execution agents do not replicate its state, and Startship does not automatically fail over stateful workloads or replay interrupted deployments.

## Daemon crash or Docker outage

1. Check `journalctl -u startshipd -b` and the environment's deployment history. At startup, interrupted deployment work is marked failed; a previously committed release is not replaced by an unverified build. A hook whose outcome is unknown requires an [explicit operator decision](environments.md) before proceeding. Verify its external effects before retrying it.
2. If the daemon reports **Docker startup reconciliation deferred**, restore Docker and verify `docker version` reports a server from the daemon's runtime environment. The daemon retries startup reconciliation with backoff, refreshes IPs for discovered containers, and marks a runtime missing only when inspection confirms it is absent or no longer has an IP on its network. Docker connection failures alone do not mark existing deployments failed. The API can be available while container traffic is not.
3. Verify each affected route and service before triggering a new deployment. Use the known-good release or redeploy if the runtime really is gone. Existing native systemd installs may still have `Requires=docker.service`; when updating the unit, keep `After=network-online.target docker.service` but use `Wants=network-online.target docker.service` instead of the hard requirement, then run `systemctl daemon-reload`. The installer now creates units with this weaker dependency. A controller running inside Docker still depends on Docker to run its own container.

If an agent disconnects during deployment, short heartbeat gaps are tolerated. After the offline threshold (about one minute without a heartbeat), an unfinished candidate fails and Startship queues cleanup for the selected node rather than assuming the workload stopped. Check **System → Nodes** and restore the agent's connectivity; inspect and fence an unreachable host before reusing it or moving a stateful workload. Service and archive operations still use their command or caller deadlines. See [Execution agents](agents.md).

## Restore a service onto a clean host

1. Install Startship, create a workspace and an empty service with the backup's engine **and exact version**.
2. Add a destination pointing at the original backup directory or object-store prefix. Restore access using separately retained destination credentials. Import the manifests, then select the imported backup and explicitly choose the new service.
3. Check service health **and application data** before confirming. The previous volume is kept for rollback. If a restart interrupts the volume switch and the outcome is unknown, inspect the service and both volumes before confirming or rolling back. See [Backups](backups.md).

## Back up the control plane

Service backups do not restore Startship itself. Keep a consistent, access-controlled backup of:

- The PostgreSQL database, using a PostgreSQL backup such as `pg_dump` or a database-consistent snapshot. The systemd install uses the `startship-postgres` Docker volume, and Compose uses `startship-database`. Do not copy a live PostgreSQL data directory as an ordinary file backup.
- The matching database connection configuration and credentials. The installer keeps its password in `/etc/startship/database/password`; Compose keeps it in `startship-database-credentials`. See [Database](configuration.md#database) for the connection paths.
- The daemon data directory and configuration, including keys and the agent authority. For systemd, retain the TOML and service environment file; for Compose, retain `startship-data` and any local Compose overrides.
- Independent copies of critical workload data, including service backups and application volumes.

Rehearse recovery on a separate host with a daemon version compatible with the backed-up database schema. Keep a separate copy of the legacy `startship.db` file when upgrading from SQLite; PostgreSQL cannot restore from that file directly.

## Self-update, storage and TLS

- **Self-update:** Take consistent off-host backups before updating. Updates verify the binaries before replacement and do not move the data directory. If binary replacement or the restart command reports a failure, the updater attempts to restore previous binaries. Check the update status, verify `systemctl status startshipd` and the dashboard version, and start the previous version manually if needed. A successful restart command is not an application readiness check, and binary rollback does not roll back data migrations or guarantee recovery after power loss. Validate upgrades against a copy of real installation data before updating production.
- **Disk full or unwritable:** Check free bytes, inodes, mounts and the daemon user's permissions for the data directory and backup destination. Do not delete the database, Docker volumes or published backup objects to make room. Local backup writes use a staging file and publish the verified manifest last; a failed write does not replace an existing object. Free space or fix permissions, then retry and verify the backup.
- **Certificate issuance fails:** Inspect the certificate error and expiry. Check DNS, HTTP challenge reachability and the configured ACME directory and email. An existing still-valid certificate remains usable after renewal fails; expired certificates are not served. Interrupted issuance is retried, and managed renewals are checked hourly. Confirm the new expiry with a TLS client rather than assuming HTTP reachability proves HTTPS recovery.
