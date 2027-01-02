# Switch NEX

OpenPak's Switch NEX Server.

| | |
| --- | --- |
| Network | Nintendo Switch |
| Protocol | NEX 4.x over PRUDPLite/TLS |
| Image | `ghcr.io/openpak/switch-nex` |
| Licence | AGPL-3.0-only |

## Titles

| Game | Title ID | Module |
| --- | --- | --- |
| [Animal Crossing: New Horizons](https://openpak.org/titles#t-6) | — | `animal-crossing-new-horizons` |
| [ARMS](https://openpak.org/titles#t-11) | — | `arms` |
| [Castle Crashers Remastered](https://openpak.org/titles) | `010001300D14A000` | `castle-crashers-remastered` |
| [Clubhouse Games: 51 Worldwide Classics](https://openpak.org/titles#t-31) | `010047700D540000` | `clubhouse-games-51` |
| [Don't Starve Together](https://openpak.org/titles#t-143) | `010090100E334000` | `dont-starve-together` |
| [Duck Game](https://openpak.org/titles#t-135) | `0100750001C70000` | `duck-game` |
| [Full Metal Furies](https://openpak.org/titles#t-72357) | `010079300AD54000` | `full-metal-furies` |
| [Heroes of Hammerwatch](https://openpak.org/titles#t-72361) | `0100D2B00BC54000` | `heroes-of-hammerwatch` |
| [Kirby's Dream Buffet](https://openpak.org/titles#t-8708) | `0100A8E016236000` | `kirbys-dream-buffet` |
| [Luigi's Mansion 3](https://openpak.org/titles#t-16) | — | `luigis-mansion-3` |
| [Mario Golf: Super Rush](https://openpak.org/titles#t-13) | `0100726014352000` | `mario-golf-super-rush` |
| [Mario Kart 8 Deluxe](https://openpak.org/titles#t-4) | `0100152000022000` | `mario-kart-8-deluxe` |
| [Mario Party Superstars](https://openpak.org/titles#t-14) | — | `mario-party-superstars` |
| [Mario Strikers: Battle League](https://openpak.org/titles#t-15) | — | `mario-strikers-battle-league` |
| [Mario Tennis Aces](https://openpak.org/titles#t-12) | `0100BDE00862A000` | `mario-tennis-aces` |
| [Minecraft: Nintendo Switch Edition](https://openpak.org/titles#t-72363) | — | `minecraft` |
| [Monopoly for Nintendo Switch](https://openpak.org/titles#t-72366) | `01007430037F6000` | `monopoly` |
| [Nobody Saves the World](https://openpak.org/titles#t-72370) | `0100787014460000` | `nobody-saves-the-world` |
| [Pico Park](https://openpak.org/titles#t-137) | `01004EA00DF70000` | `pico-park` |
| [Risk of Rain](https://openpak.org/titles#t-72352) | `0100AAA00ACBE800` | `risk-of-rain` |
| [Risk of Rain 2](https://openpak.org/titles#t-130) | `010076D00E4BA000` | `risk-of-rain-2` |
| [Risk of Rain Returns](https://openpak.org/titles#t-131) | `0100D1801A0F4000` | `risk-of-rain-returns` |
| [Splatoon 2](https://openpak.org/titles#t-9) | — | `splatoon-2` |
| [Streets of Rage 4](https://openpak.org/titles#t-126) | `0100EC9010258000` | `streets-of-rage-4` |
| [Super Mario 3D World + Bowser's Fury](https://openpak.org/titles#t-8707) | — | `super-mario-3d-world-bowsers-fury` |
| [Super Mario Bros. 35](https://openpak.org/titles#t-18) | `0100277011F1A000` | `super-mario-bros-35` |
| [Super Mario Maker 2](https://openpak.org/titles#t-10) | — | `super-mario-maker-2` |
| [Super Mario Odyssey](https://openpak.org/titles#t-7) | — | `super-mario-odyssey` |
| [Super Smash Bros. Ultimate](https://openpak.org/titles#t-5) | — | `super-smash-bros-ultimate` |

One container serves every title. Each Module is a registry entry in
`cmd/switch-nexd/main.go`. `titles/mario-kart-8-deluxe/` holds that title's notes, and
`cmd/mk8d` is its standalone server.

## What it serves

| Host | What | Served by |
| --- | --- | --- |
| `g<8 hex>-lp1.s.n.srv.nintendo.net` | NEX auth and secure stages (the hex is the game server ID) | `switch-nexd` |

## NAT compatibility and room protection

For peer-to-peer titles (non-Eagle), the server classifies each player's NAT from
`ReportNATProperties` and StationURL `natm`/`natf` fields (`Register`/`RegisterEx`,
`ReplaceURL`, `RequestProbeInitiationExt`). Cached NAT classes are cleared on disconnect
and on a new secure connection's initial `Register`/`RegisterEx` so network changes take
effect immediately. Strict NAT (NAT Type C/D) peers are not seated with incompatible
moderate/strict peers on auto-matchmaking (logged as an incompatible-NAT skip), explicit
room joins, or pre-P2P endpoint lookups (`GetSessionURLs` / `GetParticipantsURLs`), unless
they are on the same household LAN, covered by a verified pair relay, or served by an
enabled native Pia UDP relay (`SWITCH_NEX_NATIVE_RELAY_TITLES`). Only the gathering
owner may unregister or delete a room.
See [player troubleshooting](https://docs.openpak.org/players/troubleshooting/#strict-or-low-nat-in-peer-to-peer-rooms).

## PICO PARK matchmaking

A public lobby search returns rooms without a code. A private search requires
the matching lobby ID. The server checks that the room is open, the host is
connected and seated, the versions are compatible and a slot is available.
It checks again before seating a new player. Repeating an accepted join
returns the same session key.

To investigate “Not Found”, compare the tagged player’s `browse`, `private result`
and `joined` lines. A matching result followed by no join means the server
received no join request. Check the game’s color selection screen before
investigating peer connectivity. The logs include room age, occupancy,
a per-process tag for the attributes, response size, station counts and NAT
classes. They omit the private code and station addresses.
See [player troubleshooting](https://docs.openpak.org/players/troubleshooting/#pico-park-shows-not-found).

## Run

```sh
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -o switch-nexd-arm64 ./cmd/switch-nexd
```

Ports, environment and the production runbook: [deploy.md](docs/deploy.md).

Rankings: with `MK8D_DATABASE_URL` set, `mario-kart-8-deluxe` also serves the OpenPak rankings contract (read-only, container network only) on `RANKINGS_ADDR` (for example `:9090`); empty leaves it off.

Scores of the other titles: every title with Ranking (0x70) or Ranking2 (0x7A) keeps what the code parses (category and score; best per board, honouring the order flag and update mode) in `internal/scorestore`: Postgres schema `scores` when `SWITCH_NEX_DATABASE_URL` is set (created on start), memory otherwise. Generic Ranking v1 (`0x70`) titles also retain uploaded boards in `scores.blobs` (`rkboard`) to answer `GetRanking` (`0x09`) alongside `UploadCommonData` (`rkcommon`). Splatoon 2 also keeps each player's summed Splatfest contribution (board `fest<id>`), ARMS Party Crash schedules and DataStore tallies live in `scores.blobs` (`arms_fests`, `arms_fest_sum`, `arms_fest_player`), Tetris 99 Maximus Cup round appearances live in `scores.blobs` (`t99_event_player`), and Super Mario Bros. 35 Special Battle round stats live in `scores.blobs` (`smb35_event_player`). `RANKINGS_ADDR` serves them through the rankings contract (network `switch`, pid = unsigned decimal NEX pid); the units share the host network, so set it per unit, or `RANKINGS_ADDR=auto` for `:<title port base + 5>` (Mario Golf :22135, Mario Tennis Aces :22175, SMB35 :22165, Kirby's Dream Buffet :22385, Splatoon 2 :22325, SpeedRunners :22365, Clubhouse Games 51 :22875, Risk of Rain :22895 / Returns :23005 / 2 :23045, Pac-Man 99 :23145, Rivals of Aether :23165, Smash Ultimate :22355). Keep these ports off the public side like the MK8D one. Rewards events: every title with a matchmaking store reports `game_sessions.<title>` (plus its family metric); Splatoon 2 reports `splatfests_joined` and `splatfest_matches.s2`, Mario Kart 8 Deluxe `kart_tournaments_entered`, ARMS `arms_party_sessions`, `arms_ranked_sessions`, `arms_friend_sessions`, `arms_party_crash_joined` and `arms_party_crash_points`, Tetris 99 `tetris99_maximus_cups_joined`, and Super Mario Bros. 35 `smb35_matches_completed`, `smb35_wins`, `smb35_top5_finishes`, `smb35_special_battles_played`, and `smb35_coin_haul_1000`. Admin endpoints: `MK8D_TOURNAMENT_ADMIN_KEY` enables `/internal/v1/tournaments/*` on `MK8D_API_ADDR`, `ARMS_FESTA_ADMIN_KEY` enables `/internal/v1/fests/*` on ARMS healthz, and `NX_INTERNAL_KEY` gates `/internal/v1/events/{id}/participants` on Tetris 99 and Super Mario Bros. 35 healthz.

## Docs

- [Protocol](docs/protocol.md)
- [Deploy](docs/deploy.md)
- [Core-backed storage](docs/core-backed-storage.md): opt-in `title-storage` DataStore adapter (`SWITCH_NEX_CORE_STORAGE=datastore`)
- [Smash Ultimate Shared Content](docs/smash-shared-content.md): replays, custom stages, Mii fighters, spirit teams, videos, likes and `SMASH_API_ADDR` read API
- [Account erasure](docs/erasure.md): the DELETE route, what is erased and what is kept
- [ARMS Party Crash](docs/arms-party-crash.md): Utility settings, DataStore rating tallies and admin API
- [Mario Kart 8 Deluxe](docs/mk8d-rankings.md): rankings, tournaments, Weekend Cups and ghosts
- [Super Mario Bros. 35](docs/super-mario-bros-35.md): matchmaking isolation, Coin Ranking weekly seasons, MatchmakeReferee score ingestion, Special Battles, and Rewards
- [Tetris 99](docs/tetris-99.md): Eagle 2.6.1 profile and Maximus Cup referee tracking
- [Parity record](docs/parity.md): per-title comparison with the measured server implementations
- [Duck Game](docs/duck-game.md): relay investigation
- [Full Metal Furies](docs/full-metal-furies.md)
- [Gang Beasts](docs/gang-beasts.md)
- [Gap report](docs/gap-report.md): server parity gaps
- [Heroes of Hammerwatch](docs/heroes-of-hammerwatch.md)
- [Household networking](docs/household-networking.md)
- [Identity gap](docs/identity-gap.md)
- [Lethal League Blaze](docs/lethal-league-blaze.md)
- [Login shape conflict](docs/login-shape-conflict.md)
- [Monopoly](docs/monopoly.md)
- [First new NEX titles](docs/nex-first-batch.md)
- [Rivals of Aether](docs/rivals-of-aether.md)
- [SpeedRunners](docs/speedrunners.md)
- [Protocol facts](SPEC.md)

PRDs: openpak/prds (private)

## Local testing and contributing

Run the clean-checkout check without owner credentials or production access:

```sh
GOWORK=off go vet ./... && GOWORK=off go test -race ./...
```

Tests run offline with synthetic packet fixtures; public deployments enforce verified identity.

- **Quickstart & starter tasks:** [Repository quickstarts](https://docs.openpak.org/contributors/quickstarts/) · [Contributor backlog](https://docs.openpak.org/contributors/backlog/) · [Ports](https://docs.openpak.org/contributors/ports/)
- **Owner & triage:** `switch` team · [Issues](https://github.com/openpak/switch-nex/issues) · [CONTRIBUTING.md](https://github.com/openpak/.github/blob/main/CONTRIBUTING.md) · [SECURITY.md](https://github.com/openpak/.github/blob/main/SECURITY.md)

## Licence

AGPL-3.0-only. See [LICENSE](LICENSE).

## Not supported

- Super Mario Odyssey: Luigi's Balloon World DataStore methods `0x73/0x2F..0x35` (`AddToBufferQueue(s)`, `GetBufferQueue(s)`, `ClearBufferQueues`, `SearchBalloon`, `FetchMyInfos`) are implemented (`protocols/smo_datastore.go`).
- Splatoon 2: Ranking (`0x70/0x10..0x1A` League Battle, Splatfest v1, X Power, and Event Match), custom DataStore (`0x73/0x2F..0x45` Coconut Inkopolis Square posts & PlayLog), and PersistentGathering (`0x6D/0x11..0x16`, `0x36`) are implemented (`docs/splatoon2-fest.md`).
- Mario Kart 8 Deluxe object bodies need the S3 store configured; without it the body endpoint answers 501.
## Community lobby directory

The website reads GET /internal/community/lobbies with the internal key on the same listener as the voice lookup. All named Switch NEX environments expose automatically matched open sessions from the default play group. Direct, password, code, linked and restricted sessions are excluded. The response carries an opaque per-process room `id` (24-hex HMAC of a boot nonce, title slug and gathering ID — omitted for private rooms), an optional curated player-facing lobby `mode` label when verified for the title, capacity and one slot per player with a verified account identifier when available. Keep this route internal. The default response carries no raw gathering IDs, join material, console IDs or nicknames.

Nintendo Switch NEX automatic matchmaking uses participation policy 0 (unset) or 95 (`0x5F`, AcceptAll) for open public rooms (including Mario Kart 8 Deluxe Worldwide/Regional, Duck Game Play World, and Risk of Rain Returns Quickplay). Friends-only (`98`), private (`96`), custom (`3`), manual Create Lobby sessions, and Mario Kart 8 Deluxe tournament rooms (`GameMode=5`) remain excluded.

PICO PARK supports public browse rooms with an empty codeword. The internal pilot scope X-Community-Scope=pilot-counts adds occupancy for non-public rooms. These rows set private=true and contain anonymous slots only. They never include the host, player identities, console identifiers or room codes. Keep this listener internal. The website gates restricted counts separately from enrollment.

For Find players, the authenticated website may include a fresh 32-byte
hex X-Room-Challenge with the count scope. Private slots then contain
per-request HMACs of verified accounts. Only the website matches these
against friends who share game activity. Never log the responses or reuse
a challenge. A match grants no joining rights and reveals no room code.

The internal `X-Community-Scope=staff-inspect` scope returns every occupied room, including closed and private rooms, with gathering IDs, host and player accounts (PID fallback), room settings, codes and user passwords. Restrict this scope to authorized staff and never log its responses.

### Minecraft Nintendo Switch Edition world inspection

On the minecraft health listener (TCP 22312), authenticated
`GET /internal/minecraft/gatherings` with `X-Internal-Key` set to
`NX_INTERNAL_KEY` returns an array of occupied worlds with a verified host
account. Each row has `gathering`, `host_account`, `players`, `max_participants`,
`open`, `policy`, `restricted` (code or password), `title_version` and
`application_buffer` (opaque hex). Closed worlds are included. Keep this
listener private. Treat the buffer as untrusted console data. This snapshot
does not authorize joins or advertise worlds to Wii U.

For an isolated Switch host, configure `MINECRAFT_BRIDGE_PAIR` on the
Minecraft service before it starts. Use the Switch host's 16-digit hex
NSA ID, a colon, then the Wii U guest's linked Switch NSA ID in the
same format. Use the actual linked IDs, without a 0x prefix. This
option requires identity enforcement and ticket verification. An empty
value, a malformed pair or identical IDs stops startup. Leave the
variable unset for ordinary hosting.

The restriction attaches at world creation. Only the hosting Switch
can look up or participate in that room through native matchmaking.
The configured guest must use the bridge and pass the usual account,
friendship and block checks on admission and renewal. The rule survives
a guest leaving, a lease expiring and host session updates. Other hosts
keep normal matchmaking. The private gatherings response includes
`bridge_only: true` for isolated rooms. Friend presence may still show
that the host is playing. This setting does not restrict Wii U native
hosting. Run `go test ./protocols ./cmd/switch-nexd -run TestMinecraft`
for both paths.

The private Minecraft listener also accepts PUT and DELETE at
`/internal/minecraft/peer` with bearer `MINECRAFT_INTERNAL_KEY`. Restrict this
credential to trusted bridge processes that have authenticated the guest.
PUT takes JSON fields `gathering`, `host_account`, `guest_account`, `lease`
(16 random bytes as hex), `cid` and `port` (UDP 22970–22979 on the IPv4
address from `MINECRAFT_SERVICE_STATION`). The guest needs a linked Switch
identity, reciprocal friendship and no blocks. Initial admission requires
a solo host in a recognized open, unprotected 00110000 world with policy 95.
The response contains private host and guest PIDs and session material.
Never log it. Repeat the same PUT every 15 seconds to renew. DELETE with
`gathering` and `lease` releases the guest. The reservation also ends after
45 seconds without renewal, on host departure or on native guest login.
Admission triggers a NAT probe and does not establish gameplay by itself.

For Minecraft peer admission and renewal, a timed-out identity lookup
or an upstream HTTP 502, 503 or 504 triggers one repeat of the full
identity and friendship check within a shared 15-second deadline. A
denied or incomplete identity, a block or a missing reciprocal friendship
ends the check. A retry never extends a lease without verifying both
accounts. Run `go test ./cmd/switch-nexd -run TestMinecraftPeerLease` to
exercise recovery and denial with a local identity service.

For the reverse trial with a saved Peaceful superflat world (Wii U
settings bytes 3e 88, native Switch saved settings 8c 3e 30), PUT the same fields to
`/internal/minecraft/host`. The bridge must verify the Wii U world and
both account links first. Here `gathering` in the request is the Wii U ID.
The private response includes a distinct Switch `gathering`, both Switch
PIDs, `session_key`, the serialized `app_field` for the caller's test
presence and a `joined` flag. Keep the entire response private. This
endpoint never writes presence. Only the paired guest on 00110000 can
look up the room and join. Station URLs require membership. The service
checks reciprocal friendship and blocks on each PUT. Renew every 15
seconds. DELETE with the source Wii U ID and lease to release. Native
host login or 45 seconds without renewal removes the room. Run
`go test ./protocols ./cmd/switch-nexd -run TestMinecraftHost` for
paired admission, renewal, isolation and cleanup.

For a paired guest's RequestProbeInitiationExt, renewal may return a
private `probe` endpoint. It must match the guest's registered public
IPv4 address and connection source. A separate UDP probe port is
accepted when the request also names that address. The guest receives
the configured host station for the other half of traversal. Leaving clears the endpoint.

The guest gets one reciprocal InitiateProbe per admission. Repeat requests
can refresh the return endpoint without triggering another push.

## Online player counts

With identity enforcement and secure tickets enabled, each title sends
`Sessions.MarkOnline` to the account core every 15 seconds while players
are connected. Configure `SWITCH_NEX_CORE_ADDR` and `SWITCH_NEX_CORE_KEY`
(or the existing `MK8D_CORE_ADDR` and `MK8D_CORE_KEY` pair). Each batch
contains up to 1,000 distinct linked accounts and the serving title's
primary catalogue ID from `cmd/switch-nexd/players.go`. Add a mapping when
adding a title. No lobby details, player names or addresses are sent.

Only established, ticketed connections qualify. Failed reports never block
game traffic. Account servers with aggregate count support expire reports
after 45 seconds without renewal. Older versions only mark existing sessions.
