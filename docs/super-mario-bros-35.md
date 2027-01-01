# Super Mario Bros. 35

Super Mario Bros. 35 (`0100277011F1A000`, update `v1.0.2` / `v131072`) is registered in
`cmd/switch-nexd` as `super-mario-bros-35` on port block `22160` (auth `22160`, secure
`22161`, healthz `22162`, Eagle relay `22163`, rankings `22165`).

| Title | Application ID | Update | Port block | Protocols |
| --- | --- | --- | --- | --- |
| Super Mario Bros. 35 | `0100277011F1A000` | `v1.0.2` | `22160..22165` | NEX 4.6 (`MatchmakeExtension` `0x6D`, `Utility` `0x6E`, `MatchmakeReferee` `0x78`, `Ranking2` `0x7A`, `MessageDelivery` `0x1B`), Eagle 2.x relay |

## Matchmaking & Mode Isolation (`0x6D`)

Verified against `v1.0.2` `main.bin` (`0xbcd80..0xbd184`, `0xbe650..0xbe850`, `0xda480`, `0xdb3c0`):

- **Mode isolation (`MatchModeAttribute = true`)**: Standard **35-Player Battle** uses `GameMode = 10000`, while **Special Battle** uses `GameMode = 20000 + sp_battle.Id`. Matchmaking isolates rooms by `GameMode` and `Attribs[0]`.
- **Password / CodeWord isolation (`fitsRoom`)**: Password Matches send a `CodeWord` on `AutoMatchmakeWithParamPostpone` (`0x6D/0x28`). `fitsRoom` enforces exact `candidate.CodeWord == sess.CodeWord` equality so password lobbies and public lobbies never mix.
- **Tuning table (`Utility::GetIntegerSettings`, `0x6E`)**:
  - Index `0`: lobby fill schedule (`0..9`), gameplay timers/tuning (`10..15`), and random matchmaking bucket ceiling (`16`). By default, `SMB35IntegerSettingsForPopulation` scales the lobby fill schedule to live online players (`<= 4` online: `15 s -> 4`, `25 s -> 2`, `35 s -> 1`; `5..15`: `20 s -> 15`, `35 s -> 6`, `50 s -> 2`, `60 s -> 1`; `> 15`: `30 s -> 30`, `60 s -> 15`, `75 s -> 2`, `90 s -> 1`). Overridable via `SMB35_INTEGER_SETTINGS` or disabled via `SWITCH_NEX_DYNAMIC_TIMERS=off`.
  - Index `10`: Coin Ranking schedule (`0: 1594598400` Monday 2020-07-13 00:00:00 UTC epoch, `1: 0` ongoing, `2: 0` allow up to 9 past weeks, `3: 999999` single-match coin cap).

## Coin Ranking (`Ranking2` `0x7A`) & Referee Score Ingestion (`0x78`)

SMB35 never calls `Ranking2::PutScore` (`0x01`). Its only `Ranking2` callers are `0x02`
(`GetCommonData`), `0x03` (`PutCommonData`), `0x05` (`GetRanking`), `0x07`
(`GetCategorySetting`), and `0x0B` (`GetEstimateMyRank`).

- **NEX 4.6 `Ranking2GetParam` parsing**: `readRanking2GetParam` decodes the full 38-byte NEX 4.6 parameter struct (`nexUniqueID u64`, `principalID u64`, `category u32`, `offset u32`, `length u32`, `optionFlags u32`, `sortFlags u32`, `mode u8`, `numSeasonsToGoBack u8`), with a 12-byte fallback for older clients.
- **Weekly seasons (`category = 100`)**: `GetCategorySetting(100)` reports weekly reset (`ResetMode = 2`, `MaxSeasonsToGoBack = 10`, `ResetDay = 1`). `GetRanking` and `GetEstimateMyRank` resolve `season = currentSeason - numSeasonsToGoBack` against `r2-100-s<season>` and return the matching `season` value required by `CSceneRanking`.
- **Special Battle rankings (`category = sp_battle.BoardId`)**: Flat per-event boards (`r2-<BoardId>`, `season = 0`).
- **Profile display (`PutCommonData`)**: Stores `userName` and 4-byte `binaryData` (`u16 level`, `u16 iconId`), falling back to the player's OpenPak display name when unset.
- **MatchmakeReferee (`0x78`) ingestion (`protocols/smb35_referee.go`)**:
  - `StartRound` (`0x01`) captures `eventID` (`100` for standard battle, `sp_battle.BoardId` for Special Battle) and `gameMode`, and records Special Battle participation in `scores.blobs` (`smb35_event_player`).
  - `EndRound` (`0x03`) and `EndRoundWithPartialReport` (`0x04`) parse `list<MatchmakeRefereePersonalRoundResult>` (`placement` in `report_summary_mode`, `coins` in `event_id`), deduplicate per `(round, pid)` preferring self-reports, and submit scores to the weekly (`r2-100-s<season>`) + all-time (`r2-100`) or Special Battle (`r2-<BoardId>`) boards.
  - Eagle rounds stay active in `closeRound` until the last player (typically the winner) finishes reporting results, avoiding `2306-1807` teardown errors.

## Special Battles, Internal API, Rewards & Erasure

- **BCAT delivery**: Special Battle schedules (`0100277011f1a000/sp_battle_info/master`) are served by `openpak/news` (`bcatserve`, `internal/smb35sp`) with automatic weekly rotation across 12 curated presets plus operator override endpoints (`/internal/v1/smb35/special/*`).
- **Participants endpoint**: `GET /internal/v1/events/{id}/participants` on `:22162` gated by `NX_INTERNAL_KEY` (`Cache-Control: no-store`) lists Special Battle participants (`subject`, `rounds`, `best_coins`, `best_rank`, `first_seen`, `last_seen`).
- **OpenPak Rewards**:
  - `smb35_special_battles_played` (distinct `smb35:<board_id>`) emitted on Special Battle `StartRound`.
  - `smb35_matches_completed`, `smb35_wins` (`placement == 1`), `smb35_top5_finishes` (`placement 1..5`), and `smb35_coin_haul_1000` (`coins >= 1000`) emitted on deduplicated multi-player (`len(pids) >= 2`) `EndRound` / `EndRoundWithPartialReport`.
- **Account erasure**: `ForgetPIDs` and `scorestore.ErasePIDs` clear `r2board` (including season-scoped `r2-100-s*` boards), `r2common`, and `smb35_event_player`.
