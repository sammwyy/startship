# Deployment slowdown fixture

Use a native dashboard on loopback with a **fresh, dedicated QA PostgreSQL database**. The fixture writes synthetic deployment history; it does not build or deploy anything.

1. Build with `npm run build --prefix web && go build -o startshipd ./cmd/startshipd`. Start the daemon with its own writable `STARTSHIP_CONFIG` (an empty TOML file is fine), `STARTSHIP_DATA`, `STARTSHIP_SOCKET`, and `STARTSHIP_DATABASE_URL`. For local UI QA set `STARTSHIP_DASHBOARD_ADDR=127.0.0.1:18080`, `STARTSHIP_ROUTER_DISABLED=1`, and use `STARTSHIP_ADMIN_USER` and `STARTSHIP_ADMIN_PASSWORD` to seed a local login.
2. Create a source-less project named **Slowdown demo** in the isolated workspace. Copy its project ID from the URL, then run:

   ```sh
   psql "$STARTSHIP_DATABASE_URL" -v ON_ERROR_STOP=1 -v project_id="$PROJECT_ID" -f scripts/seed_deployment_slowdown.sql
   ```

3. Open or reload the project's **Deployments** view with the newest run (`f184e23`) selected. Expect **Build & test +20 s vs. usual**: 27.5 s vs. a 7.5 s median over three earlier successes. Select **View stage logs** to focus the Build & test heading in the console. The other runs have too little earlier history for a comparison.
