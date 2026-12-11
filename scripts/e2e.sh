#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export PATH="/usr/local/go/bin:$PATH"
go build -o startshipd ./cmd/startshipd
STARTSHIP_COMPOSE_DOCKER_TEST=1 go test ./internal/server -run '^TestComposeDeploymentDocker$' -count=1
python3 scripts/setup_e2e.py
python3 scripts/recipe_apps_e2e.py
python3 scripts/e2e.py
