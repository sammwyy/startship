# Optional execution agents

Startship includes a local executor. Nothing in this guide is needed to deploy on the control-plane host.

An agent is a trusted Linux host with Docker on the local Unix socket. Agents initiate connections to one control plane; they do not listen on a Docker or agent administration port. Use dedicated nodes for workspaces that should not trust one another. Agent administrators can access their machine's workloads and runtime configuration.

## Enable the agent listener

Set the following environment variables for `startshipd` and restart it:

```sh
STARTSHIP_AGENT_ADDR=0.0.0.0:8443
STARTSHIP_AGENT_URL=https://startship.example.net:8443
```

Expose that listener only to agent networks where possible. The URL is the public address the agents reach, with no path. Use TLS passthrough if a load balancer fronts that port; this listener uses its own certificate authority and must see the client certificate. Do not proxy it through the dashboard. Preserve the private `agents/authority.json` file in the Startship data directory across restarts. Losing the authority requires new enrollments.

## Install and enroll a node

Install the matching Linux `startship-agent_linux_amd64` or `startship-agent_linux_arm64` from the Startship release to `/usr/local/bin/startship-agent`. Verify the asset against the published checksum using a trusted release channel; for a source build use `go build -o startship-agent ./cmd/startship-agent`.

In **System → Nodes**, select **Enroll agent**, name the node, and select its allowed workspaces. Alternatively, run the CLI on the control plane:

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

Compose, detected multi-container projects, build inputs, hooks, previews, retained-artifact redeploy/rollback, managed services or volumes, network attachments, and direct agent files and terminals are not supported in this rollout. Keep those workloads on the local host. There is no automatic fallback to local or another node when a selected agent is unavailable. Agent capacity is informational.

## Drain, revoke, and upgrade

Draining stops new work on a node but keeps existing routes online. Change placement and deploy a replacement explicitly if it is safe for the workload. Startship asks the old node to stop a retired deployment and does not treat loss of connectivity as confirmation that it stopped.

Revocation blocks client authentication and closes active ingress streams. It does not stop Docker or purge the node's local containers, artifacts, and volumes. Fence and inspect the host before reusing it. In **System → Nodes** or on the CLI:

```sh
startship nodes drain NODE_ID --yes
startship nodes revoke NODE_ID --yes
```

For now, upgrade agents by replacing the verified binary and restarting the systemd unit; retain the identity and journal. Upgrade one node first, check its protocol/version and routes, then roll out to the remaining nodes. An incompatible agent does not receive new work. Managed remote upgrades and stateful failover are not available.
