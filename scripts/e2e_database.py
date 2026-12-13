"""Throwaway PostgreSQL databases for end-to-end runs; scripts/e2e.sh starts the server."""
import os
import subprocess
import urllib.parse
import uuid


def create():
    container = os.environ.get("STARTSHIP_E2E_POSTGRES")
    server = os.environ.get("STARTSHIP_TEST_DATABASE_URL")
    if not container or not server:
        raise SystemExit("run end-to-end tests through scripts/e2e.sh, which starts PostgreSQL")
    name = "startship_e2e_" + uuid.uuid4().hex[:12]
    subprocess.run(["docker", "exec", container, "createdb", "-U", "postgres", name], check=True)
    return urllib.parse.urlparse(server)._replace(path="/" + name).geturl()
