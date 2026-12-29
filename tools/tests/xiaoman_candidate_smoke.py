"""Cloud-only smoke test. Run explicitly in a fresh systemd private network and /tmp.

Pass HOST_NETNS_INODE from the host before isolation. Bind inputs read-only.
Usage: python3 -I xiaoman_candidate_smoke.py VOICE MANAGEMENT IDENTITY BUILD
"""

import base64
import hashlib
import http.client
import json
import os
from contextlib import closing, contextmanager
from pathlib import Path
import signal
import socket
import stat
import subprocess
import sys
import tempfile
import time


HOST = "127.0.0.1"
VOICE = 18040
MANAGEMENT = 18791
QUIET = dict(env={}, stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL,
             stderr=subprocess.DEVNULL)
stage = "isolation"


def require(ok):
    if not ok:
        raise RuntimeError


def check_isolation():
    require(sys.platform == "linux" and os.geteuid() == 0)
    host = os.environ["HOST_NETNS_INODE"]
    require(host.isdecimal() and int(host) > 0 and int(host) != os.stat("/proc/self/ns/net").st_ino)
    require([name for _, name in socket.if_nameindex()] == ["lo"])
    status = dict(line.split(":", 1) for line in Path("/proc/self/status").read_text().splitlines())
    for field in ("CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb"):
        require(int(status[field], 16) == 0)
    require(any(row.split()[4] == "/tmp" for row in Path("/proc/self/mountinfo").read_text().splitlines()))
    for port in (VOICE, MANAGEMENT):
        with socket.socket() as probe:
            probe.bind((HOST, port))


def request(path, expected, headers=None, data=None, endpoint=VOICE, method="GET"):
    with closing(http.client.HTTPConnection(HOST, endpoint if isinstance(endpoint, int) else None,
                                            timeout=2)) as conn:
        if isinstance(endpoint, Path):
            conn.sock = socket.socket(socket.AF_UNIX)
            conn.sock.settimeout(2)
            conn.sock.connect(str(endpoint))
        fields = dict(headers or {})
        body = None
        if data is not None:
            body = json.dumps(data).encode()
            fields["Content-Type"] = "application/json"
        conn.request(method if body is None else "POST", path, body, fields)
        with conn.getresponse() as response:
            require(response.status == expected)
            if expected in (200, 201, 401):
                return json.loads(response.read(65536))


@contextmanager
def service(root, command, port):
    proc = subprocess.Popen(command, cwd=root, **QUIET)
    try:
        deadline = time.monotonic() + 10
        while proc.poll() is None and time.monotonic() < deadline:
            try:
                if port == MANAGEMENT:
                    reply = request("/api/family/session", 401, endpoint=port)
                    require(reply["code"] == "unauthenticated")
                else:
                    reply = request("/healthz", 200)
                break
            except ConnectionRefusedError:
                time.sleep(0.05)
        else:
            raise RuntimeError
        yield reply
        require(proc.poll() is None)
    finally:
        proc.terminate()
        try:
            require(proc.wait(timeout=12) == 0)
        finally:
            if proc.poll() is None:
                proc.kill()
                proc.wait()


def enroll():
    device = request("/devices", 201, data={"client_type": "mac_native"})
    require(device["client_type"] == "mac_native" and device["device_id"] and device["credential"])
    return {"X-Device-ID": device["device_id"], "Authorization": "Bearer " + device["credential"]}


def pair(device):
    device_id = device["X-Device-ID"]
    reply = request("/pair", 200, device, {"device_id": device_id, "client_version": "smoke"})
    require(reply["device_id"] == device_id and isinstance(reply["ticket"], str) and reply["ticket"])
    return reply["ticket"]


def check_live(ticket, expected):
    key = base64.b64encode(os.urandom(16)).decode()
    headers = {"Authorization": "Bearer " + ticket, "Connection": "Upgrade", "Upgrade": "websocket",
               "Sec-WebSocket-Version": "13", "Sec-WebSocket-Key": key}
    with closing(http.client.HTTPConnection(HOST, VOICE, timeout=15)) as conn:
        conn.request("GET", "/live", headers=headers)
        with conn.getresponse() as response:
            require(response.status == expected)
            if expected == 101:
                challenge = (key + "258EAFA5-E914-47DA-95CA-C5AB0DC85B11").encode()
                accept = base64.b64encode(hashlib.sha1(challenge).digest()).decode()
                require(response.headers["Sec-WebSocket-Accept"] == accept)
                require(response.headers["Upgrade"].lower() == "websocket")
                require(response.headers["Connection"].lower() == "upgrade")
                # HTTP treats 101 as bodyless. Read the header parser's buffered stream
                # so even a ready frame sent in the same packet fails this check.
                require(response.fp.read(1) == b"")


def offline_session(records, device, ticket):
    global stage
    before = set(records.glob("*/session.json"))
    stage = "Mac live upgrade and silent close"
    check_live(ticket, 101)
    stage = "Mac live release"
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        health = request("/healthz", 200)
        if health["ready"] is True and health["active_sessions"] == 0 and health["busy"] is False:
            break
        time.sleep(0.05)
    else:
        raise RuntimeError
    stage = "Mac consumed ticket"
    check_live(ticket, 403)
    stage = "Mac failed session record"
    manifest, = set(records.glob("*/session.json")) - before
    info = json.loads(manifest.read_text())
    require(info["device_id"] == device["X-Device-ID"] and info["client_type"] == "mac_native")
    require(info["end_reason"] == "session_error" and info["ended_at"])
    session = info["session_id"]
    require(len(session) == 32 and manifest.parent.name.endswith("-" + session))
    stage = "Mac upstream connection record"
    audit, = manifest.parent.glob("native_session-*.json")
    attempt = json.loads(audit.read_text())
    require(attempt["stage"] == "native_session" and attempt["session_id"] == session)
    require(attempt["state"] == "connection_outcome_unknown")
    for method in ("GET", "DELETE"):
        stage = "Mac failed session homework " + method
        request("/homework", 403, {**device, "X-Session-ID": session}, method=method)


def smoke(root, voice, management, identity, build):
    global stage
    stage = "private fixtures"
    config = root / "family.json"
    records = root / "records"
    static = root / "static"
    control = root / "control.sock"
    env = root / "voice.env"
    records.mkdir()
    static.mkdir()
    (static / "index.html").write_text("<title>smoke</title>")
    # NewVision validates the hostname at startup. The private network has only loopback.
    env.write_text("DASHSCOPE_API_KEY=synthetic\nQWEN_REALTIME_URL=wss://dashscope.aliyuncs.com\n")
    stage = "management init"
    subprocess.run([management, "init", "--config", config, "--device-id", "dev_" + "a" * 32],
                   cwd=root, check=True, timeout=15, **QUIET)
    common = ["--records", records, "--memory-control-socket", control]
    manage = [management, "serve", "--listen", f"{HOST}:{MANAGEMENT}", "--config", config,
              "--static", static, "--audit", root / "audit.jsonl", "--build", build, *common]
    live = [voice, "--listen", f"{HOST}:{VOICE}", "--device-listen=", "--device-config", env,
            "--config", env, "--identity", identity, "--management-config", config, "--memory=true", *common]
    stage = "management authentication"
    with service(root, manage, MANAGEMENT):
        for phase in ("baseline", "enabled", "rollback"):
            enabled = phase == "enabled"
            flags = []
            if enabled:
                flags = ["--homework-device", first["X-Device-ID"], "--reminder-device", first["X-Device-ID"],
                         "--homework-tablet-family", "family-home", "--reminder-tablet-family", "family-home"]
            stage = phase + " health"
            with service(root, live + flags, VOICE) as health:
                require(health["ready"] is True and health["build"] == build and health["active_sessions"] == 0)
                require(health["memory_ready"] is True and health["device_memory"] is True)
                info = control.lstat()
                require(stat.S_ISSOCK(info.st_mode) and stat.S_IMODE(info.st_mode) == 0o600 and info.st_uid == 0)
                if phase == "baseline":
                    stage = "Mac enrollment"
                    first, second = enroll(), enroll()
                    require(first["X-Device-ID"] != second["X-Device-ID"])
                stage = phase + " pairing"
                original = pair(first)
                pair(second)
                stage = phase + " Mac reminders"
                if enabled:
                    require(request("/reminders", 200, first)["items"] == [])
                    request("/reminders", 403, second)
                else:
                    request("/reminders", 404, first)
                stage = phase + " Mac homework without session"
                request("/homework", 403 if enabled else 404, first)
                stage = phase + " private tablet routes without binding"
                for path in ("/tablet/homework", "/tablet/reminders"):
                    request(path, 403 if enabled else 404, endpoint=control)
                if enabled:
                    stage = "Mac replacement ticket"
                    replacement = pair(first)
                    require(replacement != original)
                    stage = "Mac superseded ticket"
                    check_live(original, 403)
                    offline_session(records, first, replacement)
                    stage = "Mac reconnect pairing"
                    offline_session(records, first, pair(first))
                stage = phase + " voice shutdown"
            require(not control.exists())
        stage = "management shutdown"


def interrupt(_signum, _frame):
    raise KeyboardInterrupt


if __name__ == "__main__":
    try:
        signal.signal(signal.SIGTERM, interrupt)
        check_isolation()
        stage = "inputs"
        voice, management, identity, build = sys.argv[1:]
        inputs = [Path(p).resolve(strict=True) for p in (voice, management, identity)]
        require(build and all(p.is_file() for p in inputs))
        os.umask(0o077)
        with tempfile.TemporaryDirectory(dir="/tmp") as work:
            require(stat.S_IMODE(os.stat(work).st_mode) == 0o700)
            smoke(Path(work), *inputs, build)
            stage = "cleanup"
    except (Exception, KeyboardInterrupt):
        sys.exit("FAIL " + stage)
    print("PASS management auth, voice health, Mac pairing, offline live and reconnect, Mac and private tablet routes off/on/off")
