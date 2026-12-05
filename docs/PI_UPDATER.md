# Single-file Pi updater

The generated `dist/relume-pi-update.sh` contains the Linux/ARM64 application
binary and updater. It never contains an SSH private key or runtime credentials.
Run it in the Mac's normal Terminal, where SSH/network access is available:

```sh
bash /absolute/path/to/relume-pi-update.sh
```

It defaults to `christoph@192.168.2.170`, the previously created key at
`~/Documents/Codex/2026-11-03/referenced-chatgpt-conversation-this-is-an/work/ssh/relume_pi_ed25519`,
and the adjacent `known_hosts`. Set `RELUME_SSH_KEY` and `RELUME_KNOWN_HOSTS` if
these files were moved. Host-key checking is mandatory; the recorded
`gepurzel-pi.local` host key is reused for this Pi's IP. No unknown host key is
automatically accepted. The key stays on the Mac and is never copied to the Pi.

## What happens

1. Check SSH, Linux/ARM64, Docker access, the exact relume-tv container,
   executable location and persistent state mount. `--inspect-only` stops here.
2. Transfer the build/helper into a private directory under
   `~/.local/share/relume-tv-updates/` on the Pi. Validate the build checksum.
3. Build a replacement image from the existing local image with only the binary
   replaced. No base image or source repository is downloaded. Test the new
   binary's version in an isolated temporary container.
4. Clone the existing container configuration, preserving environment, host
   networking, restart policy and mounts. Explicitly reuse anonymous data volumes.
   A candidate container is created before the original is stopped.
5. Disable restart of the retained recovery container, stop it, and save the
   configuration as a private tar archive on the Pi. Rename the original to a
   backup name, give the candidate the original name and start it.
6. Wait up to 120 seconds for the expected dashboard build, checking that the
   existing paired bridge/TV state was loaded. The old certificate fault is
   repaired separately through the new dashboard action; zero lights while that
   fault persists does not make the software update fail.
7. On failure/interruption, stop/remove the candidate without removing volumes,
   restore the saved state and restart the original with its prior restart policy.
   If Docker itself is unavailable or candidate shutdown fails, stop and report
   the recovery directory instead of risking two active bridge emulators.

The original container, image tag, inspection snapshot and state archive remain
on the Pi. The snapshot/archive can contain credentials and are kept private;
they are not returned to the Mac or committed to Git. The helper prints a manual
rollback command using the retained transaction record. A power outage or loss
of the Docker daemon during the switch can still require that manual recovery.

The first updater intentionally supports the existing host-network Docker layout
on 64-bit ARM only. Native/systemd installations, Swarm, auto-remove containers,
mounted executables, non-persistent state, ambiguous container selection and
other architectures stop before the original installation is changed.
Docker access must already work for the SSH user or via passwordless `sudo -n`;
the updater does not alter sudo permissions or request an administrator password.

For Compose-managed containers the original Compose files are left untouched.
The update is a new image and replacement runtime container; an image override
and a suggested future Compose command are saved/printed. Use that override on
future Compose recreations, otherwise the original Compose image may replace
the custom build. Keep the backup container until hardware verification is done.

## Build and validate the installer

Build the ARM64 executable with the desired application version, then:

```sh
python3 tools/make_pi_installer.py \
  --binary dist/relume-tv-linux-arm64-installer \
  --output dist/relume-pi-update.sh --version work-4713b2f
python3 -m unittest discover -s tests -p test_pi_update.py -v
bash -n dist/relume-pi-update.sh
bash dist/relume-pi-update.sh --help
```

The generated shell script embeds a checksummed tar archive with exactly the
binary, remote helper and manifest. Unpacking rejects unexpected members and
never extracts archive-supplied paths. Unit tests cover retained named/anonymous
mounts, unchanged restart/environment settings, incompatible layouts, config
paths, rollback ordering, failed candidate shutdown, payload integrity and
mandatory SSH host-key verification. These tests use no live Docker daemon or Pi.

The script has been checked locally, but the live deployment/rollback and real
Docker image build cannot be exercised from the restricted work environment.
