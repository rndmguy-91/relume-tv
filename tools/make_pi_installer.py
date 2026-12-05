#!/usr/bin/env python3
"""Build a single shell installer containing the tested ARM64 binary, never SSH keys."""
import argparse
import base64
import hashlib
import io
import json
import tarfile
from pathlib import Path


def build(binary, output, version):
    root = Path(__file__).resolve().parent
    binary_bytes = binary.read_bytes()
    if binary_bytes[:4] != b"\x7fELF" or int.from_bytes(binary_bytes[18:20], "little") != 183:
        raise ValueError("Expected a Linux ARM64 ELF executable")
    files = {
        "relume-tv": binary_bytes,
        "remote_update.py": (root / "pi_update_remote.py").read_bytes(),
        "manifest.json": json.dumps({"version": version, "architecture": "arm64",
                                     "binary_sha256": hashlib.sha256(binary_bytes).hexdigest()}).encode(),
    }
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as archive:
        for name, contents in files.items():
            member = tarfile.TarInfo(name)
            member.size = len(contents)
            member.mode = 0o700 if name == "relume-tv" else 0o600
            archive.addfile(member, io.BytesIO(contents))
    payload = buffer.getvalue()
    sha = hashlib.sha256(payload).hexdigest()
    source = (root / "pi_update_local.py").read_text()
    header = ("#!/bin/bash\nset -euo pipefail\n"
              "command -v python3 >/dev/null 2>&1 || { echo 'Python 3 is required on the Mac.' >&2; exit 1; }\n"
              "exec python3 - \"$0\" \"$@\" <<'RELUME_PYTHON'\n"
              "EMBEDDED_PAYLOAD_SHA256 = " + repr(sha) + "\n" + source + "\nRELUME_PYTHON\n"
              "# RELUME_EMBEDDED_PAYLOAD\n")
    encoded = base64.b64encode(payload).decode()
    output.parent.mkdir(parents=True, exist_ok=True)
    output.write_text(header + "".join("# " + encoded[i:i+100] + "\n" for i in range(0, len(encoded), 100)))
    output.chmod(0o700)
    return {"file": str(output), "bytes": output.stat().st_size, "payload_sha256": sha, "version": version}


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--binary", type=Path, required=True)
    parser.add_argument("--output", type=Path, required=True)
    parser.add_argument("--version", required=True)
    args = parser.parse_args()
    print(json.dumps(build(args.binary, args.output, args.version)))
