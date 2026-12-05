"""Safety checks for the updater; no SSH, Docker daemon or Pi is contacted."""
import copy
import contextlib
import hashlib
import io
import json
import sys
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

TOOLS = Path(__file__).resolve().parents[1] / "tools"
sys.path.insert(0, str(TOOLS))
import pi_update_remote as remote
import pi_update_local as local
import make_pi_installer as bundle


def container():
    return {
        "Id": "old-id", "Name": "/relume-tv", "Image": "sha256:old", "Path": "relume-tv",
        "State": {"Running": True},
        "Config": {"Image": "ghcr.io/trick77/relume-tv:latest", "Entrypoint": ["relume-tv"], "Cmd": ["serve"],
                   "WorkingDir": "/data", "Volumes": {"/data": {}}, "Env": ["TZ=Europe/Berlin"], "Labels": None},
        "HostConfig": {"NetworkMode": "host", "RestartPolicy": {"Name": "unless-stopped", "MaximumRetryCount": 0},
                       "Binds": None, "Mounts": None, "AutoRemove": False, "ReadonlyRootfs": True},
        "Mounts": [{"Type": "volume", "Name": "existing-anonymous-volume", "Destination": "/data", "RW": True, "Mode": "rw"}],
    }


class CloneTests(unittest.TestCase):
    def test_anonymous_state_volume_is_explicitly_reused(self):
        old = container()
        before = copy.deepcopy(old)
        config = remote.clone_configuration(old, "relume-tv-local:test", "/usr/local/bin/relume-tv", 80)
        self.assertEqual(config["HostConfig"]["Binds"], ["existing-anonymous-volume:/data:rw"])
        self.assertEqual(config["HostConfig"]["RestartPolicy"], old["HostConfig"]["RestartPolicy"])
        self.assertTrue(config["HostConfig"]["ReadonlyRootfs"])
        self.assertEqual(config["Env"], old["Config"]["Env"])
        self.assertEqual(config["Healthcheck"]["Test"], ["CMD", "/usr/local/bin/relume-tv", "serve", "-healthcheck", "-http-port", "80"])
        self.assertEqual(old, before)

    def test_existing_explicit_mount_options_are_preserved(self):
        old = container()
        old["HostConfig"]["Mounts"] = [{"Type": "volume", "Source": "existing-anonymous-volume", "Target": "/data", "VolumeOptions": {"NoCopy": True}}]
        config = remote.clone_configuration(old, "new", "/relume-tv", 80)
        self.assertIsNone(config["HostConfig"]["Binds"])
        self.assertEqual(config["HostConfig"]["Mounts"], old["HostConfig"]["Mounts"])

    def test_bare_anonymous_bind_is_replaced_with_existing_volume_name(self):
        old = container()
        old["HostConfig"]["Binds"] = ["/data"]
        config = remote.clone_configuration(old, "new", "/relume-tv", 80)
        self.assertEqual(config["HostConfig"]["Binds"], ["existing-anonymous-volume:/data:rw"])

    def test_unsupported_layouts_and_mounted_executable_stop_before_update(self):
        for field, value in [("AutoRemove", True), ("NetworkMode", "bridge"), ("VolumesFrom", ["another"] )]:
            old = container()
            old["HostConfig"][field] = value
            with self.assertRaises(remote.UpdateError):
                remote.clone_configuration(old, "new", "/relume-tv", 80)
        old = container()
        with self.assertRaises(remote.UpdateError):
            remote.clone_configuration(old, "new", "/data/relume-tv", 80)

    def test_config_paths_and_start_flags(self):
        old = container()
        self.assertEqual(remote.state_path(old), ("/data/relume-tv.json", 33100, 80))
        old["Config"]["Cmd"] = ["serve", "--config=/data/custom.json", "-ui-port", "33300", "-http-port=8080"]
        self.assertEqual(remote.state_path(old), ("/data/custom.json", 33300, 8080))
        old["Config"]["Cmd"] = ["serve", "--headless"]
        with self.assertRaises(remote.UpdateError):
            remote.state_path(old)

    def test_wrong_platform_is_rejected_without_docker_requests(self):
        class NoDocker:
            def json(self, *args):
                raise AssertionError("Docker contacted on unsupported host")
        with patch.object(remote.platform, "system", return_value="Linux"), patch.object(remote.platform, "machine", return_value="armv7l"):
            with self.assertRaises(remote.UpdateError):
                remote.inspect_installation(NoDocker(), "relume-tv")


class FakeDocker:
    def __init__(self, fail_candidate_stop=False):
        self.calls = []
        self.fail_candidate_stop = fail_candidate_stop

    def json(self, method, path, body=None):
        self.calls.append((method, path, body))
        if path == "/containers/old/json":
            return {"Name": "/relume-tv-backup", "State": {"Running": False}}
        return {}

    def request(self, method, path, body=None, **kwargs):
        self.calls.append((method, path, body))
        if self.fail_candidate_stop and path.startswith("/containers/new/stop"):
            raise remote.UpdateError("cannot stop candidate")
        return 204, b"", {}


class RollbackTests(unittest.TestCase):
    def test_stop_candidate_restore_config_rename_and_start_original(self):
        with tempfile.TemporaryDirectory() as temp:
            folder = Path(temp)
            (folder / "state-before.tar").write_bytes(b"saved-state")
            journal = {"old_id": "old", "new_id": "new", "name": "relume-tv", "state_path": "/data/relume-tv.json", "restart": {"Name": "always"}}
            docker = FakeDocker()
            remote.rollback(docker, folder, journal)
            paths = [call[1] for call in docker.calls]
            self.assertLess(paths.index("/containers/new/stop?t=10"), paths.index("/containers/new?v=false"))
            self.assertLess(paths.index("/containers/new?v=false"), paths.index("/containers/old/archive?path=%2Fdata"))
            self.assertEqual(paths[-1], "/containers/old/start")
            self.assertTrue(json.loads((folder / "transaction.json").read_text())["rolled_back"])
            count = len(docker.calls)
            remote.rollback(docker, folder, journal)
            self.assertEqual(len(docker.calls), count)

    def test_original_not_started_if_candidate_cannot_be_stopped(self):
        with tempfile.TemporaryDirectory() as temp:
            journal = {"old_id": "old", "new_id": "new", "name": "relume-tv", "restart": {"Name": "always"}}
            docker = FakeDocker(fail_candidate_stop=True)
            with self.assertRaises(remote.UpdateError):
                remote.rollback(docker, Path(temp), journal)
            self.assertFalse(any(path == "/containers/old/start" for _, path, _ in docker.calls))


class BundleTests(unittest.TestCase):
    def test_payload_contains_only_binary_helper_and_manifest(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp)
            executable = bytearray(64)
            executable[:4] = b"\x7fELF"
            executable[18:20] = (183).to_bytes(2, "little")
            (root / "binary").write_bytes(executable)
            receipt = bundle.build(root / "binary", root / "installer.sh", "test-build")
            destination = root / "unpacked"
            destination.mkdir()
            manifest = local.unpack(root / "installer.sh", destination, receipt["payload_sha256"])
            self.assertEqual(manifest["version"], "test-build")
            self.assertEqual({p.name for p in destination.iterdir()}, {"relume-tv", "remote_update.py", "manifest.json"})
            self.assertEqual((destination / "relume-tv").read_bytes(), bytes(executable))
            with self.assertRaises(RuntimeError):
                local.unpack(root / "installer.sh", destination, "wrong-checksum")

    def test_host_key_validation_is_never_disabled(self):
        options = local.ssh_options(Path("/key"), Path("/known"))
        self.assertIn("StrictHostKeyChecking=yes", options)
        self.assertIn("HostKeyAlias=gepurzel-pi.local", options)
        self.assertIn("IdentitiesOnly=yes", options)
        self.assertIn("UserKnownHostsFile=/known", options)


class ApplyTests(unittest.TestCase):
    def test_complete_switch_and_verification_failure_rollback_without_live_docker(self):
        for succeeds in (True, False):
            with self.subTest(succeeds=succeeds), tempfile.TemporaryDirectory() as temp:
                folder = Path(temp)
                binary = b"test-build"
                (folder / "relume-tv").write_bytes(binary)
                (folder / "manifest.json").write_text(json.dumps({"version": "work-test", "binary_sha256": hashlib.sha256(binary).hexdigest()}))
                archive_buffer = io.BytesIO()
                with tarfile.open(fileobj=archive_buffer, mode="w") as archive:
                    state = b'{"apiUsers":{"old-tv-token":{}},"bridgePro":{"appKey":"test-old-key"}}'
                    member = tarfile.TarInfo("relume-tv.json")
                    member.size = len(state)
                    archive.addfile(member, io.BytesIO(state))

                class Engine(FakeDocker):
                    def json(self, method, path, body=None):
                        if path.startswith("/containers/create?"):
                            self.calls.append((method, path, body))
                            return {"Id": "new"}
                        if path == "/containers/new/json":
                            self.calls.append((method, path, body))
                            return {"State": {"Running": succeeds}}
                        return super().json(method, path, body)

                    def request(self, method, path, body=None, **kwargs):
                        if method == "GET" and "/archive?" in path:
                            self.calls.append((method, path, body))
                            return 200, archive_buffer.getvalue(), {}
                        return super().request(method, path, body, **kwargs)

                old = container()
                old["Id"] = "old"
                engine = Engine()
                plan = {"container": "relume-tv", "binary": "/usr/local/bin/relume-tv", "state_path": "/data/relume-tv.json", "ui_port": 33100, "http_port": 80}
                snapshots = [{"version": "old", "proPaired": True, "tvClients": ["test-tv"]},
                             {"version": "work-test", "proPaired": True, "tvClients": ["test-tv"]}]
                with patch.object(remote, "inspect_installation", return_value=(old, plan)), \
                     patch.object(remote, "command", return_value="relume-tv work-test"), \
                     patch.object(remote, "fetch_state", side_effect=snapshots), \
                     patch.object(remote.signal, "signal"), contextlib.redirect_stdout(io.StringIO()):
                    if succeeds:
                        remote.apply(engine, folder, "relume-tv")
                    else:
                        with self.assertRaises(remote.UpdateError):
                            remote.apply(engine, folder, "relume-tv")
                journal = json.loads((folder / "transaction.json").read_text())
                self.assertEqual(bool(journal.get("succeeded")), succeeds)
                self.assertEqual(bool(journal.get("rolled_back")), not succeeds)
                create = next(body for method, path, body in engine.calls if path.startswith("/containers/create?"))
                self.assertEqual(create["HostConfig"]["Binds"], ["existing-anonymous-volume:/data:rw"])
                paths = [path for _, path, _ in engine.calls]
                if succeeds:
                    self.assertNotIn("/containers/old/start", paths)
                    self.assertNotIn("/containers/new?v=false", paths)
                else:
                    self.assertEqual(paths[-1], "/containers/old/start")


if __name__ == "__main__":
    unittest.main()
