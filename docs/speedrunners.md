# SpeedRunners

SpeedRunners (`0100C8B00C4AE000`, USA base `v0`) is registered in
`cmd/switch-nexd` as `speedrunners` (port base `22360`: auth TLS `22360`,
secure TLS `22361`, healthz HTTP `22362`, auto rankings `22365`). It shares
the existing transport, account resolution, 6-attribute matchmaking,
NAT/notification, and `Ranking` v1 (`0x70`) handlers. No custom developer HTTP
backend exists.

## Client facts and provenance

Verified from static analysis of the USA `v0` AArch64 `main` ELF (0-based
module virtual addresses) and Unity 2018.3.10f1 IL2CPP metadata (v24.1). Only
sanitized constants and instruction observations are recorded here; the PRUDP
access key is supplied at runtime via vault/environment and is never committed
to source.

| Title | Application ID | Game server ID | Public PRUDP access key | SDK |
| --- | --- | --- | --- | --- |
| SpeedRunners | `0100C8B00C4AE000` | `0x2C186B00` (`739797760`) | `REDACTED_KEY` | NEX `4.6.3`, PiaNex `5.18.0`, `MM`/`RK` |

- Managed constants in `Assets.Switch.SwitchOnline`:
  `GAME_SERVER_ID = 739797760` (`0x2C186B00`) and `GAME_SERVER_KEY`.
- Same-call native construction in `Assets.Switch.InitFrameworkTask::Execute`
  (`0x34d8a0`): `0x2C186B00` is materialized into `w23` at `0x34db7c`/`0x34db80`
  and stored at `[x21+0x1c]` (`0x34dbac`); the key string object (`0x3081e38`)
  is stored at `[x21+0x20]` (`0x34dbb4`), then passed to
  `PiaPlugin::RegisterInitializeInternetSetting`.
- Auth host formats `g%08x-%%.s.n.srv.nintendo.net` (`0x27842a7`, loaded at
  `0x1effa70`), yielding `g2c186b00-lp1.s.n.srv.nintendo.net`.
- Pia version: `PiaNex-5_18_0-forNEX-4_6_2` (predates the 5.19 cutover ->
  `protocols.LegacyPia()`). `RelayMesh` online, `FullMesh` on `ldn:u` local
  wireless. `Lidgren.Network.Unity.dll` is used strictly for in-session
  gameplay/replay bit-stream framing inside Pia transport payloads, not for
  sockets or matchmaking.

## Active NEX protocols and server alignment

- **Matchmaking (`0x15` `MatchMaking`, `0x32` `MatchMakingExt`, `0x6D`
  `MatchmakeExtension`):**
  - Session bounds: 1–4 players, `m_uiGameMode` = `0` (ranked), `1` (quick
    match / standard custom), `2` (friend custom lobby).
  - 6-attribute profile (`m_attribs[6]`):
    - `0`: net protocol version (`0x61` = 97; exact-match filtered)
    - `1`: rank score (range-filtered `[rankWindowMin, rankWindowMax]` in
      ranked matchmaking)
    - `2`: local player count (range-filtered `[1, 3]`)
    - `3`: `gameMode` (range-filtered `[1, 1]` ranked, `[2, 3]` unranked)
    - `4`: `customGameMode`
    - `5`: `0`
  - `switch-nex` enforces `GameMode` and all non-empty criteria attribute
    slots on `AutoMatchmakeWithParamPostpone` (`0x6D/0x28`) for `speedrunners`.
- **`Ranking` v1 (`0x70`, `e.Ranking = true`):**
  - Only three methods are invoked by `Assets.Switch.SwitchRanking` (`category
    = 0`, `ORDER_BY_DESC = 1`, `UPDATE_MODE_DELETE_OLD = 1`,
    `ORDER_CALCULATION_123 = 1`, `TIME_SCOPE_ALL = 2`):
    - `0x01` `UploadScore` (`0x1f7cb60`): `score = currentScore + leagueTier * 1_000_000`, `group0 = leagueTier`
    - `0x04` `UploadCommonData` (`0x1f7d210`): UTF-8 display name bytes
    - `0x09` `GetRanking` (`0x1f7dda0`): modes `0` (`RANGE`, top 100), `1`
      (`NEAR`, division `groupIndex=0, groupNum=leagueTier`, 50 rows), `2`
      (`FRIEND_RANGE`, 100 rows), and `4` (`USER`, 1 row by `principalId`).
- **`NATTraversal` (`0x03`), `Notification` (`0x0E`),
  `NintendoNotificationEvent` (`0x64`):** standard `switch-nex` handlers.
- **Linked in SDK with 0 callers (not enabled):** `Utility` (`0x6E` unused
  wrappers), `DataStore` (`0x73`), `Subscriber` (`0x79`), `Ranking2` (`0x7A`).
- Remaining verification: live PRUDP/RMC wire capture on first routed boot with
  a linked test account (Harbor reaches the online account-link gate before
  emitting NEX dials).
