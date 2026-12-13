# Optional execution agents

Startship includes a local executor. Nothing in this guide is needed to deploy on the control-plane host.

An agent is a trusted Linux host with Docker on the local Unix socket. Agents initiate connections to one control plane; they do not listen on a Docker or agent administration port. Use dedicated nodes for workspaces that should not trust one another. Agent administrators can access their machine's workloads and runtime configuration.

## Add a dedicated worker

For two servers already in the same tailnet, use **System → Nodes → Agent listener**. Enable **Tailscale only**, choose the controller's detected MagicDNS name or Tailscale IPv4 address, and save. Allow the worker to reach the controller's listener port (8443 by default) in your tailnet grants/ACLs and host firewall. Do not publish that port on the public interface. The worker needs Linux on amd64 or arm64, Docker running on its local Unix socket, systemd, curl and standard core utilities. Both machines need kernel-mode Tailscale on `tailscale0`; userspace-only networking and IPv6-only tailnets are not supported.

Under **Add node**, enter the name and allowed workspaces. Run **Copy command** in a root shell on the worker, then paste **Copy invitation** into its hidden prompt. Do not paste the invitation into the shell itself, share it, or capture the prompt in a recording. The command verifies both the controller CA and installer digest before running the installer. The installer verifies the matching agent binary, generates the worker key locally, submits a CSR, and enables the systemd service. The invitation expires in five minutes and is consumed when the certificate is issued. If installation fails after certificate issuance, inspect the local state before retrying and revoke the unused node if needed.

The listener's network setting applies to all new invitations. In Tailscale-only mode the worker uses the detected controller IP for every connection, even when MagicDNS is used as its TLS name. It never switches to public networking; if Tailscale is down, reconnect waits for it to return. A changed controller IP requires a new invitation or reconfiguration. **Public URL** is a separate, explicit listener mode. Use a bare HTTPS URL that reaches the dedicated listener, not the dashboard address; put network access controls in front of it and use TLS passthrough, not TLS termination.

CLI equivalent on the controller:

```sh
startship nodes listener show
startship nodes listener tailscale :8443 https://controller.example.ts.net:8443 --yes
startship nodes add worker-01 my-workspace
```

The listener is off by default. Saved listener settings take precedence over flags and environment defaults. For a source build, build the matching worker binaries with `GOOS=linux GOARCH=amd64 go build -o /path/to/builds/startship-agent_linux_amd64 ./cmd/startship-agent` (and likewise with `arm64`) and set the controller's `STARTSHIP_AGENT_BUILD_DIR` to that trusted directory. Release controllers serve the published agents for their exact release after validating the release checksums.

Once the node is Ready, follow [Place a deployment](#place-a-deployment). The implicit local executor remains available.

## Manual enrollment (including v0.24.0)

On v0.24.0, set the following environment variables for `startshipd` and restart it. To restrict it to Tailscale on that release, set `STARTSHIP_AGENT_ADDR` to the controller's actual Tailscale IPv4 address and port (not `0.0.0.0`) and set `STARTSHIP_AGENT_URL` to the controller's MagicDNS name or Tailscale IP on that port. Restrict access with the host firewall and tailnet grants. That release does not detect Tailscale, bind workers to a Tailscale interface, generate a join command, or install the agent for you.

```sh
STARTSHIP_AGENT_ADDR=100.105.88.9:8443
STARTSHIP_AGENT_URL=https://controller.example.ts.net:8443
```

Replace the example IP and hostname with your controller's Tailscale values. The URL is the address the agents reach, with no path. Use TLS passthrough if a load balancer fronts that port; this listener uses its own certificate authority and must see the client certificate. Do not proxy it through the dashboard. Preserve the private `agents/authority.json` file in the Startship data directory across restarts. Losing the authority requires new enrollments.

## Install and enroll a node

Install the matching Linux `startship-agent_linux_amd64` or `startship-agent_linux_arm64` from the Startship release to `/usr/local/bin/startship-agent`. Verify the asset against the published checksum using a trusted release channel; for a source build use `go build -o startship-agent ./cmd/startship-agent`.

In **System → Nodes**, select **Add node** and check **Use manual enrollment JSON** (on v0.24.0, select **Enroll agent** instead). Name the node and select its allowed workspaces. Alternatively, run the CLI on the control plane:

```sh
umask 077
startship nodes enroll worker-01 my-workspace > enroll.json
```

Transfer the JSON to the agent host over an authenticated channel. It pins the control-plane identity and includes a one-time, 15-minute token. Do not send it through chat or paste it into a terminal command line. On the agent host:

```sh
chmod 600 enroll.json
startship-agent --enroll enroll.json
rm enroll.json
```

Run the agent as a service with access to local Docker. For example, put this unit at `/etc/systemd/system/startship-agent.service`:

```ini
[Unit]
Description=Startship execution agent
After=network-online.target docker.service
Wants=network-online.target
Requires=docker.service

[Service]
ExecStart=/usr/local/bin/startship-agent
Restart=on-failure
RestartSec=5
UMask=0077
StateDirectory=startship-agent
StateDirectoryMode=0700

[Install]
WantedBy=multi-user.target
```

Run `systemctl daemon-reload` and `systemctl enable --now startship-agent`. Keep the state directory at mode 0700. It contains the agent's private client key and durable command journal. The agent renews its one-day client certificate before expiry. Nodes that stay offline past certificate expiry need a new enrollment and manual reconciliation of retained workloads.

## Place a deployment

Under a project's **Environment**, select a persistent environment, then choose an authorized node under **Deployment placement**. Save and start a clean deployment. The equivalent commands are:

```sh
startship nodes list --json
startship placement options my-workspace --json
startship placement environment my-project Production --json
startship placement environment my-project Production NODE_ID 0
```

Pass the currently returned policy revision instead of `0` after the first save. Use `local` to explicitly target the local host. The current rollout supports one same-architecture Dockerfile container, the default HTTP readiness check, runtime environment variables and environment secrets, and regular-file build contexts up to 32 MiB. The controller checks out the source so Git credentials are not sent to the agent. Only a ready, positively observed release can receive edge traffic; the edge retains TLS and uses a mutually authenticated reverse connection with a fixed deployment/port allowlist.

Workspace Env Group Dockerfile build arguments require agent protocol 3. Compose, detected multi-container projects, standalone build inputs, hooks, previews, retained-artifact redeploy/rollback, network attachments, and direct agent files and terminals are not supported for agent deployments. Keep those workloads on the local host. There is no automatic fallback to local or another node when a selected agent is unavailable. Agent capacity is informational.

## Place a managed service

Create a service from a built-in engine on a ready, workspace-authorized agent:

```sh
startship placement options my-workspace --json
startship services create my-workspace redis my-cache --node NODE_ID
startship placement service SERVICE_ID --json
```

The service and any new persistent volume are pinned to that node at creation. An existing service or volume cannot move in place. Deleting an agent service requires confirmation from its agent and retains the data volume. An explicitly published port listens on the agent host, not the controller. Workspace network connections, environment service bindings, logs, files, and the terminal are unavailable for agent services.

Use the workspace's existing Backups and Restores controls for agent services. The agent stops the service for capture; the controller resumes it if it was running and writes the verified backup to the selected destination. Destination credentials stay on the controller. Restore verifies the archive and extracts it to a new volume on the service's pinned agent, retaining the old volume for confirmation or rollback. If the node is unavailable, the operation fails instead of moving the service. Transfers are limited to 64 GiB and 24 minutes per archive command and require temporary disk space on the agent and, for capture, on the controller.

## Drain, revoke, and upgrade

Draining stops new work on a node but keeps existing routes online. Change placement and deploy a replacement explicitly if it is safe for the workload. Startship asks the old node to stop a retired deployment and does not treat loss of connectivity as confirmation that it stopped.

Revocation blocks client authentication and closes active ingress streams. It does not stop Docker or purge the node's local containers, artifacts, and volumes. Fence and inspect the host before reusing it. In **System → Nodes** or on the CLI:

```sh
startship nodes drain NODE_ID --yes
startship nodes revoke NODE_ID --yes
```

### Managed upgrades

An operator may still replace the verified binary manually and restart the systemd unit. For managed upgrades, provision the same trusted Ed25519 public key (base64 of the raw 32-byte key) as `STARTSHIP_AGENT_UPGRADE_PUBLIC_KEY` in both the controller and agent service environments. Keep the signing key offline. The agent must have permission to replace its own executable and run under a supervisor configured to restart it on failure, as in the systemd example.

Sign the exact UTF-8 bytes of a JSON manifest containing `from_version`, `from_protocol`, `version`, `protocol`, `architecture` (`amd64` or `arm64`), the HTTPS binary `url`, its hex `sha256`, and its byte `size`. Wrap the bytes and raw Ed25519 signature as base64 JSON properties `manifest` and `signature`. Publish the binary at the signed URL without redirects. Submit the envelope to `POST /api/system/nodes/{id}/upgrade` or run:

```sh
startship nodes upgrade NODE_ID signed-upgrade.json --yes
```

Only a Platform Admin with `nodes.upgrade` can request this operation. The controller accepts the current wire version (3) and versions 1 and 2; both the source and target protocol must be supported and the source version, protocol, architecture and trusted key must match the node. Older agents that do not advertise managed upgrades can still receive workload commands on a compatible protocol; upgrade them manually. The agent verifies the signature and digest again, replaces its binary atomically, and restarts without deleting workloads. Upgrade one node first, verify its new version and routes, then upgrade the remaining nodes. No stateful failover is performed.
