"""Drives `startship setup` end to end: the wizard writes the config before the
daemon's first start, the daemon enforces the chosen policies, then setup
changes them on the running daemon. Needs no Docker."""
import http.cookiejar
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import urllib.error
import urllib.request

import e2e_database

root = Path(__file__).resolve().parent.parent
work = Path(tempfile.mkdtemp(prefix="startship-setup-e2e-", dir=Path.home()))
dashboard_port = os.getenv("STARTSHIP_SETUP_E2E_DASHBOARD_PORT", "18180")
api = "http://127.0.0.1:" + dashboard_port + "/api/"
client = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
config = work / "config" / "startship.toml"
policies_file = config.parent / "setup-policies.json"
environment = dict(os.environ, STARTSHIP_DATA=str(work / "data"), STARTSHIP_DATABASE_URL=e2e_database.create(),
                   STARTSHIP_SOCKET=str(work / "startship.sock"),
                   STARTSHIP_CONFIG=str(config), STARTSHIP_HTTP_ADDR="127.0.0.1:18181", STARTSHIP_HTTPS_ADDR="127.0.0.1:18543",
                   STARTSHIP_ADMIN_USER="admin", STARTSHIP_ADMIN_PASSWORD="test-password",
                   STARTSHIP_ACME_EMAIL="", STARTSHIP_DASHBOARD_DOMAIN="", STARTSHIP_TRUSTED_PROXIES="",
                   STARTSHIP_SERVER="", HOME=str(work), XDG_CONFIG_HOME=str(work / "xdg"))
environment.pop("STARTSHIP_DASHBOARD_ADDR", None)


def request(path, body=None, method=None, expect=None):
    req = urllib.request.Request(api + path, data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Content-Type": "application/json"}, method=method)
    try:
        with client.open(req, timeout=10) as response:
            status, payload = response.status, json.load(response)
    except urllib.error.HTTPError as err:
        status, payload = err.code, json.loads(err.read() or b"null")
    if expect is None and status >= 300 or expect is not None and status != expect:
        raise AssertionError(f"{method or 'GET'} {path}: {status} {payload}")
    return payload


def setup(*args, answers=None):
    result = subprocess.run([str(work / "startship"), "setup", *args], input=answers, text=True,
                            capture_output=True, env=environment, timeout=60)
    assert result.returncode == 0, result.stdout + result.stderr
    return result.stdout


def git_project(ws, url, expect):
    return request("projects", {"workspace_id": ws, "name": "setup-e2e", "git_url": url, "branch": "main"}, expect=expect)


process = None
try:
    for binary in ("startship", "startshipd"):
        subprocess.run(["go", "build", "-o", str(work / binary), "./cmd/" + binary], cwd=root, check=True)
    config.parent.mkdir(mode=0o750)

    # 1. Before the first start: drive the interactive wizard through a pipe.
    answers = "\n".join([
        "1",  # solo self-hoster
        "2",  # allow Git repositories on this machine
        "",   # private-network Git: block [recommended]
        "",   # DNS verification: skip [recommended for solo]
        "2",  # project domains: workspace domains only
        "1",  # admin bypass: off
        "skip",  # leave the optional public webhook URL unchanged
        "1",  # apply
    ]) + "\n"
    out = setup("--interactive", "--target", "config", "--exposure", "loopback", "--port", dashboard_port, answers=answers)
    for text in ("Step 1 of 6", "[recommended]", "Public webhook URL (optional)", "Review", "Public and host-local repositories", "Workspace domains only",
                 "platform policies apply when startshipd starts"):
        assert text in out, out
    assert f'dashboard_listen = ["127.0.0.1:{dashboard_port}"]' in config.read_text(), config.read_text()
    assert json.loads(policies_file.read_text())["git_source"]["allow_local"] is True

    # 2. The daemon applies the pending policies on its first start.
    log = (work / "daemon.log").open("w")
    process = subprocess.Popen([str(work / "startshipd")], env=environment, stdout=log, stderr=log)
    for _ in range(100):
        try:
            request("setup")
            break
        except Exception:
            if process.poll() is not None:
                raise RuntimeError((work / "daemon.log").read_text())
            time.sleep(0.2)
    request("login", {"username": "admin", "password": "test-password"})
    assert not policies_file.exists(), "the daemon must consume setup-policies.json"
    assert request("system/policies") == {
        "git_source": {"allow_local": True, "allow_private_network": False},
        "domains": {"require_dns_verification": False, "restrict_project_domains": True, "admin_bypass": False},
        "security": {"require_totp": False},
    }, request("system/policies")
    dashboard = request("system/dashboard")
    assert dashboard["dashboard_listen"] == ["127.0.0.1:" + dashboard_port] and dashboard["trusted_proxies"] == [], dashboard

    ws = request("workspaces")[0]["id"]
    repo = work / "repo"
    subprocess.run(["git", "init", "-q", "-b", "main", str(repo)], check=True)
    local = git_project(ws, repo.as_uri(), 200)
    git_project(ws, "https://10.0.0.5/org/repo.git", 400)
    app = request("apps", {"project_id": local["id"], "name": "web", "port": 8080, "build_type": "auto", "root_dir": "."})
    route = {"project_id": local["id"], "app_id": app["id"], "host": "unclaimed.example.org"}
    request("routes", route, "POST", expect=403)

    # 3. Against the running daemon (over its Unix socket): open private Git and any-domain routing.
    out = setup("--non-interactive", "--target", "daemon", "--mode", "solo", "--exposure", "proxy", "--port", dashboard_port,
                "--allow-local-git=false", "--allow-private-git", "--restrict-project-domains=false")
    assert "Applied to the running daemon" in out, out
    assert request("system/policies") == {
        "git_source": {"allow_local": False, "allow_private_network": True},
        "domains": {"require_dns_verification": False, "restrict_project_domains": False, "admin_bypass": True},
        "security": {"require_totp": False},
    }, request("system/policies")
    assert request("system/dashboard")["trusted_proxies"] == ["127.0.0.1/32", "::1/128"]
    assert 'trusted_proxies = ["127.0.0.1/32", "::1/128"]' in config.read_text(), config.read_text()
    git_project(ws, "https://10.0.0.5/org/repo.git", 200)
    git_project(ws, repo.as_uri(), 400)
    request("routes", route, "POST", expect=200)
    print("setup e2e passed")
finally:
    if process:
        process.terminate()
        process.wait(timeout=20)
    shutil.rmtree(work, ignore_errors=True)
