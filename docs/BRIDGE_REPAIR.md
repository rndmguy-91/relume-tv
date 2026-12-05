# Bridge repair

The dashboard's **Repair connection** button repeats only the Bridge Pro side of
pairing. It preserves relume-tv's emulated bridge identity, TV tokens and light
assignments. It does not factory-reset the physical bridge or re-run TV discovery.

Open **http://relume-tv.local/** after installing the updated build. The original
IP/port URL remains available. The configured browser name is accepted by the
repair origin guard, but arbitrary DNS names are not. The .local name uses mDNS
on the local network; across VLANs, mDNS forwarding and HTTP connectivity are
required. See the README's local-address section for custom names and disabling it.

## Flow

1. Use the existing bridge IP or enter its new private IPv4 address.
2. Read the candidate certificate, pin it, and query the unauthenticated short
   config over that pin. Reject non-Pro models and a different bridge ID.
3. Show **Press the bridge link button now**. Poll the pairing API every three
   seconds, retrying only Hue error 101 (button not pressed).
4. Verify the new application key against the bridge resource, including its ID.
5. Atomically save the replacement pairing and install the new light provider.

The job has a 90-second deadline. Closing/reloading the browser does not stop it;
reopen the dialog to see its status. **Cancel repair** cancels the exact current
job. Failed attempts retain the previous local credentials. A physical-button
pairing can still have created an unused app entry on the bridge before a later
verification, cancellation or disk failure; repair never deletes bridge entries.

Existing entertainment sessions switch to the new credentials on their next
activation. If needed, toggle Ambilight off and back to Follow video on the TV.

## Development

All UI files are plain JavaScript/CSS, embedded in the Go binary. Install the Go
version required by `backend/go.mod` (or a newer patch in that release series).

```sh
make build
make test
node --check ui/app.js
node --check ui/repair.js
node --test tests/repair-ui.test.cjs
make check
```

`make test` syncs UI assets before running the race detector. Repair manager
tests cover successful persistence, unchanged TV state, timeout/cancellation,
wrong bridge/model, invalid keys, failed verification and a concurrent reconnect.
Config tests cover write-failure rollback. HTTP tests cover origin/content-type
guards, malformed requests, status, start and cancellation. TLS client tests need
permission to bind local loopback sockets; a sandbox that denies socket binding
cannot run the complete suite or host a browser preview.

The optional Node tests exercise the real dialog controller with a minimal DOM
adapter: preserving an edited IP across refreshes, link-button guidance, job-ID
cancellation, rejected public IPs, reopening a job, and an unconfirmed cancel
after a connection loss. They do not replace browser layout/accessibility checks.

Do not use the production state file for development. It contains credentials.
Hardware integration and multicast discovery should be checked on the Linux
target; the development Mac must not advertise a second emulated bridge on the LAN.

## Later installation

For the prepared single-file SSH updater, see [PI_UPDATER.md](PI_UPDATER.md).

The source is stored in the fork. Nothing needs to be installed on the Raspberry
Pi during development. A local Docker build uses the existing Containerfile:

```sh
docker build -f Containerfile -t relume-tv:bridge-repair .
```

On the Linux target, keep the current container's host networking and state-volume
mount, and replace only the image with the tested build. Keep the original image
and a secure copy of the state file for rollback. Do not start a parallel production
container on ports 80/2100/33100. A normal service restart may require toggling the
TV's Ambilight style to resume the stream.

For a Raspberry Pi with 64-bit Linux, a binary can also be cross-compiled without
Docker (this is a binary build, not a container image):

```sh
make ui
cd backend
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o ../dist/relume-tv-linux-arm64 ./cmd/relume-tv
```

## Validation in the development workspace

- Local macOS binary and Linux/ARM64 cross-build succeeded with Go 1.27.4.
- `go vet ./...` passed.
- Race-enabled tests passed for `cmd/relume-tv`, `internal/config` and
  `internal/repair`.
- Race-enabled HTTP recorder/asset tests passed in `internal/webui` using
  `-run 'TestRepair|TestIndex|TestBuiltUIRouting|TestAppJSReferencesEndpoints|TestServer_State'`.
- Five dialog-controller tests passed with `node --test tests/repair-ui.test.cjs`;
  both UI scripts also passed syntax checks.
- Local-name tests passed with the race detector: direct mDNS A/ANY answers,
  unchanged Hue records, hostname validation, alias-only UI routing on port 80,
  actual UI assets/repair requests through that route, and exact-origin guards.
- The complete `make test` was attempted. Socket-based TCP/UDP/TLS tests were
  blocked by this workspace's socket-binding restrictions (`operation not permitted`).
  Hardware pairing and browser layout have not been tested here.
- `make hooks` and `make check` were attempted but could not resolve the upstream
  ship repository from the restricted shell network. The full ship gate remains
  to be run in an unrestricted development environment before release.
- No production container, bridge configuration or Raspberry Pi was changed.
