# Rivals of Aether

Rivals of Aether (`0100D2700DE7C000`, update `v655360`, display version
`2.0.0`) is registered in `cmd/switch-nexd` as `rivals-of-aether` (port base
`23160`: auth TLS `23160`, secure TLS `23161`, healthz HTTP `23162`, auto
rankings `23165`). It shares the existing transport, account resolution,
matchmaking, NAT/notification, and `Ranking2` (`0x7A`) handlers.

## Client facts and provenance

Verified from static disassembly of the decrypted update `v655360` AArch64
`main` ELF (0-based module virtual addresses, GameMaker Studio 2 YYC runner
`7.7.1.438`). Only sanitized constants and instruction observations are
recorded here; the PRUDP access key is supplied at runtime via vault/environment
and is never committed to source.

| Title | Application ID | Game server ID | Public PRUDP access key | SDK |
| --- | --- | --- | --- | --- |
| Rivals of Aether | `0100D2700DE7C000` | `0x2A28FB00` (`707328768`) | `REDACTED_KEY` | NEX `4.6.4`, `MM`/`R2`/`VS`, no Pia banner |

- Direct same-call provenance:
  1. `gml_Script_switch_attempt_nex_login` (`0x225f7e0`) loads the access key
     string (`0x417cd95` via pointer slot `0x491d770`) and the IEEE 754 `f64`
     `707328768.0` (`0x2A28FB00`, bytes `000000807d14c541` at `0x417cde8` via
     slot `0x491d778`), calling `switch_gameserver_login_user` (`0x39bea50`).
     (Earlier recon recorded a decimal conversion typo `706199552`, which is
     `0x2A17B000`; the observed value is `707328768` = `0x2A28FB00`.)
  2. `switch_gameserver_login_user` initializes NEX core with transport type
     `2` (`prudps`) and calls `NgsFacade::Login` (`0x3a9b2f0` -> `0x3a9add0`)
     with `gameServerID = 0x2A28FB00`, `accessKey`, and `timeout = 60000` ms
     (`0xea60`).
  3. `JobLogin` (`0x3a9c3f0`) formats `g%08x-%%.s.n.srv.nintendo.net`
     (`0x3cee5cc`), resolves it via `nn::nsd::ResolveEx`, and wraps it as
     `https://%s/`, yielding `g2a28fb00-lp1.s.n.srv.nintendo.net`.
- Verified active NEX protocols and RPC methods:
  - `NATTraversal` (`0x03`): `NATTraversalClient`, `NATTraversalRelayClient`,
    `RVNATRelay`, `RVNATEcho`, `RVConnectivityTester`
    (`switch_matchmaking_start` / `switch_matchmaking_stop`).
  - `MatchMaking` (`0x15`) + `MatchmakeProtocol2` (`0x32`): method `0x01`
    (`EndParticipation` via `switch_matchmaking_session_leave`).
  - `MatchmakeExtension` (`0x6D`): `0x26` (`CreateMatchmakeSessionWithParam`),
    `0x27` (`JoinMatchmakeSessionWithParam`), `0x28`
    (`AutoMatchmakeWithSearchCriteria_Postpone`), `0x34`
    (`BrowseMatchmakeSessionNoHolderNoResultRange`).
  - `Ranking2` (`0x7A`): `0x01` (`PutScore` via
    `switch_leaderboard_post_score`), `0x03` (`PutCommonData` via
    `switch_leaderboard_post_common_data`), `0x05` (`GetRanking` via
    `switch_leaderboard_get_scores`).
- Verified absent (not instantiated or called):
  - `MatchmakeReferee` (`0x78`): `MatchmakeRefereeClient` is absent (only error
    strings exist in `nn::nex::qResult::GetErrorString` at `0x3a05790`).
  - `Ranking` v1 (`0x70`): `RankingClient` is absent; all leaderboards use
    `Ranking2` (`0x7A`).
- Remaining verification: live routed Switch/Harbor boot confirming DNS/SNI
  (`g2a28fb00-lp1.s.n.srv.nintendo.net`), matchmaking join/autojoin, NAT
  traversal, and `Ranking2` round-trips.
