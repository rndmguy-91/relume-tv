#!/usr/bin/env python3
"""Run on the Pi: update one existing host-network Docker container with rollback.

No credentials leave the Pi. The original container and state archive are kept.
Only the selected relume-tv container is changed; no Docker volumes are removed.
"""
import argparse
import base64
import copy
import fcntl
import hashlib
import http.client
import io
import json
import os
import platform
import posixpath
import re
import shlex
import signal
import socket
import subprocess
import sys
import tarfile
import time
import urllib.parse
import urllib.request
from pathlib import Path


class UpdateError(Exception):
    pass


def command(args, capture=True):
    result = subprocess.run(args, text=True, stdout=subprocess.PIPE if capture else None,
                            stderr=subprocess.PIPE if capture else None)
    if result.returncode:
        # Do not print container inspection/configuration or environment secrets.
        detail = (result.stderr or "command failed").strip()[-1500:]
        raise UpdateError("%s: %s" % (args[0], detail))
    return (result.stdout or "").strip()


class UnixHTTP(http.client.HTTPConnection):
    def __init__(self, path):
        super().__init__("localhost", timeout=35)
        self.path = path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.path)


class Docker:
    def __init__(self):
        endpoint = os.environ.get("DOCKER_HOST") or command([
            "docker", "context", "inspect", "--format", "{{.Endpoints.docker.Host}}"])
        if not endpoint.startswith("unix://"):
            raise UpdateError("Only the local Docker Unix socket is supported; nothing changed.")
        self.socket = endpoint[len("unix://"):]
        self.version = ""
        version = self.json("GET", "/version")["ApiVersion"]
        if not re.fullmatch(r"\d+\.\d+", version):
            raise UpdateError("Invalid Docker API version")
        self.version = "/v" + version

    def request(self, method, path, body=None, raw=False, content_type=None, allowed=()):
        headers = {}
        if body is not None and not raw:
            body = json.dumps(body).encode()
            content_type = "application/json"
        if content_type:
            headers["Content-Type"] = content_type
        connection = UnixHTTP(self.socket)
        try:
            connection.request(method, self.version + path, body=body, headers=headers)
            response = connection.getresponse()
            data = response.read()
            if response.status >= 400 and response.status not in allowed:
                try:
                    message = json.loads(data).get("message", "Docker API error")
                except (ValueError, AttributeError):
                    message = "Docker API error"
                raise UpdateError("Docker %s %s: %s" % (method, path.split("?")[0], message))
            return response.status, data, dict(response.getheaders())
        finally:
            connection.close()

    def json(self, method, path, body=None):
        _, data, _ = self.request(method, path, body)
        return json.loads(data) if data else {}


def quote(value):
    return urllib.parse.quote(str(value), safe="")


def option(argv, name, default):
    names = (name, "-" + name)
    for i, value in enumerate(argv):
        if value in names:
            if i + 1 >= len(argv):
                raise UpdateError("Missing value for " + name)
            return argv[i + 1]
        if any(value.startswith(flag + "=") for flag in names):
            return value.split("=", 1)[1]
    return default


def under(path, parent):
    return path == parent or path.startswith(parent.rstrip("/") + "/")


def state_path(container):
    argv = (container["Config"].get("Entrypoint") or []) + (container["Config"].get("Cmd") or [])
    if any(v in ("-headless", "--headless", "-headless=true", "--headless=true") for v in argv):
        raise UpdateError("Headless installation found; this installer will not change its startup flags.")
    working = container["Config"].get("WorkingDir") or "/"
    path = option(argv, "-config", "relume-tv.json")
    if not path.startswith("/"):
        path = posixpath.join(working, path)
    return posixpath.normpath(path), int(option(argv, "-ui-port", "0")) or 33100, int(option(argv, "-http-port", "80"))


def clone_configuration(container, image, binary, http_port):
    """Preserve runtime options and explicitly reuse every anonymous volume."""
    config = copy.deepcopy(container["Config"])
    host = copy.deepcopy(container["HostConfig"])
    if host.get("NetworkMode") != "host" or host.get("AutoRemove") or host.get("VolumesFrom"):
        raise UpdateError("Unsupported Docker layout (need host networking, no auto-remove/volumes-from). Nothing changed.")
    if (config.get("Labels") or {}).get("com.docker.swarm.service.id"):
        raise UpdateError("Swarm-managed containers must be updated through Swarm. Nothing changed.")
    binds = list(host.get("Binds") or [])
    mounts = list(host.get("Mounts") or [])
    targets = {m.get("Target") for m in mounts}
    targets.update(host.get("Tmpfs") or {})
    for binding in binds:
        pieces = binding.split(":")
        if len(pieces) > 1:
            targets.add(pieces[1])
    for mount in container.get("Mounts", []):
        kind, dest = mount["Type"], mount["Destination"]
        if kind not in ("bind", "volume", "tmpfs"):
            raise UpdateError("Unsupported mount type: " + kind)
        if under(binary, dest):
            raise UpdateError("The executable is mounted from outside the image. Nothing changed.")
        if dest in targets or kind == "tmpfs":
            continue
        # A VOLUME declared by the old image can be anonymous. Reusing its exact
        # name is essential: otherwise Docker would silently create fresh state.
        source = mount.get("Name") if kind == "volume" else mount.get("Source")
        if not source:
            raise UpdateError("Cannot preserve mount " + dest)
        binds = [b for b in binds if b != dest]
        mode = mount.get("Mode") or ("rw" if mount.get("RW") else "ro")
        binds.append(source + ":" + dest + ":" + mode)
        targets.add(dest)
    host["Binds"] = binds or None
    config["Image"] = image
    health = copy.deepcopy(config.get("Healthcheck") or {})
    health["Test"] = ["CMD", binary, "serve", "-healthcheck", "-http-port", str(http_port)]
    config["Healthcheck"] = health
    config["HostConfig"] = host
    return config


def executable(docker, container):
    path = container.get("Path", "")
    if posixpath.basename(path) != "relume-tv":
        raise UpdateError("Container does not directly run relume-tv; refusing to guess its executable.")
    if path.startswith("/"):
        candidates = [path]
    elif "/" in path:
        candidates = [posixpath.normpath(posixpath.join(container["Config"].get("WorkingDir") or "/", path))]
    else:
        env = dict(item.split("=", 1) for item in (container["Config"].get("Env") or []) if "=" in item)
        search = env.get("PATH", "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
        candidates = [posixpath.normpath(posixpath.join(directory, path)) for directory in search.split(":") if directory.startswith("/")]
    for candidate in candidates:
        if not re.fullmatch(r"/[A-Za-z0-9_./-]+", candidate):
            raise UpdateError("Unusual executable path needs manual review. Nothing changed.")
        status, _, headers = docker.request("HEAD", "/containers/%s/archive?path=%s" % (container["Id"], quote(candidate)), allowed=(404,))
        if status == 200:
            encoded = next((v for k, v in headers.items() if k.lower() == "x-docker-container-path-stat"), "")
            try:
                mode = json.loads(base64.b64decode(encoded))["mode"]
            except (ValueError, KeyError):
                raise UpdateError("Cannot confirm the container executable type")
            if mode & (1 << 27):  # Go os.ModeSymlink
                raise UpdateError("Symlink executable needs a manual update; nothing changed.")
            return candidate
    raise UpdateError("Could not find the relume-tv executable in the container.")


def inspect_installation(docker, hint):
    if platform.system() != "Linux" or platform.machine() not in ("aarch64", "arm64"):
        raise UpdateError("This package requires 64-bit ARM Linux. Nothing changed.")
    containers = docker.json("GET", "/containers/json?all=true")
    exact = [c for c in containers if "/" + hint in c.get("Names", [])]
    candidates = exact or [c for c in containers if "relume-tv" in c.get("Image", "") or any("relume" in n for n in c.get("Names", []))]
    if len(candidates) != 1:
        raise UpdateError("Need exactly one relume-tv container; found %d. Nothing changed." % len(candidates))
    container = docker.json("GET", "/containers/%s/json" % candidates[0]["Id"])
    if not container["State"].get("Running"):
        raise UpdateError("The original container is not running. Nothing changed.")
    image = docker.json("GET", "/images/%s/json" % quote(container["Image"]))
    if image.get("Architecture") != "arm64" or image.get("Os") != "linux":
        raise UpdateError("The existing image is not Linux/ARM64. Nothing changed.")
    binary = executable(docker, container)
    path, ui_port, http_port = state_path(container)
    if not any(m["Type"] in ("bind", "volume") and under(path, m["Destination"]) for m in container.get("Mounts", [])):
        raise UpdateError("The state file is not in a persistent volume/bind mount. Nothing changed.")
    clone_configuration(container, container["Image"], binary, http_port)
    status, _, _ = docker.request("HEAD", "/containers/%s/archive?path=%s" % (container["Id"], quote(path)), allowed=(404,))
    if status != 200:
        raise UpdateError("The existing state file was not found. Nothing changed.")
    return container, {"container": container["Name"].lstrip("/"), "id": container["Id"], "state_path": path,
                       "binary": binary, "ui_port": ui_port, "http_port": http_port,
                       "architecture": "arm64", "image": container["Config"]["Image"]}


def save_json(path, data):
    temp = path.with_suffix(path.suffix + ".tmp")
    with temp.open("w") as stream:
        json.dump(data, stream, indent=2)
    temp.chmod(0o600)
    os.replace(temp, path)


def fetch_state(port):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open("http://127.0.0.1:%d/api/state" % port, timeout=15) as response:
        return json.load(response)


def rollback(docker, folder, journal):
    if journal.get("rolled_back"):
        print("This transaction was already rolled back; nothing changed.", flush=True)
        return
    # Confirm the recovery container exists before touching the candidate.
    docker.json("GET", "/containers/%s/json" % journal["old_id"])
    errors = []
    new = journal.get("new_id")
    if not new and journal.get("candidate_name"):
        status, data, _ = docker.request("GET", "/containers/%s/json" % quote(journal["candidate_name"]), allowed=(404,))
        if status == 200:
            candidate = json.loads(data)
            if candidate["Config"]["Image"] != journal["new_image"]:
                raise UpdateError("Candidate name belongs to an unexpected image; refusing to remove it.")
            new = candidate["Id"]
    if new:
        try:
            docker.request("POST", "/containers/%s/stop?t=10" % new, allowed=(304, 404))
            docker.request("DELETE", "/containers/%s?v=false" % new, allowed=(404,))
        except Exception as error:
            errors.append(str(error))
    # Never restart the original if the candidate could still own the ports.
    if errors:
        raise UpdateError("Could not stop the candidate; manual rollback required: " + "; ".join(errors))
    old = journal["old_id"]
    if (folder / "state-before.tar").exists():
        docker.request("POST", "/containers/%s/stop?t=10" % old, allowed=(304,))
        archive = (folder / "state-before.tar").read_bytes()
        docker.request("PUT", "/containers/%s/archive?path=%s" % (old, quote(posixpath.dirname(journal["state_path"]))),
                       archive, raw=True, content_type="application/x-tar")
    current = docker.json("GET", "/containers/%s/json" % old)
    if current["Name"].lstrip("/") != journal["name"]:
        docker.json("POST", "/containers/%s/rename?name=%s" % (old, quote(journal["name"])))
    docker.json("POST", "/containers/%s/update" % old, {"RestartPolicy": journal["restart"]})
    docker.request("POST", "/containers/%s/start" % old, allowed=(304,))
    journal["rolled_back"] = True
    save_json(folder / "transaction.json", journal)


def apply(docker, folder, hint):
    manifest = json.loads((folder / "manifest.json").read_text())
    binary_data = (folder / "relume-tv").read_bytes()
    if hashlib.sha256(binary_data).hexdigest() != manifest["binary_sha256"]:
        raise UpdateError("Build checksum mismatch. Nothing changed.")
    (folder / "relume-tv").chmod(0o755)  # executable for the container's existing user
    container, plan = inspect_installation(docker, hint)
    stamp = time.strftime("%Y%m%d-%H%M%S") + "-" + str(os.getpid())
    old_tag, new_tag = "relume-tv-backup:" + stamp, "relume-tv-local:" + stamp
    print("Building the update from the existing local image (no base-image download).", flush=True)
    command(["docker", "image", "tag", container["Image"], old_tag])
    (folder / "Dockerfile").write_text("FROM %s\nCOPY relume-tv %s\n" % (old_tag, plan["binary"]))
    (folder / ".dockerignore").write_text("*\n!relume-tv\n!Dockerfile\n")
    command(["docker", "build", "--pull=false", "--network=none", "-t", new_tag, str(folder)], capture=False)
    version = command(["docker", "run", "--rm", "--network=none", "--entrypoint", plan["binary"], new_tag, "version"])
    if manifest["version"] not in version:
        raise UpdateError("The candidate image did not report the expected build. Original is still running.")
    print("Verified candidate:", version, flush=True)
    save_json(folder / "container-before.json", container)
    replacement = clone_configuration(container, new_tag, plan["binary"], plan["http_port"])
    candidate_name = plan["container"] + "-candidate-" + stamp
    journal = {"old_id": container["Id"], "name": plan["container"], "restart": container["HostConfig"]["RestartPolicy"],
               "state_path": plan["state_path"], "new_image": new_tag, "old_image": old_tag, "candidate_name": candidate_name}
    save_json(folder / "transaction.json", journal)
    previous_state = None
    try:
        previous_state = fetch_state(plan["ui_port"])
    except Exception:
        pass  # The existing certificate fault can make the old dashboard slow.
    try:
        created = docker.json("POST", "/containers/create?name=" + quote(candidate_name), replacement)
        journal["new_id"] = created["Id"]
        save_json(folder / "transaction.json", journal)
        docker.json("POST", "/containers/%s/update" % container["Id"], {"RestartPolicy": {"Name": "no", "MaximumRetryCount": 0}})
        print("Stopping the original container and saving its state…", flush=True)
        docker.request("POST", "/containers/%s/stop?t=15" % container["Id"])
        journal["old_stopped"] = True
        save_json(folder / "transaction.json", journal)
        _, archive, _ = docker.request("GET", "/containers/%s/archive?path=%s" % (container["Id"], quote(plan["state_path"])))
        with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
            regular = [member for member in tar.getmembers() if member.isfile()]
            if len(regular) != 1 or posixpath.basename(regular[0].name) != posixpath.basename(plan["state_path"]):
                raise UpdateError("Unexpected configuration backup archive")
            json.load(tar.extractfile(regular[0]))  # Verify the backup is valid JSON.
        (folder / "state-before.tar").write_bytes(archive)
        (folder / "state-before.tar").chmod(0o600)
        docker.json("POST", "/containers/%s/rename?name=%s" % (container["Id"], quote(plan["container"] + "-backup-" + stamp)))
        journal["old_renamed"] = True
        save_json(folder / "transaction.json", journal)
        docker.json("POST", "/containers/%s/rename?name=%s" % (journal["new_id"], quote(plan["container"])))
        docker.request("POST", "/containers/%s/start" % journal["new_id"])
        print("Checking the new dashboard (up to 120 seconds)…", flush=True)
        deadline = time.monotonic() + 120
        last_error = "dashboard did not respond"
        while time.monotonic() < deadline:
            current = docker.json("GET", "/containers/%s/json" % journal["new_id"])
            if not current["State"].get("Running"):
                raise UpdateError("The new container stopped before verification")
            try:
                state = fetch_state(plan["ui_port"])
                if manifest["version"] not in state.get("version", ""):
                    raise UpdateError("Dashboard reports a different build")
                if previous_state and previous_state.get("proPaired") and not state.get("proPaired"):
                    raise UpdateError("The existing bridge pairing was not loaded")
                if previous_state and set(previous_state.get("tvClients") or []) != set(state.get("tvClients") or []):
                    raise UpdateError("TV pairing changed unexpectedly")
                break
            except Exception as error:
                last_error = str(error)
                time.sleep(2)
        else:
            raise UpdateError(last_error)
        journal["succeeded"] = True
        save_json(folder / "transaction.json", journal)
    except BaseException:
        print("Update failed or interrupted. Restoring the original container…", flush=True)
        for sig in (signal.SIGHUP, signal.SIGTERM, signal.SIGINT):
            signal.signal(sig, signal.SIG_IGN)
        rollback(docker, folder, journal)
        print("Original container and saved pairing restored.", flush=True)
        raise
    labels = container["Config"].get("Labels") or {}
    service = labels.get("com.docker.compose.service")
    if service:
        # Never silently rewrite the user's original Compose configuration.
        override = folder / "compose.local-image.yaml"
        try:
            override.write_text("services:\n  %s:\n    image: %s\n" % (json.dumps(service), json.dumps(new_tag)))
            override.chmod(0o644)
            print("Compose installation: use this image override for future Compose updates:", str(override), flush=True)
            configs = labels.get("com.docker.compose.project.config_files", "").split(",")
            project = labels.get("com.docker.compose.project", "")
            if project and configs and all(configs):
                compose = ["docker", "compose", "-p", project]
                for config in configs + [str(override)]:
                    compose += ["-f", config]
                compose += ["up", "-d", "--no-deps", "--no-build", service]
                print("Future Compose command:", " ".join(shlex.quote(v) for v in compose), flush=True)
        except OSError:
            print("Note: original Compose files are unchanged; point future Compose updates to image " + new_tag, flush=True)
    print("Update successful. Old container/image and state backup remain on the Pi.", flush=True)
    print("Backup directory:", str(folder), flush=True)
    print("Manual rollback: sudo python3 %s --rollback" % shlex.quote(str(folder / "remote_update.py")), flush=True)
    print("Dashboard is available on the existing IP at port %d." % plan["ui_port"], flush=True)
    print("Local name: http://relume-tv.local/ (requires mDNS on your network).", flush=True)
    print("If lights do not follow: toggle Ambilight off and back to Follow video, then use Repair connection if needed.", flush=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--inspect", action="store_true")
    parser.add_argument("--apply", action="store_true")
    parser.add_argument("--rollback", action="store_true")
    parser.add_argument("--container", default="relume-tv")
    args = parser.parse_args()
    os.umask(0o077)
    folder = Path(__file__).resolve().parent
    docker = Docker()
    if args.inspect:
        _, plan = inspect_installation(docker, args.container)
        print(json.dumps(plan))
    elif args.rollback:
        lock = (folder.parent / "update.lock").open("a")
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        journal = json.loads((folder / "transaction.json").read_text())
        rollback(docker, folder, journal)
        print("Original container and pairing restored.")
    elif args.apply:
        lock = (folder.parent / "update.lock").open("a")
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        def interrupted(_signum, _frame):
            raise KeyboardInterrupt("Update interrupted")
        for sig in (signal.SIGHUP, signal.SIGTERM):
            signal.signal(sig, interrupted)
        apply(docker, folder, args.container)
    else:
        parser.error("choose --inspect, --apply or --rollback")


if __name__ == "__main__":
    try:
        main()
    except (Exception, KeyboardInterrupt) as error:
        print("ERROR:", str(error) or "interrupted", file=sys.stderr, flush=True)
        sys.exit(1)
