"""Local portion embedded in the single-file macOS shell installer."""
import argparse
import base64
import hashlib
import io
import json
import os
import re
import shlex
import shutil
import subprocess
import sys
import tarfile
import tempfile
from pathlib import Path

PAYLOAD_MARKER = "# RELUME_EMBEDDED_PAYLOAD\n"


def unpack(script, destination, expected_sha):
    text = Path(script).read_text()
    if PAYLOAD_MARKER not in text:
        raise RuntimeError("The installer has no embedded build.")
    encoded = "".join(line[2:] for line in text.split(PAYLOAD_MARKER, 1)[1].splitlines() if line.startswith("# "))
    payload = base64.b64decode(encoded, validate=True)
    if hashlib.sha256(payload).hexdigest() != expected_sha:
        raise RuntimeError("The installer payload is damaged. Nothing was transferred.")
    required = {"relume-tv", "remote_update.py", "manifest.json"}
    with tarfile.open(fileobj=io.BytesIO(payload), mode="r:gz") as archive:
        members = archive.getmembers()
        if {m.name for m in members} != required or len(members) != 3 or any(not m.isfile() for m in members):
            raise RuntimeError("Unexpected installer contents")
        for member in members:
            target = destination / member.name
            target.write_bytes(archive.extractfile(member).read())
            target.chmod(0o700 if member.name == "relume-tv" else 0o600)
    return json.loads((destination / "manifest.json").read_text())


def ssh_options(key, known_hosts):
    # HostKeyAlias reuses the already recorded Pi host key despite its new IP.
    # This never disables host-key checking or replaces a saved host key.
    return ["-i", str(key), "-o", "IdentitiesOnly=yes", "-o", "BatchMode=yes",
            "-o", "StrictHostKeyChecking=yes", "-o", "UserKnownHostsFile=" + str(known_hosts),
            "-o", "HostKeyAlias=gepurzel-pi.local", "-o", "ConnectTimeout=10",
            "-o", "ServerAliveInterval=10", "-o", "ServerAliveCountMax=3"]


def remote_python(program, args):
    target = "-" if program is None else shlex.quote(program)
    suffix = " ".join(shlex.quote(a) for a in args)
    invocation = "python3 " + target + " " + suffix
    return ("command -v python3 >/dev/null 2>&1 || { echo 'Python 3 is missing on the Pi.' >&2; exit 1; }; "
            "command -v docker >/dev/null 2>&1 || { echo 'No Docker installation found. Nothing changed.' >&2; exit 1; }; "
            "if docker info >/dev/null 2>&1; then exec " + invocation + "; "
            "elif sudo -n docker info >/dev/null 2>&1; then exec sudo -n " + invocation + "; "
            "else echo 'Docker access needs a one-time permission adjustment on the Pi. Nothing changed.' >&2; exit 1; fi")


def main(script, payload_sha):
    parser = argparse.ArgumentParser(description="Install the bundled relume-tv build on the existing Pi over SSH.")
    parser.add_argument("--inspect-only", action="store_true", help="only check SSH and the Docker layout")
    parser.add_argument("--host", default="192.168.2.170")
    parser.add_argument("--user", default="christoph")
    parser.add_argument("--container", default="relume-tv")
    args = parser.parse_args(sys.argv[2:])
    if not re.fullmatch(r"[a-z_][a-z0-9_-]*", args.user) or not re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9.:-]*", args.host):
        raise RuntimeError("Invalid SSH host or username")
    key = Path(os.environ.get("RELUME_SSH_KEY", str(Path.home() / "Documents/Codex/2026-11-03/referenced-chatgpt-conversation-this-is-an/work/ssh/relume_pi_ed25519"))).expanduser()
    known = Path(os.environ.get("RELUME_KNOWN_HOSTS", str(key.parent / "known_hosts"))).expanduser()
    if not key.is_file() or not known.is_file():
        raise RuntimeError("SSH key or saved Pi host key not found. Expected key: %s. Set RELUME_SSH_KEY/RELUME_KNOWN_HOSTS if moved." % key)
    for binary in ("ssh", "scp"):
        if not shutil.which(binary):
            raise RuntimeError(binary + " is not installed on this Mac")
    destination = args.user + "@" + args.host
    common = ssh_options(key, known)
    with tempfile.TemporaryDirectory(prefix="relume-pi-update-") as temp:
        folder = Path(temp)
        manifest = unpack(script, folder, payload_sha)
        print("Target:", destination, "| Build:", manifest["version"], flush=True)
        print("1/4 Checking SSH, architecture, Docker and the existing state volume…", flush=True)
        inspect = subprocess.run(["ssh"] + common + [destination, remote_python(None, ["--inspect", "--container", args.container])],
                                 input=(folder / "remote_update.py").read_text(), text=True, stdout=subprocess.PIPE)
        if inspect.returncode:
            raise RuntimeError("SSH/preflight failed. The Pi installation was not changed.")
        plan = json.loads(inspect.stdout)
        print("Found:", plan["container"], "|", plan["architecture"], "| Current image:", plan["image"], flush=True)
        if args.inspect_only:
            print("Checks passed. Inspection only: no files copied and no installation changed.")
            return
        print("2/4 Creating a private update/backup directory on the Pi…", flush=True)
        create = 'umask 077; mkdir -p "$HOME/.local/share/relume-tv-updates" && mktemp -d "$HOME/.local/share/relume-tv-updates/update.XXXXXXXX"'
        result = subprocess.run(["ssh"] + common + [destination, create], check=True, text=True, stdout=subprocess.PIPE)
        remote_dir = result.stdout.strip()
        if not re.fullmatch(r"/[A-Za-z0-9_./-]+", remote_dir):
            raise RuntimeError("Unexpected remote staging directory")
        print("3/4 Transferring the build and updater (no private key is copied)…", flush=True)
        subprocess.run(["scp", "-q"] + common + [str(folder / n) for n in ("relume-tv", "remote_update.py", "manifest.json")] +
                       [destination + ":" + remote_dir + "/"], check=True)
        print("4/4 Building the replacement image, backing up and applying the update…", flush=True)
        result = subprocess.run(["ssh"] + common + [destination, remote_python(remote_dir + "/remote_update.py", ["--apply", "--container", plan["container"]])])
        if result.returncode:
            print("Recovery files are on the Pi at:", remote_dir, file=sys.stderr)
            raise RuntimeError("Update did not finish successfully. Read the rollback result above; keep the terminal output.")
        print("\nFinished. Open http://%s:%d/ or http://relume-tv.local/" % (args.host, plan["ui_port"]), flush=True)


if __name__ == "__main__":
    try:
        main(sys.argv[1], EMBEDDED_PAYLOAD_SHA256)
    except (Exception, KeyboardInterrupt) as error:
        print("\nSTOP:", str(error) or "interrupted", file=sys.stderr)
        sys.exit(1)
