#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="/usr/local/go/bin:$PATH"
go build -o startshipd ./cmd/startshipd
postgres="startship-e2e-postgres-$$"
docker run --detach --rm --name "$postgres" -e POSTGRES_PASSWORD=postgres -p 127.0.0.1::5432 postgres:17-alpine >/dev/null
trap 'docker rm -f "$postgres" >/dev/null 2>&1 || true' EXIT
until docker exec "$postgres" pg_isready -q -h 127.0.0.1; do sleep 1; done
export STARTSHIP_E2E_POSTGRES="$postgres"
export STARTSHIP_TEST_DATABASE_URL="postgres://postgres:postgres@$(docker port "$postgres" 5432/tcp | head -n 1)/postgres?sslmode=disable"
STARTSHIP_COMPOSE_DOCKER_TEST=1 go test ./internal/server -run '^TestComposeDeploymentDocker$' -count=1
python3 scripts/setup_e2e.py
python3 scripts/recipe_apps_e2e.py
python3 scripts/e2e.py
