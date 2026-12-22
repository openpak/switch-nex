# Deploy — switch-nexd to the production host (arm64)

The deployable artifact is `switch-nexd-arm64` (static, CGO off), wrapped by
`Dockerfile.deploy` into `localhost/switch-nexd:latest` on the host. The
deployed shape is **host-networking**: one
`switch-nexd` container serving every title, quadlet `openpak-switch-nexd.service`
(a **user** unit — `systemctl --user`, not the system manager), Traefik SNI for
the auth stage, secure ports bound by the process itself on the host netns
(`Network=host`, no `PublishPort=`), so the server sees each client's real
source address — the P2P stations it synthesises name the client, not a
forwarder.

Host access: `ssh <prod-host>`.

## 0. Push to `main` (or push a tag)

`.github/workflows/release.yml` runs the checks, builds both arches from
`Dockerfile`, and publishes `ghcr.io/openpak/switch-nex:latest` (and `:sha-<short>`)
on pushes to `main`. Tagging `vX.Y.Z` also publishes `:X.Y.Z` and `:X.Y`.

**Pushing to `main` is the deploy.** The per-title quadlets track `:latest` and
`openpak-switch-drain-update.timer` rolls idle titles onto the new image without
dropping active sessions. Do not pin one-off `localhost/` custom images or tags in
production.

## 1. Build (from a dev machine)

```sh
GOWORK=off go test ./... && GOWORK=off go vet ./...
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o switch-nexd-arm64 ./cmd/switch-nexd
```

**Commit first.** Go stamps the binary with the commit it was built from and
whether the tree was dirty (`go version -m <binary> | grep vcs.`). A build from
uncommitted changes records `vcs.modified=true` and is traceable to nothing: it
is not the previous commit and not the next one, so "what is running in
production?" has no answer. Check the stamp before publishing, and after
deploying:

```sh
go version -m switch-nexd-arm64 | grep -E 'vcs\.(revision|modified)'
```

Local smoke test before shipping (no prod cert needed): self-signed dev
cert, station address 127.0.0.1, one `-only <title>`.

## 2. Publish the image (registry path — this is what production runs)

Production runs `ghcr.io/openpak/switch-nex` from the registry. Build and
publish from a dev machine:

```sh
podman build --platform linux/arm64 -f Dockerfile.deploy \
  -t ghcr.io/openpak/switch-nex:vX.Y.Z -t ghcr.io/openpak/switch-nex:latest .
gh auth token | podman login ghcr.io -u <user> --password-stdin
podman push ghcr.io/openpak/switch-nex:vX.Y.Z
podman push ghcr.io/openpak/switch-nex:latest
```

The build has no `RUN` steps — it copies the already-cross-compiled binary into
alpine — so an arm64 image builds on an x86 host without emulation.

The package is **private**, like every other openpak package. The production
host authenticates from `~/.config/containers/auth.json` (not the runtime
`auth.json`, which is empty); if a pull ever fails with a 403, that file is
where the credential lives.

The quadlets track `:latest` and auto-update (2026-09-26; before that they
named a pinned version, for the reason in the next paragraph). **Pin a title to
hold it back or to roll it back**, which is editing one line and restarting:

```
Image=ghcr.io/openpak/switch-nex:vX.Y.Z    # drop AutoUpdate=registry too
```

The danger a pin protected against is real and cost nothing to hit: on
2026-09-26 the registry's `:latest` was still v0.3.14 while production ran
v0.3.15, because hand-built releases had only ever pushed the version tag.
Turning auto-update on against that `:latest` would have reverted a fix
published an hour earlier. **Before trusting `:latest`, check it is not behind:**

```sh
podman pull -q ghcr.io/openpak/switch-nex:latest
podman image inspect ghcr.io/openpak/switch-nex:latest --format '{{.Digest}}'
```

`AutoUpdate=registry` is only defensible **because** of the split below: it
restarts the title that changed, not all 21. While one process served every
title, the five-minutely auto-update would have dropped every live console
session to pick up a tag nobody asked it to deploy, which is why it was off
until the titles were separated (both decided 2026-09-26, in that order).
A restart still drops the players in *that* title mid-match — pin it if that
matters for a release.

## 2c. One container per title (2026-09-26)

Each title is its own container and its own quadlet,
`openpak-switch-<title>.container` / `ContainerName=switch-<title>`, running the
same image with `-only <title>`. Generate them with
`sh deploy/make-quadlets.sh vX.Y.Z out/` — the list and its ports come from the
registry in `cmd/switch-nexd/main.go`, so a new title is named in one place. This is what the Wii U/3DS lineage has always
done (39 containers off one `ghcr.io/openpak/nex` image, selected by
`NEX_TITLE=`); the Switch side ran all 21 titles in one process until the split.

What it buys: a panic, a hang or a deploy touches one title instead of 21.

Three things the split needed, all of them easy to get wrong:

- **A recall table per title.** `-recall-file /state/recall.json` is now
  `%h/openpak/deploy/switch-nex/state/<title>/`. One shared file across 21
  titles is how two of them could hand each other a PID, since the by-title
  fallback claims "the title's latest login inside 30 s".
- **`VOICE_GATHERING_URLS` must list every title's healthz port.** The voice
  lookup answers for the whole *process*, so one port covered all 21 before;
  now it covers one. The website asks each URL in order and the first that
  knows wins, so the fix is the 21-entry list in the shared `.env` — no code.
- **The INPUT chain must admit the internal network to the healthz ports.**
  `-s 10.89.2.0/24 -p tcp --dport 22000:23099 -j ACCEPT`, inserted *before* the
  REJECT. This was missing entirely: only MK8D's 22152 had ever been opened, so
  the status page reported every other Switch title down and the voice lookup
  at 22322 was blocked. Insert by the number `iptables -L INPUT --line-numbers`
  gives for the REJECT — `iptables -S` output starts with the `-P` policy line,
  so its line numbers are one higher and inserting at one of them lands the rule
  *after* the REJECT, where it is dead.

Attach the same binary to a GitHub release (`gh release create vX.Y.Z
switch-nexd-arm64 mk8d-arm64 SHA256SUMS.txt`). The binary is not in git; the
release and the image are the two records of a build, and their hashes must
agree with `podman exec switch-nexd sha256sum /app/switch-nexd` in production.

## 2b. Ship + rebuild on the host (manual path, no registry needed)

```sh
scp switch-nexd-arm64 <prod-host>:openpak/deploy/switch-nex/
```

On the host — the build context is `~/openpak/deploy/switch-nex/` and the
Dockerfile is named `Dockerfile.deploy` (pass `-f`):

```sh
cd ~/openpak/deploy/switch-nex
podman build -f Dockerfile.deploy -t localhost/switch-nexd:latest .
```

## 2d. Updates wait for an empty title (2026-09-26)

`openpak-switch-drain-update.timer` replaced `AutoUpdate=registry` on these
units. Every two minutes `deploy/drain-update.sh` pulls `:latest` and, for each
title whose running digest differs, restarts it **only if nobody is on it** —
otherwise it says `deferred` and tries again on the next tick.

Busy means an established TCP connection on the title's auth or secure port:
switch-nexd holds one secure connection open for a whole play session, so
"connected" is a fair proxy for "playing". The ports come from the
`# openpak-ports=` marker the generator writes into each quadlet. The status
page's portcheck address is filtered out, or every title would look busy
forever.

`podman-auto-update.timer` stays enabled — it is still right for the stateless
services. Only the switch-* quadlets drop the label, and a container keeps the
label it was created with, so dropping it from the file needs one restart before
podman stops seeing the unit.

```sh
sh deploy/drain-update.sh --dry-run   # what it would do, touches nothing
systemctl --user start openpak-switch-drain-update.service   # force a tick
```

The updater checks the base Quadlet and the title’s `.container.d/*.conf` files
in filename order. It logs `pinned` and skips a title when the last `Image=`
differs from the configured update image, even for a local build tagged
`:latest`. After changing a pin, reload the user manager and check the dry run
before restarting an idle title.

## 2e. Traefik sends the console's address (PROXY protocol, 2026-10-10)

The auth stage arrives through Traefik's TCP passthrough router, so without help every
login comes from Traefik's address and a ticketless secure CONNECT can only be paired by
title (refused when two logins could be meant, `cmd/switch-nexd/recall.go`). From v0.3.21
the title listeners accept a PROXY header from a private/loopback peer, so each `nex-*`
TCP service in `traefik/dynamic.yml` carries:

```yaml
    nex-mario-kart-8-deluxe:
      loadBalancer:
        proxyProtocol:
          version: 2
        servers:
          - address: "host.containers.internal:22150"
```

Order matters: every title must run v0.3.21+ **before** its service gets the header (an
older switch-nexd reads the header as a broken TLS hello).

**It does not carry the console's address yet.** Traefik
itself is a rootless container behind `PublishPort`, and rootless podman's port forwarder
rewrites every source to the bridge (10.89.x), so the header Traefik writes names
10.89.x. switch-nexd treats that as "says nothing" and pairs ticketless CONNECTs by title
(claim once, refuse when ambiguous). The header turns useful the day Traefik sees real
sources (host network, or a source-preserving forwarder); nothing else changes then.
Check: `[<title>/auth] closed <addr>` names a public address once that is true.

## 3. Apply config + restart

- **New title**: register it in `cmd/switch-nexd/main.go` (registry), pick a
  port block from ports.md, then on the host:
  - Traefik `~/openpak/deploy/traefik/dynamic.yml`: one `nex-<title>` router
    (`HostSNI(g<id>-lp1.s.n.srv.nintendo.net)`, `tls.passthrough`) + service
    → `host.containers.internal:<base>`. Back up the file first
    (`dynamic.before-<change>-<date>.yml`). Traefik watches the file
    (`providers.watch: true`), so an edit applies without a restart;
  - firewall: the INPUT chain ends in a REJECT — the title's secure port must
    be in the multiport ACCEPT **before it** (add to the existing
    `--dports 22111,…` rule — or, since a multiport rule holds at most 15
    ports and the first is full, the second one after it:
    `--dports 22371,22381`), then persist
    (`sudo sh -c "iptables-save > /etc/iptables/rules.v4"`). With host
    networking there is no `PublishPort=` and no DNAT: this INPUT rule is the
    only thing standing between a console and the port. (2026-09-17 lesson:
    MK8D's 22151 was missing from that rule for weeks and nothing noticed,
    because published-port DNAT bypassed INPUT. The cutover would have
    blackholed exactly that port.)

```sh
systemctl --user daemon-reload        # picks up quadlet changes
systemctl --user restart openpak-switch-<title>.service
```

Rolling the whole lineage onto a new image is 21 pins, so do it with one loop
rather than 21 edits — and expect it to interrupt every title, which is the
thing per-title units exist to avoid. Prefer restarting only the titles the
release actually changes:

```sh
sed -i 's|switch-nex:v0\.3\.15|switch-nex:v0.3.16|' \
  ~/.config/containers/systemd/openpak-switch-*.container
systemctl --user daemon-reload
for u in ~/.config/containers/systemd/openpak-switch-*.container; do
  systemctl --user restart "$(basename "$u" .container).service"
done
```

**Host networking, why and how.** Behind published ports, rootless podman's
forwarder rewrote every source to the gateway, so Register could only
synthesise public stations naming the server's own bridge — the reason a room
held a mesh it could not form. With `Network=host` the process binds
`0.0.0.0:<secure>` itself (all ports >1024, fine unprivileged) and sees real
client addresses; the by-IP recall is exact again. Three wires keep working:

- **Traefik** (itself a rootless container on the `openpak` network) reaches
  the auth stage via `host.containers.internal:<base>` — resolved to
  `10.0.0.249` inside that container; `127.0.0.1` there would be Traefik
  itself. Note the auth stage therefore logs Traefik's address as the source;
  only the secure stage, which consoles dial directly, sees the client.
- **nx-baas**: the internal identity API is port 20070 inside that container
  (baked into the image, not an env-configured listener). The nx-baas quadlet
  publishes it on host loopback — `PublishPort=127.0.0.1:20070:20070` — and
  the quadlet passes `NX_INTERNAL_URL=http://127.0.0.1:20070`. A working
  chain logs `identity: resolving against http://127.0.0.1:20070 …`.
- **Identity enforcement is on by default** (`-require-identity=true`; the
  flag and the URL/key both accept `NX_*` env). The quadlet needs no new
  setting beyond the `NX_INTERNAL_URL` it already passes — but verify the
  startup line reads `identity: enforcing`, not `identity: DISABLED` and not
  the resolving-with-fallback line. A build started enforcing with no
  resolver refuses to start outright (`refusing to start`); that is the
  fail-closed gate, not a crash to work around. To disarm for an isolated
  probe only: `-require-identity=false` (or `NX_REQUIRE_IDENTITY=false`).
  Never disarm production: disarmed logins fall back to unproven names (the
  `login UNPROVEN` lines), which is impersonation, not anonymity.
- **Firewall**: INPUT accepts the fifteen secure ports via the multiport rule
  above; the 443→21443 REDIRECT that feeds Traefik is untouched. **INPUT must
  also accept 21081**, the 80→21081 REDIRECT target: a REDIRECT happens
  before the filter, so without it every plain-HTTP request from a console is
  rejected. Missing until 2026-09-24 — the console's connection test
  (`http://ctest.cdn.nintendo.net/`, one header) failed with 2160-6000 as
  soon as the nro redirected the whole `.nintendo.net` family, and with no
  NAT type every P2P title aborted at once (Golf 2618-0006). Persisted in
  `/etc/iptables/rules.v4` next to the 21443 line.

**The certificate names the station address.** The game reaches the auth stage by
hostname and the secure stage by the raw IP in the station URL, verifying the name both
times. `certs/nex.pem` therefore carries `IP:145.241.199.19` beside the DNS names; if
`-station-address` ever changes, reissue the leaf from `~/openpak/deploy/ca` with the new
IP (same key, SANs copied from the old leaf — the 2026-09-17 reissue left
`nex.pem.before-ipsan-20260917` beside it). Check with
`openssl s_client -connect <ip>:<secure> -CAfile ca.pem -verify_ip <ip>`.

**Recall persistence.** `-recall-file <path>` persists the IP-to-PID table that
lets a console re-CONNECT to a secure port without replaying a full login. Left
unset the table is memory-only and a restart refuses every console already
mid-session. The quadlet carries

```
Volume=%h/openpak/deploy/switch-nex/state:/state:Z
Exec=… -recall-file /state/recall.json
```

Check the mount is writable after any quadlet change
(`podman exec switch-nexd touch /state/.probe`): the flusher ignores write
errors, so an unwritable mount makes persistence silently do nothing.

## Rollback

Each deploy leaves a timestamped binary and image tag beside the live ones:

```sh
cd ~/openpak/deploy/switch-nex
ls switch-nexd-arm64.before-*                      # binaries
podman images localhost/switch-nexd                # tags
cp switch-nexd-arm64.before-<stamp> switch-nexd-arm64
podman build -f Dockerfile.deploy -t localhost/switch-nexd:latest .
cp ~/.config/containers/systemd/openpak-switch-nexd.container.before-<stamp> \
   ~/.config/containers/systemd/openpak-switch-nexd.container
systemctl --user daemon-reload && systemctl --user restart openpak-switch-nexd.service
```

## 4. Verify

- `systemctl --user is-active openpak-switch-nexd.service` and
  `podman logs switch-nexd` — one `serving auth :<base> secure :<base+1>
  healthz :<base+2>` line per title; `login pid=…`, `secure: connected`; `NotImplemented`
  lines are the live backlog.
- Per-title health, on the host (host networking, so loopback reaches it; the
  healthz ports are not in the INPUT ACCEPT and stay unreachable from outside):
  `for p in 22112 22132 22142 22152 22162 22172 22182 22192 22302 22312 22322 22332 22342 22352 22372 22382 22872; do curl -s -w ' %{http_code}\n' 127.0.0.1:$p/healthz; done`
  — every line `ok <title> auth=<base>/tls secure=<base+1>/tls 200`. A 503
  `down … not listening: auth|secure` names a title whose port failed to bind
  (the log has the bind error).
- Edge SNI handshake (auth stage through Traefik, passthrough — the cert
  served must be the OpenPak `*.s.n.srv.nintendo.net` leaf, NOT the nx-baas
  catch-all's per-hostname cert):
  `echo | openssl s_client -connect 145.241.199.19:443 -servername g<id>-lp1.s.n.srv.nintendo.net`

  **Take `g<id>` from the Traefik `dynamic.yml` on the host, never from
  memory.** An invented hostname reaches the catch-all, which answers TLS with
  a per-hostname cert and looks like a pass — it is the failure this check
  exists to catch, wearing the face of a success. If the CN comes back as the
  hostname you asked for rather than the wildcard, you routed to the wrong
  backend.

- **End to end, without a console:** `cmd/nexprobe` speaks the console's half —
  TLS with the title's SNI, the PRUDPLite handshake with its access-key
  signature, and a real TicketGranting login.

  ```sh
  go run ./cmd/nexprobe -addr 145.241.199.19:443 \
    -sni g2b309e01-lp1.s.n.srv.nintendo.net -key REDACTED_KEY -token fake
  ```

  `-token fake` sends a well-formed but unsigned token, which the server must
  carry to nx-baas and be told no about. Enforced (the production posture),
  that is a refusal — `login refused: id token not proven` — which is proof
  the identity call really happens. Disarmed, it is `login UNPROVEN (id token
  not proven)` instead; `(no token)` never leaves the process either way.
- Secure port direct dial (the console hits this straight from the station
  URL): `echo | openssl s_client -connect 145.241.199.19:<secure>`
- Any new 2306-xxxx on the console is a regression until triaged (SPEC.md
  error table).

## MHGU (22120)

Not servable here — its secure stage is raw PRUDP/UDP and its ticket is kerberos
v0. Its auth stage *is* wss on the shared SNI route, so the Traefik entry for
`g2896bd04-lp1.s.n.srv.nintendo.net` stays pointed at the nex-go container, which
now listens TCP there rather than UDP.

## From the previous README

## Deployment (current)

Runs on quilted-waffle as `openpak-switch-nexd.service`
(podman quadlet), serving every Switch-era title — auth through Traefik SNI,
with `Network=host`, so the secure ports are bound by
the server itself and clients arrive with their real addresses. Each title
also answers `GET /healthz` on its base+2 (e.g. `curl :22152/healthz` →
`ok mario-kart-8-deluxe auth=22150/tls secure=22151/tls`); 200 only while
both of its listeners are up, 503 `down …` otherwise. Ports per title:
the port plan (https://docs.openpak.org/contributors/ports/) or `switch-nexd -dump`. MHGU and
the Wii U / 3DS fleet remain on the nex-go lineage. MHGU is a hybrid — wss auth
like this lineage, but a raw PRUDP/UDP secure stage and a kerberos v0 ticket,
neither of which this lineage provides — and it shares its NEX code, and its
access key, with Pretendo's Monster Hunter XX server, which is on nex-go.


### Pair relay measurements

Switch NEX supports explicit per-title measurements on the shared Pia
matchmaking path. Eagle titles retain their own transport. Both lists below
default to empty and accept comma-separated exact title slugs. Configure
the shared connectivity client first. Restart with both lists unset to
return to direct stations only (also clear the legacy Duck probe switch).

* On an isolated test unit, set `SWITCH_NEX_RELAY_PROBE_TITLES=mario-kart-8-deluxe`
  to append an inactive candidate alongside direct stations. Compare traffic
  at the logged relay destination from both clients. Probes take precedence
  and never request forwarding. Do not enable probes on public matchmaking.
* `SWITCH_NEX_RELAY_TITLES` accepts a pair only when connectivity already
  reports a bound allocation for those participant leases. Read-only polling
  leaves pending proofs intact. No native Switch verifier currently
  supplies those bindings, so setting this alone cannot fix restrictive NAT.
  Never substitute a LAN address, a reported address or another socket's
  STUN result for a verified observation.

With TMPDIR set to a scratch directory, run
`tools/test-pair-relay.sh /path/to/connectivity` to test rejection of
inactive allocations and bidirectional loopback traffic using explicitly
supplied observations. Before enabling a title, confirm both clients probe
the candidate, verify each endpoint at that destination, and complete a
match with the direct route unavailable.

The verified path polls the private, title-scoped bound list once a second
outside matchmaking. A failed refresh clears eligibility and a snapshot
expires after three seconds. Auto-match prefers directly compatible rooms.
A restricted room needs current bindings to every incompatible peer. Station
responses keep direct candidates. A probe cannot qualify a restricted pair.
Set `HARBOR_RELAY_TEST_CLIENT` to the built Harbor relay-selfcheck executable
when running the integration test to also exercise two independent client
proofs, admission, forwarded bytes and release.

### Native Pia UDP relay (opt-in)

Switch NEX includes an opt-in authenticated UDP relay implementing Pia's native
`NexNatRelay` protocol (`NEX 0x03/0x06 GetRelaySignatureKey` + 44-byte
`0xF5 0xD0 0x00 0x00` datagrams signed with `MD5(SessionKey[4:20] || header[0:28] || payload[0:min(n, 50)])`).
It is **disabled by default** and mutually exclusive with Eagle, pair relays
(`SWITCH_NEX_RELAY_TITLES` / `SWITCH_NEX_RELAY_PROBE_TITLES`) and native probes
(`SWITCH_NEX_NATIVE_PROBE`).

* `SWITCH_NEX_NATIVE_RELAY_TITLES`: comma-separated exact title slugs to enable
  (for example `mario-kart-8-deluxe,super-smash-bros-ultimate`).
* `SWITCH_NEX_NATIVE_RELAY_ADDRESS`: public IPv4 literal (`address_type=2`) or
  DNS hostname (`address_type=1`) returned in `GetRelaySignatureKey`. Defaults
  to `-station-address`.
* `SWITCH_NEX_NATIVE_RELAY_PORT`: UDP port override. Defaults to `<title base + 4>`
  (auth `base`, secure `base+1`, healthz `base+2`, Eagle `base+3`, native relay
  `base+4`, rankings `base+5`).
* `SWITCH_NEX_NATIVE_RELAY_BIND`: optional local bind IP (defaults to all IPv4
  interfaces, or loopback when advertising a loopback address).
* `SWITCH_NEX_NATIVE_RELAY_GAME_SERVER_ID`: optional `uint32` override (hex
  `0x...` or decimal) returned in `GetRelaySignatureKey`; defaults to the title's
  port base.

A listener does not enable a client's relay implementation. For a pair that
fails the direct NAT compatibility check, both current secure connections must
have sent a parameterless `GetRelaySignatureKey` request while the native
listener was active. Matchmaking checks every incompatible pair against the
live room registration. Reconnecting requires a new request. Direct peers
remain eligible without one, and automatic searches prefer direct rooms.
A request establishes that the client asked for the descriptor. Verify
forwarding independently with packet and byte counter deltas during play.
The aggregate `native_requests` counter alone cannot confirm a working relay.

Sessions are registered on room create using the room's 32-byte `SessionKey`
and unregistered immediately when the gathering closes. Datagrams must carry an
active `(game_server_id, session_key_id)` pair, pass constant-time MD5
verification, and fall within `+-180s` of server time (Nintendo's `2000-01-01T00:00:00Z`
epoch, i.e. `Unix - 946684800`). Fallback destination
addresses are restricted to currently seated participants' NEX connection IPs.
Aggregate counters (`native_relay_sessions`, `native_relay_forwarded_packets`,
`native_relay_forwarded_bytes`, `native_relay_dropped_packets`,
`native_relay_bad_auth`, `native_relay_bad_timestamp`) appear on
`GET /internal/network`. Unset `SWITCH_NEX_NATIVE_RELAY_TITLES` to revert.

### Native NEX measurement

The [NAT traversal method 6 layout](https://github.com/kinnay/NintendoClients/wiki/NAT-Traversal-Protocol)
describes the response fields. It does not establish a working retail UDP
exchange. The default reply still declines native relay service. Only on a
separate test instance, `SWITCH_NEX_NATIVE_PROBE` accepts a JSON object with
`title`, `mode`, `address`, `port`, `address_type` and `game_server_id`.
Use measured values and a dedicated private IPv4 listener. No guessed
production mode is supplied. This is mutually exclusive with pair probes,
verified pair mode and Eagle. Unset the variable to revert.

For a two-client trace, compare native requests, rooms, joins and traversal
before and after the descriptor. Verify which client contacts the listener,
which socket it uses, the handshake and bidirectional gameplay. The OpenPak
socket proof and native descriptor are different protocols.

### Aggregate diagnostics

Set a dedicated `SWITCH_NEX_DIAGNOSTICS_KEY` of at least 32 bytes to enable
authenticated `GET /internal/network` on the health listener. Pakka reads
the counters using a bearer token. No player identifiers are returned.
NAT skips count candidate checks, including retries. Active relay bytes
and drops are gauges for currently bound sockets. Shared lobby age is not
a gameplay or race-completion claim.

### Native measurement runbook

Use a private test instance and one title per run. Keep the title, game
version, network topology and player order constant. First attempt a direct
match with the normal decline response. For the second run set the measured
descriptor above and `SWITCH_NEX_NATIVE_LISTEN=1`. Its address must be bound
on the lab host and reachable over the test network. Use a dedicated port
above 1023. The listener accepts private IPv4 and loopback sources only,
sends no replies and shuts down after ten minutes or 4096 events. Method 6
then reverts to the decline response. Restart the test instance between runs.

Save just the lines containing `] native-lab ` from one title per file.
Compare runs with `python3 tools/native-lab-summary.py run1.log run2.log`.
Fingerprints use an ephemeral key per run. Addresses behind a shared gateway
can coincide. The source overlap count is only a correlation hint. RPC 6
records a descriptor request, UDP counts indicate contact, and repeated
datagrams may indicate retries. None of these proves a successful handshake.
The summary deliberately excludes raw packets. If clients contact the
listener, a separate consented protocol trace on the controlled clients is
needed to determine the native response and authentication format.

Record the client build, time, game mode, whether both players entered the
same room, the direct-path control result and whether a whole race finished.
Repeat with direct traffic blocked and then restored. Keep native forwarding
disabled until both players exchange authenticated traffic and can rejoin.

### Harbor lab

Use a dedicated instance with identity enforcement, the connectivity backend
and `SWITCH_NEX_RELAY_TITLES` selecting the exact title. Set
`SWITCH_NEX_HARBOR_LAB_TITLE` to the same slug and
`SWITCH_NEX_HARBOR_LAB_PORT` to a free port above 1023. Do not mix with
native or probe-only mode. The broker binds IPv4 loopback only. Keep it
private and use a trusted tunnel for remote labs. Stop the instance and
unset both lab variables to remove it. Bind each client to this single test
instance. Play groups use separate environments and are outside this lab.

After a proven identity login the broker accepts a title-scoped credential
for up to one hour. Only the matching account sees its own socket grants.
The dedicated POST endpoint is /v1/harbor/routes. Credentials and responses
are sensitive. Disable request and response logging. Never expose the
connectivity token, grant keys or the broker through a public health route.
Both players must poll before searching. Auto-match prefers directly
compatible rooms. A restrictive candidate can wait up to four seconds
for binding. The lab doesn't change native clients' UDP protocol or force
a game to use the extra station. It doesn't handle mid-game migration.

### Automated two-client test

In the Switch NEX checkout, set TMPDIR to a private scratch directory and
HARBOR_ROUTE_CLIENT to the absolute path of Harbor's harbor_relay_route_check
binary. Use the connectivity checkout with the proof API. Run

```sh
bash tools/test-pair-relay.sh
NEX_NETNS_LAB=1 bash tools/test-pair-relay.sh
```

The second command requires Linux user and network namespaces, iproute2,
nftables, ping, socat, sysctl and util-linux. The wrapper creates a router
and two ephemeral client networks, verifies direct reachability, drops
forwarded traffic, rewrites outgoing UDP source ports, adds delay and drops each initial UDP proof.
The synthetic accounts receive grants through separate loopback proxies.
The test requires proof before admission, bidirectional payloads, counters
on both translation rules and loss of eligibility on release. No host
firewall changes or named network namespaces are needed.

## Rootless container user

The image runs as UID and GID 10001. Before updating an existing deployment,
check that the service account owns the certificate and recall state mounts and can access
the required files. For rootless Podman, use these settings in the Quadlet
`[Container]` section to map that account to the image user.

```ini
UserNS=keep-id:uid=10001,gid=10001
User=10001:10001
NoNewPrivileges=true
DropCapability=all
```

Test with disposable data first. Verify startup, access to the mounted files
and restart persistence. Keep the old image and unit together for rollback.
Other runtimes need equivalent access for the image UID.
