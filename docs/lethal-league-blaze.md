# Lethal League Blaze

Lethal League Blaze (`01003AB00983C000`, current retail update `v196608`
`01003AB00983C800`) is registered in `cmd/switch-nexd` as
`lethal-league-blaze` (port base `23170`: auth TLS `23170`, secure TLS `23171`,
healthz HTTP `23172`). It shares the existing transport, account resolution,
matchmaking, and NAT/notification handlers. No custom HTTP/HTTPS backend is
used.

## Build comparison (base v0 vs update v196608)

| Build | Title / Version | NEX SDK | Pia SDK | Pia Station Shape |
| --- | --- | --- | --- | --- |
| Base `v0` (`1.14`, obsolete) | `01003AB00983C000` | NEX `4.6.2` (`NEX-for-NX-4_6_2-S640-20180920`) + `NEX_MM` | Pia `5.14.0` + `PIA_UNITY-0.13.0` | Pre-5.19 (`LegacyPia`) |
| Current `v196608` | `01003AB00983C800` | NEX `4.6.3` (`NintendoSDK-NEX-for_NX-4_6_3-S820-20190417-ja`) + `NEX_MM` | Pia `5.20.0` (`PiaNex-5_20_0-forNEX-4_6_3`, `Pia-5_20_0`) | Post-5.19 (`Pia519`) |

Because the current retail update (`v196608`) ships Pia `5.20.0` (past the
5.19 cutover), `cmd/switch-nexd` registers `lethal-league-blaze` with
`protocols.Pia519()` (`type=0x0B` + `Pa`).

## Client facts and provenance

Verified from static binary analysis of the retail `v196608` AArch64 `main`
ELF (0-based module virtual addresses) and Unity 2017.4.17f1 IL2CPP metadata
(v24.1). Only sanitized constants and instruction observations are recorded
here; the PRUDP access key is supplied at runtime via vault/environment and is
never committed to source.

| Title | Application ID | Game server ID | Public PRUDP access key | SDK (`v196608`) |
| --- | --- | --- | --- | --- |
| Lethal League Blaze | `01003AB00983C000` / `01003AB00983C800` | `0x21117E00` | `REDACTED_KEY` | NEX `4.6.3`, Pia `5.20.0`, `NEX_MM` |

- Same-struct native construction in `PiaSettings::GetInternetInitSettings`
  (`0x10cfb80`): game server ID `0x21117E00` is materialized into `w21` at
  `0x10cfc28` (`mov w21, #0x7e00`) / `0x10cfc2c` (`movk w21, #0x2111, lsl #16`)
  and stored at `[x19+0x1c]` (`0x10cfc50`), while the access key string object
  from literal slot `0x33461f0` (`-> 0x35afb70`) lands at `[x19+0x20]`.
- Auth host formats `g%08x-%%.s.n.srv.nintendo.net` (`0x299efe1`, formatted at
  `0x217f2b4`, resolved via `nn::nsd::ResolveEx` at `0x217f2d8`, wrapped as
  `https://%s/`), yielding `g21117e00-lp1.s.n.srv.nintendo.net`.
- Transport: PRUDPLite v1 over WebSocket/TLS (`Sec-WebSocket-Protocol: NEX`,
  `StationScheme = "prudps"`, `stream=10;sid=1;type=2`).
- Auth shape: `JobSigloLogin` -> `acc:u0` NSA ID token -> `TicketGranting`
  (`0x0A`) method `0x06` (`ValidateAndRequestTicketWithParam`); method `0x02`
  (`LoginEx`) is not linked in `v196608`.
- Active protocols (verified from `ProtocolClient` RTTI and `WriteMethodID`
  call sites):
  - `NATTraversal` (`0x03`): `0x03`–`0x06` + callbacks `0x8001`–`0x8007`
  - `TicketGranting` (`0x0A`): `0x03`, `0x06`
  - `SecureConnection` (`0x0B`): `0x01`, `0x02`, `0x04`, `0x07`, `0x08`
  - `Notification` (`0x0E`) and `NintendoNotification` (`0x64`)
  - `MatchMaking` (`0x15`): `0x02`, `0x29`, `0x2A`, `0x2C`
  - `MatchMakingExt` (`0x32`): `0x01` (`EndParticipation`)
  - `MatchmakeExtension` (`0x6D`): sessions (`0x01`, `0x02`, `0x08`, `0x0B`,
    `0x0C`, `0x22`, `0x24`, `0x25`, `0x26`, `0x27`, `0x28`, `0x29`, `0x2C`,
    `0x30`, `0x31`, `0x32`, `0x33`, `0x34`) and PiaNex community helpers
    (`0x11`–`0x16`, `0x36`). `FindByParticipant` stays off until confirmed on a
    two-console friend join (`PlatformSwitch::KFindFriendHosts`).
- Verified absent (zero `ProtocolClient` RTTI symbols): DataStore (`0x73`),
  Ranking (`0x70`), Ranking2 (`0x7A`), MatchmakeReferee (`0x78`), Utility
  (`0x6E`), Messaging (`0x17`), Presence (`0x79`), and custom game HTTP APIs.
- Remaining verification: live routed `v196608` boot confirming `Pia519()`
  registration, CONNECT signature verification with runtime-injected key, and
  two-console P2P/friend-join flow.
