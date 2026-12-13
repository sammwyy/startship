# Deploy your first project

This guide starts with a running daemon and a completed administrator sign-in. If you haven't set those up, start with [Installation](../INSTALL.md).

## 1. Connect a repository

Open your workspace, go to **Projects**, and select **New project**. Give the project a name and enter its Git URL and branch. Leave the root at the repository root unless the app lives in a subdirectory. To connect a private repository with a Git token, use an HTTPS Git URL.

Startship uses one source and one release history per project. With automatic detection, a repository can deploy one runnable app or several detected servers together. In the project, review **Source**, **Pipeline**, and **Environment** before deploying. Start with automatic detection or choose an explicit template or build engine where needed; see [Project pipelines](pipelines.md).

## 2. Deploy and check the result

Open **Deployments** and select **Deploy**. Open the release to see its build output. For a containerized app, listen on `0.0.0.0` at the configured internal port so Startship can reach it. If the build or health check fails, use the release output to diagnose it; a failed release does not replace the preceding healthy release.

**Deploy** builds without cache; choose **Re-deploy from cache** to allow build cache reuse. To reuse a previously successful release's retained artifacts without cloning or rebuilding, select that release and choose **Redeploy selected** in the project view or **Roll back selected** when an environment is selected. Neither action restores volume data.

## 3. Route a domain

1. For a public app, point DNS for a hostname you control at the Startship host. If the workspace doesn't already allow the hostname, have a workspace administrator add it under workspace **Domains**. Choose **All projects** to make it available workspace-wide, or keep **Restricted** and assign project access after adding it. Subdomains can be included at the same time.
2. In the project, open **Domains** and select **Connect domain**. Enter the full hostname, such as `app.example.com`. Startship uses `/` and the detected container port automatically. If your release has more than one container, select the destination; expand **Path and port settings** only when you need overrides. Use the resulting route URL, not the dashboard port, to open your app.
3. To use HTTPS, expand **HTTPS and certificates** to select, generate, or upload a matching certificate. Certificates are also available under workspace **Certificates**. See [Daemon configuration](configuration.md#https-and-certificates) for ACME prerequisites.

For a local source build with the [installation example](../INSTALL.md#build-from-source), use `localhost` as the hostname and `/` as the path, then open `http://localhost:8081`. A Platform Admin can add the route without a workspace domain claim.

## 4. Add data and automate future releases

- Create a database or cache under workspace **Services**. In the project, app or service, use **Connections** to link it (each link gets its own private network and hostname), then redeploy so the running container receives the connection settings. To let several resources talk to each other, add them to a workspace **Network**. Keep services private unless you need external access.
- Use workspace **Volumes** for persistent storage, and **Backups** to schedule copies for a service backed by a volume.
- To deploy matching GitHub pushes automatically, enable push deployment in the project overview and use the signed webhook URL and secret shown under **Source**. The webhook endpoint must be reachable by GitHub; do not expose raw dashboard port 9000 just for this.

## Connect a GitHub account

Open **Account settings → Connections**, then **Connect GitHub**. If an organization
should own the GitHub App, enter its login first. On GitHub, create the App,
then install it on an account or organization you manage, authorizing all or
selected repositories (including private repositories). GitHub may require an
organization owner to approve the installation. The App permits installation
on other accounts so you can use the same connection with multiple
organizations. Share its installation link only with intended administrators.

Choose **GitHub** in a project's source form to search your installations.
The project uses the installation linked by the person who selected the
repository, even when another member deploys it or a webhook queues a build.
If you disconnect the App or revoke the repository on GitHub, select an
authorized repository again before cloning. A manual Git URL and token are
still supported.

GitHub must be able to reach the dashboard over HTTPS. Startship uses the
configured dashboard domain (`STARTSHIP_DASHBOARD_DOMAIN`) when present;
otherwise it uses the hostname and scheme of the API request. Use the public
dashboard URL for the setup, not a local address or admin socket. The App
delivers signed events automatically, so don't add a second manual webhook for
the same project.

In project settings, both App and manually configured webhook pushes respect
branch globs, path includes/excludes, and skip markers. Production still
deploys only from the configured branch; other branches require previews to be
enabled. `*` matches within a segment and `**` matches any number of segments.
A push passes path filtering if at least one reported added, modified, or
removed file matches an include (if set) and no exclude for that file.
By default, a head commit message containing `[skip ci]` or `[ci skip]` skips
the push (case-insensitive). Clear the marker list to disable that behavior.
Filters do not block preview cleanup on branch deletion or PR closure.

## Sleep when idle

In the project overview, enable **Sleep when idle** and choose idle minutes (1–10080).
This setting applies immediately. Startship stops all runtime containers in the active
release without deleting them; static-only projects cannot enable it. In-flight
requests, including long-lived WebSocket and SSE connections, keep the project awake.
The idle timer starts again when the last request finishes.

The next allowed request wakes the entire project and waits for its health checks
before being proxied. There is no loading page or redirect, so API clients work
normally, but that first request takes longer. A failed wake returns HTTP 503;
the next request retries. The active release displays **Sleeping** while stopped.

From the CLI, use `startship projects update ID '{"sleep_after":15}'` to configure
idle minutes (`0` disables), `startship projects sleep ID` to sleep immediately,
and `startship projects wake ID` to wake. Manual sleep is explicit and can interrupt
in-flight connections. Sleep/wake requires deploy permission; configuring the timer
requires project settings permission.
