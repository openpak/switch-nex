# Gang Beasts

Gang Beasts (`0100D58012E12000`, update `0100D58012E12800`) is registered in
`cmd/switch-nexd` as `gang-beasts` (port base `22390`: auth TLS `22390`,
secure TLS `22391`, healthz HTTP `22392`; `22210` was taken on the production
host by Splatoon 3, found at deploy time 2026-10-27). It shares the existing
transport, account resolution, matchmaking, and NAT/notification handlers.

## Build comparison (base v0 vs update v1.28.1)

Base `v0` and update `v1.28.1` (`v786432`) ship different engines, NEX/Pia
versions, and online backends:

| Field | Base `v0` (`0100D58012E12000`) | Update `v1.28.1` / `v786432` (`0100D58012E12800`) |
| --- | --- | --- |
| Engine / SDK | Unity `2020.3.5f1`, SDK `11.4.x`, IL2CPP **metadata v27** | Unity `2021.3.33f1`, SDK `16.2.6`, IL2CPP **metadata v29** |
| NEX / Pia | **NEX 4.6.5** (`S1140 2020-12-02`, pack `7923402a`), **PiaNex 5.36.0** | **NEX 4.6.7** (`S1620 2023-03-23`), **PiaNex 5.45.0** |
| Active online backend | `NintendoLobby` (NEX `4.6.5`) + `UnityMatchmaker.dll` (Coatsink matchmaker `https://matchmaking-service-prod.meattelecom.com`) | **Unity Gaming Services** (`NintendoManager` -> `NintendoUnityLobby`, served by `ugs`); Coatsink removed |
| NEX status | Active for online lobbies on unpatched base `v0` | **Dormant for online play** (`NintendoLobby` is used only for Switch `ldn:u` local wireless when `IsLAN == true`) |

Both builds link Pia `5.36.0+` (past the 5.19 cutover), so `cmd/switch-nexd`
uses `protocols.Pia519()`. The Coatsink matchmaker/multiplay leg (`v0`) and
Unity Gaming Services (`v1.28.1`) are out of scope for `switch-nex`; see the
game repo's `docs/protocol.md` and `docs/nex-spec.md`.

## Client facts and provenance

Verified from static analysis of both Switch builds (`0100D58012E12000` base
`v0` and `0100D58012E12800` update `v1.28.1` / `v786432`). Only sanitized
constants and instruction observations are recorded here; the PRUDP access key
is supplied at runtime via vault/environment and is never committed to source.

| Title | Application ID | Game server ID | Public PRUDP access key | SDK |
| --- | --- | --- | --- | --- |
| Gang Beasts | `0100D58012E12000` / `0100D58012E12800` | `0x2F56A000` (`794206208`) | `REDACTED_KEY` | `v0`: NEX `4.6.5` / PiaNex `5.36.0`; `v1.28.1`: NEX `4.6.7` / PiaNex `5.45.0` (dormant online) |

- Both `v0` and `v1.28.1` define managed constants in
  `CS.CorePlatform.Nintendo.Client.Part.NintendoLobby`:
  `NEX_SERVER_ID = 794206208` (`0x2F56A000`) and `NEX_ACCESS_KEY`
  (`REDACTED_KEY`). The same class carries
  `LOCAL_COMMUNICATION_ID = 72292340087201792` and
  `WIRELESS_CRYPTOKEY = "Boneloaf_GangBeasts_WirelessCryptoKey"` for `ldn:u`
  local wireless.
- Native consumption in `NintendoLobby::InitialisePiaSettings` (update
  `v1.28.1` `0x2c4f9c0`, 0-based module vaddr): builds `0x2f56a0000000c800`
  (`0x2c4fc60`/`0x2c4fc64`/`0x2c4fc68`) and stores it at `[x26+0x14]`
  (`0x2c4fc6c`), landing the ID at `+0x18` beside the `0xC800` tag, with the
  key string object stored at `+0x20` (`0x2c4fb8c`). The key-to-login link
  remains provisional pending a live `v0` CONNECT.
- Auth host formats `g%08x-%%.s.n.srv.nintendo.net`, deriving SNI
  `g2f56a00-lp1.s.n.srv.nintendo.net` (not yet observed on the wire).
- Linked NEX protocols: `MatchMaking` (`+Ext`), `MatchmakeExtension`,
  `NATTraversal` (`+Relay`, `Report`), `Notification`
  (`+NintendoNotificationEvent`), `SecureConnection`, `TicketGranting`,
  `AccountManagement`, and `HealthService`.
- Not linked: `Ranking`, `DataStore`, `Subscriber`, `Utility`, `Shop`,
  `Messaging`.
