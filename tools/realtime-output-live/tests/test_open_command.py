"""Exercise the Mac launcher in a temporary repo, with no network or real app."""
import json
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import unittest


READY = dict(backend="go", ready=True, memory_ready=True, build="xiaoman-20261229-5829af1")
DIGEST = "9e336bf93d21a251ef6420a1c759bf96865f2e0b38c17ab3a71e4a91cdce13c3"
PROFILE = ["--device-profile", "private-profile_1"]


class LauncherTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        home = Path(directory.name)
        repo = home / "test repo"
        bin_dir = home / "bin"
        bin_dir.mkdir()
        for command in ("mkdir", "dirname"):
            (bin_dir / command).symlink_to(shutil.which(command))
        (bin_dir / "python3").symlink_to(sys.executable)
        self.control = home / "control"
        self.control.symlink_to("master")
        self.master = home / "master"
        self.log = home / "events"
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0))
            self.port = str(probe.getsockname()[1])
        self.env = dict(PATH=str(bin_dir), HOME=str(home), LOG=str(self.log),
                        OUTPUT_LIVE_LOCAL_PORT=self.port,
                        REALTIME_NATIVE_SSH_CONTROL=str(self.control),
                        HEALTH=json.dumps(READY), DIGEST=DIGEST)

        def stub(path, event, body=""):
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(f'#!/bin/bash\necho "{event} $*" >> "$LOG"\n' + body)
            path.chmod(0o700)

        self.script = repo / "tools/realtime-output-live/open.command"
        stub(self.script.with_name("build.command"), "build")
        shutil.copyfile(Path(__file__).resolve().parents[1] / "open.command", self.script)
        self.archive = repo / "artifacts/xiaoman-candidate-5829af1/mac/OutputLive.app"
        self.binary = self.archive / "Contents/MacOS/OutputLive"
        stub(self.binary, "archive", '''
if [[ $WAIT_FOR_EXIT == 1 ]]; then
  echo running
  read -r -t 15 || exit 1
fi
exit "${APP_STATUS:-0}"
''')
        stub(repo / ".superpowers/realtime-output-live/OutputLive.app/Contents/MacOS/OutputLive", "dev")
        stub(bin_dir / "codesign", "sign", 'exit "${SIGN_STATUS:-0}"')
        stub(bin_dir / "shasum", "hash", 'echo "$DIGEST  $3"')
        stub(bin_dir / "rm", "rm", "exit 0")
        stub(bin_dir / "ssh", "ssh", '''
case " $* " in
  *" -O forward "*) exit "${FORWARD_STATUS:-0}";;
esac
''')
        stub(bin_dir / "curl", "curl", r'''
case "${!#}" in
  */homework) status=${HOMEWORK_HTTP:-403}; result=${HOMEWORK_EXIT:-0};;
  */reminders) status=${REMINDERS_HTTP:-403}; result=${REMINDERS_EXIT:-0};;
esac
if [[ -n $status ]]; then
  [[ " $* " == *" --output /dev/null "* ]] || printf 'private-body'
  printf '%s' "$status"
  exit "$result"
fi
printf '%s' "$HEALTH"
case " $* " in
  *"%{http_code}"*) printf '\n%s' "${HTTP_STATUS:-200}";;
esac
exit "${CURL_STATUS:-0}"
''')

    def launch(self, *args, success=False, **env):
        self.log.write_text("")
        result = subprocess.run(["/bin/bash", str(self.script), *args], cwd=self.log.parent,
                                env={**self.env, **env}, capture_output=True, text=True, timeout=10)
        output = result.stderr + result.stdout
        self.assertNotIn(PROFILE[1], output)
        self.assertNotIn("private-body", output)
        self.assertEqual(result.returncode == 0, success, output)
        self.calls = [line.rstrip() for line in self.log.read_text().splitlines()]
        self.events = []
        for line in self.calls:
            if line.startswith("ssh ") and " -O " in line:
                self.events.append(line.split()[4])
            elif line.startswith("curl "):
                self.events.append(line.rsplit("/", 1)[-1])
            else:
                self.events.append(line.split()[0])
        return output

    def existing_master(self):
        sock = socket.socket(socket.AF_UNIX)
        self.addCleanup(sock.close)
        sock.bind(str(self.master))

    def test_forward_failure_never_probes_launches_or_cancels(self):
        self.existing_master()
        self.launch(FORWARD_STATUS="1")
        self.assertEqual(self.events, ["build", "forward"])
        self.launch("--trial", FORWARD_STATUS="1")
        self.assertEqual(self.events, ["sign", "hash", "forward"])

    def test_occupied_port_never_requests_reused_forward(self):
        self.existing_master()
        with socket.socket() as occupied:
            occupied.bind(("127.0.0.1", 0))
            port = str(occupied.getsockname()[1])
            self.launch("--trial", OUTPUT_LIVE_LOCAL_PORT=port)
            self.assertEqual(self.events, ["sign", "hash"])

    def test_concurrent_launch_cannot_share_or_cancel_forward(self):
        self.existing_master()
        first_log = self.log.with_name("first")
        env = dict(self.env, LOG=str(first_log), WAIT_FOR_EXIT="1")
        with subprocess.Popen(["/bin/bash", str(self.script), "--trial"], cwd=self.log.parent,
                              env=env, stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True) as first:
            try:
                self.assertEqual(first.stdout.readline(), "running\n")
                self.launch("--trial")
                self.assertEqual(self.events, ["sign", "hash"])
                self.assertNotIn("-O cancel", first_log.read_text())
            finally:
                first.communicate("\n", timeout=10)
        self.assertEqual(first.returncode, 0)
        self.assertEqual(first_log.read_text().count("-O cancel"), 1)
        self.launch("--trial", success=True)
        self.assertEqual(self.events, ["sign", "hash", "forward", "healthz", "homework", "reminders", "archive", "cancel"])

    def test_leave_existing_file_alone(self):
        self.master.write_text("unrelated")
        self.launch()
        self.assertEqual(self.events, ["build"])
        self.assertEqual(self.master.read_text(), "unrelated")

    def test_trial_default_profile_existing_master(self):
        self.existing_master()
        self.launch("--trial", success=True)
        self.assertEqual(self.events, ["sign", "hash", "forward", "healthz", "homework", "reminders", "archive", "cancel"])
        self.assertEqual(self.calls[0], f"sign --verify --strict {self.archive}")
        self.assertEqual(self.calls[1], f"hash -a 256 {self.binary}")
        self.assertEqual(self.calls[-2], f"archive --port {self.port} --remote-port 18040 --backend go")

    def test_trial_custom_ports_and_profile(self):
        self.launch("--trial", *PROFILE, success=True,
                    OUTPUT_LIVE_REMOTE_PORT="19102")
        self.assertEqual(self.events, ["sign", "hash", "ssh", "forward", "healthz", "homework", "reminders", "archive", "cancel"])
        self.assertIn(f"-S {self.master} -M", self.calls[2])
        for call in (self.calls[3], self.calls[-1]):
            self.assertIn(f"-L 127.0.0.1:{self.port}:127.0.0.1:19102", call)
        self.assertIn(f"http://127.0.0.1:{self.port}/healthz", self.calls[4])
        self.assertTrue(self.calls[4].startswith("curl -q "))
        self.assertIn("--noproxy *", self.calls[4])
        for call, path in zip(self.calls[5:7], ("homework", "reminders")):
            self.assertEqual(call, "curl -q --noproxy * --silent --max-time 5 --output /dev/null "
                             f"--write-out %{{http_code}} http://127.0.0.1:{self.port}/{path}")
        self.assertEqual(self.calls[-2], f"archive --port {self.port} --remote-port 19102 --backend go " + " ".join(PROFILE))

    def test_trial_requires_both_routes_to_reject_anonymous_requests(self):
        self.existing_master()
        probes = ["sign", "hash", "forward", "healthz"]
        for path, label in (("homework", "作业"), ("reminders", "提醒")):
            probes.append(path)
            for status, code in (("404", "0"), ("200", "0"), ("302", "0"), ("401", "0"), ("403", "28")):
                with self.subTest(path=path, status=status, code=code):
                    output = self.launch("--trial", *PROFILE, **{
                        path.upper() + "_HTTP": status, path.upper() + "_EXIT": code,
                    })
                    self.assertEqual(self.events, [*probes, "cancel"])
                    self.assertIn(label, output)
                    self.assertIn("未启用" if status == "404" else "检查失败", output)

    def test_invalid_archive_stops_before_connecting(self):
        self.launch("--trial", SIGN_STATUS="1")
        self.assertEqual(self.events, ["sign"])
        self.launch("--trial", DIGEST="0" * 64)
        self.assertEqual(self.events, ["sign", "hash"])

    def test_unready_old_or_wrong_service_never_starts(self):
        self.existing_master()
        for change in (dict(build="r12"), dict(backend="python"), dict(ready=False),
                       dict(ready=1), dict(memory_ready=False), dict(memory_ready="true")):
            with self.subTest(change=change):
                self.launch("--trial", *PROFILE, HEALTH=json.dumps(dict(READY, **change, data="private-body")))
                self.assertEqual(self.events, ["sign", "hash", "forward", "healthz", "cancel"])

    def test_health_request_failure_and_redirect(self):
        self.existing_master()
        for env in (dict(CURL_STATUS="7"), dict(HTTP_STATUS="302"), dict(HEALTH="private-body")):
            with self.subTest(env=env):
                self.launch("--trial", **env)
                self.assertEqual(self.events, ["sign", "hash", "forward", "healthz", "cancel"])
                self.assertNotIn("-L", self.calls[3].split())
                self.assertNotIn("--location", self.calls[3].split())

    def test_client_error_still_cancels_once(self):
        self.existing_master()
        self.launch("--trial", APP_STATUS="1")
        self.assertEqual(self.events, ["sign", "hash", "forward", "healthz", "homework", "reminders", "archive", "cancel"])

    def test_bad_ports(self):
        for key in ("OUTPUT_LIVE_LOCAL_PORT", "OUTPUT_LIVE_REMOTE_PORT"):
            for port in ("02000", "018040", "010240", "1023", "65536", "18446744073709569656", "18040x"):
                with self.subTest(key=key, port=port):
                    self.launch("--trial", **{key: port})
                    self.assertEqual(self.events, [])

    def test_bad_trial_arguments(self):
        for args in (["--backend", "python"], ["--port", "18032"], ["--remote-port", "18032"],
                     ["--device-profile"], [*PROFILE, "--speaker-test"],
                     ["--device-profile", "../file"], ["--device-profile", "x" * 41]):
            with self.subTest(args=args):
                self.launch("--trial", *args)
                self.assertEqual(self.events, [])

    def test_development_build_and_args(self):
        self.existing_master()
        self.launch("--fixtures", "file", success=True)
        self.assertEqual(self.events, ["build", "forward", "healthz", "dev", "cancel"])
        self.assertEqual(self.calls[3], f"dev --port {self.port} --remote-port 18040 --backend go --fixtures file")
        self.launch(success=True, OUTPUT_LIVE_REMOTE_PORT="18032",
                    HEALTH='{"experiment":"output-asr-live"}')
        self.assertEqual(self.events, ["build", "forward", "healthz", "dev", "cancel"])
        self.assertEqual(self.calls[3], f"dev --port {self.port} --remote-port 18032 --backend python")


if __name__ == "__main__":
    unittest.main()
