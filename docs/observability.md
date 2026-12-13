# Observability

Startship keeps short live traffic and host views, plus optional, durable rollups in its PostgreSQL database. New installations retain minute rollups for seven days and hourly rollups for 30 days by default. Workspace limits cannot exceed the platform's policy. A zero day limit disables that tier. Metrics are intentionally lossy under load; the host trends panel exposes dropped observations and export batches.

Environment history includes request counts by HTTP status class, latency histograms, and sampled CPU and memory usage. Services have CPU and memory history, and the local node has CPU, memory and disk history. Gauge averages are weighted by sample count. A missing bucket means there were no samples; it is not a measured zero. Histograms use disjoint upper-bound buckets plus an overflow bucket. The newest buckets may still be partial. Deployments appear separately as events and are not metric labels.

Use **Traffic**, a service's **Resources** tab, or the node's **Host trends** to switch ranges. Live updates use WebSockets; selecting a historical range queries the retained data. CSV and JSON exports use the same scope and permission as the requested environment's Traffic history.

Both export formats omit partial buckets, including the open bucket and buckets still within the two-minute late-sample allowance. The dashboard and metrics query API can still show these buckets as partial.

## Logs and external export

Runtime log retention is off until a workspace enables it in **Workspace settings → Observability** and sets both a day limit and a byte limit. Existing Docker tails work independently. Retained logs are best-effort, scoped to the environment and deployment, and can be filtered in **Logs → Retained logs**. Very long output is truncated. Known credential values and common credential patterns are redacted, but user-authored stdout may still disclose sensitive data. Runtime logs from deployments with shared service credentials are not archived.

In a project's **Logs** view, search the loaded lines by text or regular expression, filter by severity, or jump between errors. Expand a structured JSON line to inspect its fields or copy the JSON. **Follow** keeps the view on new output; downloads include the currently visible lines as plain text or JSONL. These controls work on loaded output, not the entire archive.

System administrators can opt in to OTLP/HTTP JSON export from **System → Node → Observability**. Set a public HTTPS collector base URL, provide a bearer token, and allow specific workspace IDs or the local node. Startship appends `/v1/metrics` or `/v1/logs`, does not follow redirects, and does not send logs unless separately enabled. Tokens are encrypted at rest and never returned by the API. **Test collector** sends an empty metrics request, not customer telemetry. Export failures do not block operation; a full queue or failed delivery drops the batch.

## CLI and API

```sh
startship metrics query my-project --environment Production --step 3600
startship metrics export my-project --environment Production --format csv > metrics.csv
startship metrics query --node local
startship metrics query --service SERVICE_ID
startship logs my-project --follow --environment Production --deployment DEPLOYMENT_ID
startship logs my-project --follow --environment Production --level error --grep timeout
startship observability get system
startship observability get my-workspace
startship observability set my-workspace policy.json
startship observability export-test
```

Policy updates include the current `version` and retention settings (`minute_days`, `hour_days`, `log_days`, `log_bytes`). Use `-` instead of a filename to read JSON from stdin. Do not put collector credentials on the command line.

| API path (under `/api`) | Access |
| --- | --- |
| `GET projects/{project}/environments/{environment}/metrics[/export]` | `traffic.view` for the environment |
| `GET projects/{project}/environments/{environment}/log-streams[/{stream}/entries]` | `logs.view` for the environment |
| `GET services/{service}/metrics` | `services.metrics.view` for the workspace |
| `GET system/nodes/local/metrics` | `nodes.view` |
| `GET/PUT workspaces/{workspace}/observability` | `observability.manage` |
| `GET/PUT system/observability`; `POST system/observability/export/test` | `system.observability.manage` |

Metric range arguments are Unix-second `from` and `to` (exclusive end), `step` of 60 or 3600, and an optional `series`. Minute queries support up to 24 hours per request; hourly queries support up to 30 days. Log streams accept a deployment filter (`deployment`), and log streams and entries accept the response's `next_cursor`. The export probe returns `202` and a location for checking its result.
