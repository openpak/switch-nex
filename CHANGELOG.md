# Changelog — switch-nex

> **Current Switch client: Harbor**, at
> `~/REPOS/Openpak/emulators/harbor`. Harbor is an independent
> OpenPak project based on Eden. Citron, Ryujinx (desktop and Android), and
> the former OpenPak Eden checkouts have been removed. References to those
> forks below record historical evidence only: do not run their commands,
> reinstall them, or select them for current work. Use Harbor's README and
> current handoff for builds and testing; old results do not establish Harbor parity.

## Unreleased

- **Super Mario Maker 2 Super World publishing (`0x84` relation type `15`) and preview handler fix (`protocols/smm2_courses.go`, `protocols/smm2_worlds.go`, `internal/smm2store/preview.go`, `openpak/prds#906`):**
  - Accept relation type `15` (`0x0f`, `SMM2RelWorldThumbnail`, verified in SMM2 v3.0.3 `State::cRegisterWorldMap` @ `0x14f5940`/`0x14f5ab4` and `PreparePostRelationObjectParam::Add` @ `0x5f2b80`) in `PreparePostRelationObject` (`0x84`) to mint `wm_<16 hex>` S3 POST forms under `world/<id>`. Previously `relationType()` only accepted `1..13`, `20..29`, and `40`, causing every console Super World publish attempt to fail at `0x84` with `ResultInvalidArgument` (`0x0001000A`) before reaching `RegisterWorldMap` (`0x9F`).
  - Validate Super World thumbnail IDs with `SMM2ValidWorldThumbnailID` (alphanumeric, `_`, `-`) in both `RegisterWorldMap` (`0x9F`) and `GET /preview/{expires}/world/{id}/{signature}` (`previewWorld`). Previously `previewWorld` used `SMM2ValidCommentID` (hex + `_`/`-` only), which rejected every `wm_<hex>` Super World thumbnail URL with HTTP 404.

- **Super Mario Maker 2 unset World Record / Ninji Speedruns personal-best `0xFFFFFFFF` sentinel fix (`protocols/smm2_courses.go`, `protocols/smm2_events.go`, `protocols/smm2_courses_test.go`, `openpak/prds#896`):**
  - Encode `CourseInfo.time_stats.world_record` as `0xFFFFFFFF` (`math.MaxUint32`) on the NEX wire when a course has no clears yet (`RecordMS == 0`), while keeping `UploadTimeMS` (`0` when unknown) and internal DB/API values unchanged. In SMM2 v3.0.3 (`0x5dee40`, `0x14daf60`, `0x1772c74`, `0x12ca110`, `0x1be47b0`, `0x1be6130`, `0x1b71e70`), sending `0` prevented First Clear and World Record detection (unsigned `clear_ms < 0` is always false), skipped WR replay uploads and local WR cache updates, and rendered unset records as `00:00.000` instead of `--:--.---` (including on the clear screen when playing an own upload, where SMM2 displays `--:--.---` for the player's own time).
  - Encode both `EventCourseInfo` personal-best fields (`+0x274` and `+0x278`, verified in v3.0.3 @ `0x14f3140`, `0x1ac1fe0`, `0x1acd440`, `0x1bbded0`) as `0xFFFFFFFF` when `PersonalBestMS == 0` (and as `PersonalBestMS` once cleared) instead of `0`, fixing `00:00.000` display and blocked personal-best updates on uncleared Ninji Speedruns courses.

- **Super Mario Maker 2 Endless Challenge save/resume persistence & wire format fix (`internal/smm2store/full_schema.go`, `internal/smm2store/endless.go`, `protocols/smm2_types.go`, `protocols/smm2_endless.go`, `protocols/smm2_courses.go`, `openpak/prds#895`):**
  - Fix `GetEndlessModeStatus` (`0x6C`) Map 1 and Map 2 wire layouts against SMM2 v3.0.3 (`0x5ec980`/`0x5ecdf0`, `0x5ecb90`/`0x5ed160`, unpacked at `0x14ec2d0` → `0x1520fd0`, UI `0x1a26850`, carry-over `0x172fd20`): send the actual run state (`0=idle, 1=playing, 2=suspended, 3=finished`), carried `coins` (`0..99`), carried `points`, timestamps, `activeLives`, and `initialLives` in Map 1, and only emit Map 2 (`EndlessModePlayRecord`) for resumable runs with current `lives` (`u8`) and current run clears (`u32`, not high score). Previously, Map 1 sent `difficulty` as state (leaving Easy idle and Super Expert finished) and Map 2 sent `difficulty` as lives (always `0` on Easy, causing the client to wipe the run on re-entry) and `highScore` as current clears.
  - Fix `GetEndlessModePlayInfo` (`0x73`) and `DominateEndlessModeCourse` (`0x6F`) against v3.0.3 (`0x5ebdb0`/`0x12c7bf0`, `0x1521760`, `0x1a26850`): persist `coins`, `points`, and the cleared/passed `play_history` (up to 48 entries) in `smm2.endless_runs`, transition cleared/passed/suspended runs to `state=2` with `active_course=0`, return the full `play_history` trail from `0x73` (with legacy backfill from `played_courses` for pre-migration rows), and keep excluding `played_courses` during `SearchCoursesEndlessMode` (`0x4F`) for `state=2` runs. Previously, clearing a level zeroed `active_course`, causing `0x73` to return empty and the Endless UI (`0x1a26850`) to discard the saved run on re-entry.

- **Dynamic population-aware matchmaking timers (`protocols/utility.go`, `protocols/push.go`, `protocols/protocols.go`, `cmd/switch-nexd/main.go`, `openpak/prds#890`):**
  - Added `(*Env).OnlinePlayers()` counting distinct connected secure-endpoint principals (scoped per play group) and population-tiered `Utility::GetIntegerSettings(0)` schedules for **Super Mario Bros. 35** (`15–35 s` when `<= 4` online, `20–60 s` for `5..15`, `30–90 s` for `> 15`), **Tetris 99** (`35 s` / `55 s` / `75 s` public, `25 s` / `40 s` / `60 s` private, always ending at `min_players = 1`), **PAC-MAN 99** (`30 s` / `60 s` / `100 s` public, `25 s` / `40 s` / `60 s` private, keeping the `>= 2` floor), and **Super Mario Maker 2** (key `9` waiting-room countdown `25 s` / `40 s` / `60 s`).
  - Added `SMB35_INTEGER_SETTINGS` override parity alongside existing `SMM2_INTEGER_SETTINGS`, `TETRIS99_INTEGER_SETTINGS`, and `PACMAN99_INTEGER_SETTINGS`, plus a `SWITCH_NEX_DYNAMIC_TIMERS=off` kill switch to revert to the static high-activity tables immediately.

- **Super Mario Maker 2 Endless Challenge PlayInfo wire format, Notifications "View" popup, and Mii Clothes unlocks (`protocols/smm2_endless.go`, `protocols/smm2.go`, `protocols/smm2_social.go`, `protocols/smm2_types.go`, `internal/smm2store/social.go`, `openpak/prds#830`):**
  - Fix `GetEndlessModePlayInfo` (`0x73`) to match SMM2 v3.0.3 (`0x5ec430` → `0x5ec1b0`, UI `0x1a26850`): emit a single `Map<u8, List<Elem>>` with all 5 element fields (`u64 courseID`, `u8 status`, 1-based `u32 courseIndex = score + 1`, `u8 style`, `u8 theme` — 15 bytes, omitting deleted/missing courses). Previously, omitting the 5th field (`theme`) caused a client buffer underflow and network connection error on every Endless Challenge entry once a player had a suspended/active run. Also relax `StartEndlessModeCourse` (`0x6E`) so auto-recalculated difficulty drift on a published non-owner course after search/suspend does not fail with `DataStore::NotFound`.
  - Fix `GetNotification` (`0x7F`), `ReadNewNotification` (`0x7E`), `GetNewNotification` (`0x7D`), and `ReadNotification` (`0x80`) against SMM2 v3.0.3 (`0x5f0170`, `0x5efcc0`/`0x13fbb00`, `0x5f0f00`/`0x13fc800`, `0x1c44590..0x1c45000`, and `CommonMsg_USen.szs` MSBTs): emit course notifications in `Item1` (`Course Info`: Played/First Clear → `kind=0`, Like → `kind=1`, Comment → `kind=2`, World Record → `kind=5`) with resolved course and maker names, include the previously missing `u32` (`+0x48`) in `Item3` (`News`), stop generating/returning `Kind=4` follow rows (since `NotificationOfficial.msbt` `kind=0` only renders `"A new Ninji Speedruns course, <name>, is now available."` and SMM2 has no follower notification template), advance `last_notif_read` on `0x7E` without clearing per-item `is_read` badges, and clear per-tab watermarks on `0x80`.
  - Fix `GetMiiClothes` (`0x3F`) and `UpdateMiiClothes` (`0x3E`) wire order (`u16 category`, `u16 itemNumber`, `bool isNew`, verified in v3.0.3 @ `0x14d8360`, `0x172e1b0`, `0x140f140`) and return the full 400-slot built-in catalog (`category 0..3`, `itemNumber 0..99`, overlaid with persisted `smm2.clothes` `is_new` overrides) so every outfit in `MiiClothesDataList.byml` is available in Dress Up.

- **Super Mario Maker 2 Maker Points formula fix (`internal/smm2store/social.go`, `internal/smm2store/full_test.go`, `openpak/prds#796`):**
  - Derive `MakerPoints` strictly from Likes received on published courses (`likes * 100`, matching `WeeklyMakerPoints = weeklyLikes * 100`) in both `GetUserStats` and `RankUsers("maker_points")`, removing the `uploads*10 + first_clears*5 + world_records*5` terms. Previously, players who had never uploaded a course could accumulate Maker Points (and Maker Points medals) from First Clears and World Records on other makers' courses while remaining absent from the Weekly Course Makers leaderboard (`0x3A`), and unliked course uploads also awarded Maker Points.

- **Super Smash Bros. Ultimate Quickplay diagnostic logging (`protocols/datastore.go`, `protocols/datastore_core_test.go`, `openpak/prds#789`):**
  - Log the parsed numeric rating fields (`u8, u32, u32, u32, f4_nz, u32`) of SSBU `DataStore` (`0x73`) method `0x52` (30B Quickplay match-start/match-end report) and the outer NEX struct framing dimensions of method `0x32` (1290B/1442B post-match report, keeping `Core::NotImplemented` until its response shape is verified), with redacted caller PIDs and no raw payload bytes or strings.

- **Mario Party Superstars `2306-0116` fix on friend, Room ID, and invite joins (`cmd/switch-nexd/main.go`, `cmd/switch-nexd/mario_party_test.go`, `openpak/prds#780`):**
  - Enable `JoinEchoSession = true`, `JoinRecapParticipate = true`, `FinalizeCreateSession = true`, `MatchModeAttribute = true`, and `FindByParticipant = true` on `mario-party-superstars`. Binary analysis of v0 `main.nso` (`01006FE013472000`) confirms `JoinMatchmakeSessionWithParam` (`0x6D/0x27`, `0xc22300` → `0xc26858`) uses the exact same `MatchmakeSession` response deserializer as `CreateMatchmakeSessionWithParam` (`0x6D/0x26`, `0xc26750`) and `AutoMatchmakeWithParamPostpone` (`0x6D/0x28`, `0xc26960`), and then waits up to 10 s in `NexMatchJoinSessionJob::WaitNotification` (`0xc01ae0`) for `NotifyParticipate` (`3001`) on the joiner. Previously, `0x6D/0x27` answered a bare `Bool(true)`, causing `Core::InvalidArgument` (`2306-0116`) whenever joining a friend room, Room ID, or invite. `FinalizeCreateSession` mints the 32-byte `SessionKey` and stamps `StartedTime` on `0x6D/0x26` (leaving `FinalizeParams` off), `MatchModeAttribute` isolates Worldwide random searches (`GameMode=1`) from open Friend/Private rooms (`GameMode=0x6xxx`), and `FindByParticipant` serves `0x6D/0x33` friend-room lookups.

- **Super Mario Maker 2 leaderboards region filtering, maker region normalization, and 64-bit PID Follow/Unfollow fix (`protocols/smm2.go`, `protocols/smm2_social.go`, `internal/smm2store/full_schema.go`, `internal/smm2store/pg.go`, `internal/smm2store/social.go`, `openpak/prds#759`):**
  - Remove the `target>>63 != 0` guard on `FollowUser` (`0x7B`) and `UnfollowUser` (`0x7C`) in `protocols/smm2.go`: OpenPak Switch `baas_user_id` PIDs use all 64 bits, so rejecting bit-63 targets returned `ResultInvalidArgument` (`"A communication error occurred"` with no error code in SMM2 v3.0.3 @ `0x14d7b84` → `0x60bf40`).
  - Treat the region list in `SearchUsersUserPoint` (`0x32`), `SearchUsersEndlessMode` (`0x33`), `SearchUsersBattleMode` (`0x34`), and `SearchUsersClearRanking` (`0x39`) as `accept_regions` (converting to the `0..3` complement for `RankUsers`) while keeping `SearchUsersTermsRanking` (`0x3A`) as `reject_regions`, matching SMM2 v3.0.3 (`0x0cbe560`, `0x14d18b4..0x14d2258`).
  - Persist `RegisterUserParam`/`SyncUserProfileParam`'s `RegionLanguageType` (`0..15`, v3.0.3 @ `0x281120`) in `smm2.users.language` and store the derived 4-region ID (`0=Asia`, `1=Americas`, `2=Europe`, `3=Other`, from country code with language fallback) in `smm2.users.region`, returning `(language, country, region)` in `SyncUserProfileResult` (`0x31`) and `region` (`0..3`) in `UserInfo`. Adds a one-time idempotent startup migration (`smm2.schema_migrations` id `20261223_normalize_smm2_user_regions`) to repair existing `smm2.users` rows. Previously, storing `0..15` in `region` alongside treating `[0,1,2,3]` as `reject_regions` hid every JP, US English (including emulators defaulting to en-US), Canadian French, and Latin American Spanish player from all leaderboards.
  - Exclude zero-score entries on `maker_points`, `weekly_maker_points`, `clears`, `first_clears`, and `world_records` leaderboards, align `RankUsers("maker_points")` with `GetUserStats` (`likes*100 + uploads*10 + first_clears*5 + world_records*5`), and compute competition ranks with SQL `RANK()`.

- **Super Mario Maker 2 false Versus disconnect popup fix (`protocols/smm2_battle.go`, `protocols/smm2_types.go`, `internal/smm2store/battle.go`, `openpak/prds#753`):**
  - Return `(prev, cur, penaltyApplied)` from `GetBattleRating` (`GetBattleModeRating` `0x75`) with `penaltyApplied=false` after normal completed Versus matches. In SMM2 v3.0.3 (`0x14e75e4` → `0x174853c..0x1748588`), the leading bool signals that a disconnect penalty was applied and queues dialog `0x31` ("Your Versus rating has decreased because the connection was interrupted while playing Multiplayer Versus"). Returning `plays > 0` caused the popup after every match; `GetBattleRating` now applies a one-time `-30` penalty and returns `penaltyApplied = newRating < prevRating` only when a stale unfinished Versus session (`mode=0`) remains in `smm2.battle_sessions`, leaving Co-op sessions (`mode=1`) untouched.

- **Super Mario Maker 2 drawing comments infinite-loading fix (`protocols/smm2_comments.go`, `protocols/smm2_courses.go`, `openpak/prds#750`):**
  - Set `CommentPictureReqGetInfoWithoutHeaders.filename` to `cm.ID` (without the `.png` suffix). In SMM2 v3.0.3 (`0x14b7530`, `0x14b84b0`, `0x151fc7c`, `0x15285d0`), the comment picture cache is keyed by `CommentInfo.id` while completed downloads look up the cache entry by `picture.filename`; the `.png` suffix prevented cache hits, leaving drawing comments loading indefinitely in a retry loop.
  - Return a short harmless header (`X-Rel: 1`, within the 7-char `FixedSafeString<8>` key buffer at `0x14c635c`) from `GetReqGetInfoHeadersInfo` (`0x86`). SMM2 v3.0.3 (`0x14e1a00`) returns early without storing `expiration` or `valid` when the headers list is empty, re-querying `0x86` on every download batch.

- Require a native relay descriptor request on both live secure sockets before
  admitting a NAT-incompatible pair to a registered room. Apply this to searches,
  explicit joins and participation. Preserve direct matching and invalidate
  capability on reconnect (openpak/prds#237).

- **Super Smash Bros. Ultimate Battle Arena isolation, stale secure-socket eviction, and explicit re-join fix (`cmd/switch-nexd/main.go`, `protocols/matchmaking.go`, `protocols/matchmaking_codes.go`, `protocols/smash_arena.go`, `prudplite/server.go`, `openpak/prds#720`):**
  - Isolate Quickplay (`0x6D/0x28`) from Battle Arenas (`0x6D/0x26` + `0x6D/0x37`): enable `MatchModeAttribute = true` and `FindByParticipant = true` on `super-smash-bros-ultimate`, reject non-auto-match and room-coded gatherings in `fitsRoom`, filter Quickplay rooms (`g.auto`) and apply NEX search criteria (`CodeWord`, `GameMode`, `MatchmakeSystemType`, `VacantOnly`, password exclusion, live host, password scrubbing) in `0x6D/0x34` (`smashBrowse`), and exclude Quickplay rooms from `0x6D/0x33` Friends' Battle Arena lookups. Previously, Quickplay searchers auto-joined active Battle Arenas (33+ times across 8 arenas in 7 hours of production logs), injecting Quickplay clients into Battle Arena Pia meshes and corrupting ring/ready states.
  - Supersede stale secure connections for the same PID on `CONNECT` in `prudplite.Endpoint.handleConnect` (evicting, running `OnDisconnect` once synchronously, and closing the old socket before marking the new connection connected), make `ConnectionByPID` prefer the newest `ID` deterministically, and guard `OnDisconnect` in `switch-nexd` against a newer live connection tearing down active gatherings. Fixes half-open zombie sockets stealing `3001`/`InitiateProbe` pushes and dropping newly joined Arenas on idle timeout.
  - Resend `JoinRecapParticipate` `3001` notifications and echo the pre-join `ParticipationCount` (without double-incrementing) when a player explicitly re-joins a gathering they are already seated in (`was == true`, e.g. retrying after a failed NAT punch without `EndParticipation`), and skip self-occupied rooms in `autoMatchmakeStep`.

- **Fix native Pia UDP relay 2000-epoch timestamp validation and MK8D `GetSessionURLs` 2.5 s wait stall (`protocols/native_relay.go`, `protocols/secureconnection.go`, `openpak/prds#237`):**
  - Validate native Pia UDP relay packet timestamps against Switch Pia's `2000-01-01T00:00:00Z` epoch (`Unix - 946684800`, binary-verified in `nn::nex::DateTime::ToPosixTime` at `0x02bfb4`) instead of the 1970 Unix epoch. Comparing against 1970 rejected 100% of live Mario Kart 8 Deluxe relay packets with `native_relay_bad_timestamp`, causing `2618-0006` disconnects whenever peers relied on the native relay during joins or mid-race P2P fallback.
  - Accept post-NAT `ReplaceURL` stations carrying `natm`/`natf` or a mapped UDP port (`>= 1024`) in `hasValidReplaceURL` even when `env.Pia.SetPa` is set. MK8D (`Pia 5.2.5`) does not attach `CID=` in `ReplaceURL`, so every `GetSessionURLs` (`0x15/0x29`) call—including during mid-race host migration—previously burned the full 2.5 s wait timeout.

- **Super Mario Maker 2 Multiplayer Versus rating outcomes and post-match voting fix (`internal/smm2store/battle.go`, `protocols/smm2_battle.go`, `protocols/smm2_courses.go`, `protocols/smm2_types.go`, `openpak/prds#701`):**
  - Fix `EndBattleMode` (`0x77`) outcome decoding to match SMM2 v3.0.3 (`1` = win, `0` = lose, `3` = draw/time-up, `5` = disconnect, `6` = quit, `7` = reached goal after winner with reduced loss penalty) and cap rating at `8000` (`0x1f40`), resolving inverted win/loss points and 0-point players staying stuck at 0 on wins or secondary finishes.
  - Populate `CourseInfo`'s 3rd and 4th status bytes (`multiPlayStatus`, `multiRatingStatus`) instead of hardcoded `0, 0`: SMM2 v3.0.3's `CanRateCourse()` requires `multiRatingStatus` `1` or `2` to enable Boo and Like on the multiplayer post-match rating screen (sending `0` left only Normal selectable).
  - Record personal multiplayer votes only on `PostRatingInfoBattleModePersonal` (`0x6A`) so the host's room-aggregate `PostRatingInfoBattleModeEntire` (`0x6B`) call never overwrites their own vote.

- **Tetris 99 match-start fixes for `2623-0001` and `2306-0332` (`eagle/server.go`, `cmd/switch-nexd/main.go`, `openpak/prds#698`):**
  - Add `IncludeServerNode` (and `KeepAfterDeparture`) to `eagle.Tetris99` so `NodeNotice` type `4` sets server node bit `0` (`all[1] |= 0x80`). Tetris 99 v2.6.0 (libeagle 2.6.1) rejects any ready bitmap with bit `0` clear and aborts match start with `2623-0001`; SMB35 (libeagle 2.0.4) keeps bit `0` clear.
  - Set `e.MessageDeliveryAck = true` on `tetris-99` so `MessageDelivery::DeliverMessage` (`0x1B/0x01`) returns an empty RMC success reply in addition to relaying the message, matching Tetris 99's NEX 4.6.9 `CallContext`/`ProcessResponse` (`0x8001`) and preventing the `2306-0332` (`Transport::Disconnected`) timeout at countdown `0`.

- **Tetris 99 solo lobby start at countdown 0 (`protocols/utility.go`, `openpak/prds#698`):**
  - Lowered the final minimum-player thresholds in `protocols.Tetris99IntegerSettings` (`key[9] = 1` at 75 s for public lobbies, stepping down `99 -> 50 -> 10 -> 2 -> 1`, and `key[61] = 1` at 60 s for private lobbies). In Tetris 99 v2.6.0 (`0x1b6ec`, `0x1b9b0`, `0x1c610`), the gathering host never resets the countdown at 0 and only starts once `current_players >= min_players`, so `min_players = 2` left lone players permanently stuck at `0`.

- **Super Mario Maker 2 `SyncUserProfile` comment/tag lock fix (`protocols/smm2.go`, `internal/smm2store/pg.go`, `internal/smm2store/full_schema.go`, `openpak/prds#697`):**
  - Return the maker's actual `comments_enabled` and `tags_enabled` booleans (plus the v1 trailing bool when the client sends a v1 struct) in `SyncUserProfileResult` (`0x31`) instead of hardcoded `false, false`, which SMM2 v3.0.3 writes directly into local save bits 5 and 6 (locking comments and tags on every sync).
  - Parse `SyncUserProfileParam`'s `u32 sync_flags` change bitmask (`+0xe8`, verified in v3.0.3 `exefs/main`) and only update `comments_enabled` / `tags_enabled` when bits `0x20` / `0x40` are set, so login syncs from already-corrupted local saves preserve server defaults and self-heal.
  - Add a one-time idempotent startup migration (`smm2.schema_migrations` id `20261221_reset_sync_user_profile_prefs`) restoring `comments_enabled=true, tags_enabled=true` for accounts affected during the regression window without overwriting future intentional toggles.

- **Super Mario Maker 2 v3.0.3 clear-check time, Play with Friends room discovery, and full Utility integer settings (`protocols/smm2_courses.go`, `internal/smm2store/pg.go`, `protocols/utility.go`, `cmd/switch-nexd/main.go`, `openpak/prds#684`):**
  - Read `clear_check_time` (`upload_time_ms`) from the 4th `u32` (`+0x74`) of `PreparePostCourseParam` (treating `0xFFFFFFFF` as `0`) instead of the 1st `u32` (`+0x68`, which v3.0.3 hardcodes to `5`, causing `00:00.005` / `00:00.000` display), and backfill existing `smm2.courses` rows with `upload_time_ms IN (0, 5)` from stored `smm2.courses.raw` on startup.
  - Serve the binary-verified v3.0.3 `Utility::GetIntegerSettings(0)` table (`protocols.SMM2IntegerSettings`, overridable via `SMM2_INTEGER_SETTINGS`), enabling all four Endless Challenge difficulties (`0..3`), Multiplayer Versus/Friends/Co-op (`4..6`), RTT & sync tuning (`9..20`, `22`, `33..35`), and Super Worlds (`36..37`) instead of only key `0`.
  - Enable `FindByParticipant = true` (`0x6D/0x33` friend room discovery for Play with Friends `GameMode=3`), `MatchModeAttribute = true` (isolating Versus `GameMode=1`, Co-op `GameMode=11`, and Play with Friends rooms), and `HoldForOpening = 4s` on `super-mario-maker-2`.

- **Super Mario Bros. 35 complete online feature set, Coin Rankings, Special Battle tracking, and Rewards (`openpak/prds#671`):**
  - Enable `MatchModeAttribute = true` on `super-mario-bros-35` and enforce exact `CodeWord` equality in `fitsRoom` so 35-Player Battle (`GameMode=10000`), Special Battles (`GameMode=20000+id`), and Password Matches stay strictly isolated.
  - Decode the full 38-byte NEX 4.6 `Ranking2GetParam` (`0x7A/0x05`, `0x0B`), return weekly reset metadata for `GetCategorySetting(100)`, serve weekly and past Coin Ranking boards (`r2-100-s<season>`) + Special Battle boards (`r2-<BoardId>`), fall back to OpenPak display names on missing `PutCommonData`, and answer `Utility::GetIntegerSettings(10)` with the `v1.0.2` Coin Ranking schedule (`epoch=1594598400`, `ceiling=999999`).
  - Parse `MatchmakeReferee::StartRound` (`0x78/0x01`), `EndRound` (`0x03`), and `EndRoundWithPartialReport` (`0x04`) results (`protocols/smb35_referee.go`) to populate weekly, all-time, and Special Battle Coin Rankings, persist Special Battle participants (`smb35_event_player`, cleared on erasure), expose `GET /internal/v1/events/{id}/participants` on `:22162` (`NX_INTERNAL_KEY`), emit OpenPak Rewards (`smb35_matches_completed`, `smb35_wins`, `smb35_top5_finishes`, `smb35_special_battles_played`, `smb35_coin_haul_1000`), and label SMB35 boards cleanly on `openpak.org/rankings`.

- **Risk of Rain Returns complete online matchmaking, lobby isolation, Public Lobbies, and Rewards (`cmd/switch-nexd/main.go`, `protocols/rorr.go`, `protocols/matchmaking.go`, `protocols/public_lobbies.go`, `protocols/sessions_rewards.go`, `openpak/prds#672`):**
  - Implement full `MatchmakeSessionSearchCriteria` filtering on `0x6D/0x34` (`BrowseMatchmakeSessionNoHolderNoResultRange`) for `risk-of-rain-returns` (`protocols/rorr.go`): filter by `GameMode`, `MatchmakeSystemType` (`1` Public / `2` Friends Only), `VacantOnly`, `ExcludeLocked`, `ExcludeUserPassword`/`ExcludeSystemPassword`, `CodeWord`, and live host presence, scrubbing `UserPassword` on browse.
  - Enforce Friends-Only (`MatchmakeSystemType=2` / `ParticipationPolicy=98`) and Private (`ParticipationPolicy=96`) access control on both `0x6D/0x34` browse and `0x6D/0x27` join against `Env.IsFriend`, and exclude Friends-Only/Private rooms from Quickplay (`0x6D/0x28`) auto-matchmaking.
  - Enable `MatchModeAttribute = true`, `HoldForOpening = 4s`, and `FindByParticipant = true` on `risk-of-rain-returns` so Quickplay rooms converge cleanly while hosts open participation and never cross-match with Custom Lobbies.
  - Surface public Quickplay rooms (`ParticipationPolicy == 95`) in `PublicLobbies()` while keeping Custom, Password-Protected, and Friends-Only lobbies private.
  - Add `WatchRoRRModeSessions` emitting `rorr_quickplay_sessions`, `rorr_friends_sessions`, and `rorr_squad_sessions` alongside `game_sessions.risk-of-rain-returns`, plus binary-verified protocol docs (`docs/risk-of-rain-returns.md`).

- **ARMS complete online matchmaking, Friends discovery, and mode Rewards (`cmd/switch-nexd/main.go`, `protocols/matchmaking.go`, `protocols/sessions_rewards.go`, `openpak/prds#667`):**
  - Enable `MatchModeAttribute = true` on `arms` so Party Match (`gameMode=1/101/1001/1101`), Ranked Match (`gameMode=2`), Friends (`gameMode=3`), and Party Crash (`gameMode=11/111/1011/1111`) queues stay strictly isolated.
  - Enable `FindByParticipant = true` on `arms` for Friends lobby discovery (`0x6D/0x33`) and return an empty list on `0x6D/0x36` (`FindSimpleCommunityByOwner`).
  - Add mode-filtered session watchers (`WatchArmsModeSessions`) emitting `arms_party_sessions`, `arms_ranked_sessions`, and `arms_friend_sessions` to OpenPak Rewards alongside `game_sessions.arms`, `arms_party_crash_joined`, and `arms_party_crash_points`.

- **Splatoon 2 automatic Rewards gear delivery queue (`protocols/splatoon2_anemo.go`, `protocols/splatoon2_anemo_rewards.go`, `cmd/switch-nexd/splatoon2_fest_http.go`, `openpak/prds#654`):**
  - Auto-sync owned `splatoon-2` items from OpenPak Rewards (`GET /internal/v1/adapter/inventory` via `REWARDS_URL` / `REWARDS_EVENTS_URL` with ETag caching and lazy catalog label lookup) into a persisted per-player Murch delivery queue (`s2_anemo` blob, cleared on account erasure) whenever the console calls `0x73/0x37 GetAnemoOrder` or OpenSplat reads `/internal/v1/s2/anemo/{pid}`.
  - Automatically populate `Pending` when empty and immediately promote the next queued item on Murch pickup (`0x73/0x38 CompleteAnemoOrder`) or active cancellation (`DELETE /internal/v1/s2/anemo/{pid}`).
  - Updated `PUT /internal/v1/s2/anemo/{pid}` to queue behind an active order instead of overwriting it, and added `?index=<n>` and `?scope=queue|all` queue management options on `DELETE`.

- **Private Battle / MatchmakeExtension (`0x6D`) fixes (`openpak/prds#641`):**
  - Parse optional trailing NEX 4.0 `JoinMatchmakeSessionParam` fields (`AdditionalParticipants`, `GIDForParticipationCheck`, `Option`, `Behavior`, `StrUserPassword`, `StrSystemPassword`) in `0x6D/0x27` (`JoinMatchmakeSessionWithParam`), enforcing `UserPassword` (`0x000300D5`), `SystemPassword` (`0x000300D6`), and `MaxParticipants` (`0x000300C8`) while preserving PICO PARK's `ResultSessionVoid` full-room response and password-free `0x07`/`0x1E`/`0x3B` joins.
  - Keep `UserPasswordEnabled` synced with `UserPassword` on session creation (`0x06`/`0x26`, including under `ForceOpenParticipation`) and partial updates (`0x6D/0x2C` flag `0x0100`).
  - Implement owner-only `0x6D/0x24` (`GenerateMatchmakeSessionSystemPassword`, 16-hex random password) and `0x6D/0x25` (`ClearMatchmakeSessionSystemPassword`), updating `SystemPasswordEnabled`.
  - Fix `0x6D/0x32` (`FindMatchmakeSessionByOwner`) to read a `u64` owner PID (instead of `u32`), filter by `OwnerPID == ownerPID`, and scrub non-participant sessions.
  - Fix `0x6D/0x33` (`FindMatchmakeSessionByParticipant`) to return each queried participant's own PID (deduplicated by `(pid, gid)`) so games checking multiple friends in the same room can match every friend entry.
- **Splatoon 2 full NEX feature set (`openpak/prds#613`, `openpak/prds#116`):**
  - Implement all remaining Splatoon 2 Ranking (`0x70`) methods verified from v5.5.2 `main.bin` (`protocols/splatoon2_ranking.go`): League Battle (`0x10 UploadLeaguePoint`, `0x11 GetLeagueResult`), X Rank (`0x16 UploadXPower`, `0x17 GetXPowerRanking`), Event Match (`0x18 UploadEventMatchResult`, `0x19 GetEventMatchResult`, `0x1A AcquireEventMatchRight`), and Splatfest revision 1 (`0x12` 64-bit scores, `0x14` clout/mode), persisted durably through `scorestore` blobs (`persist.go`) and cleaned on account erasure (`forget.go`).
  - Implement Splatoon 2 custom DataStore (`0x73/0x2F..0x45`, `protocols/splatoon2_datastore.go`, `protocols/splatoon2_anemo.go`): `0x31 GetCoconutObjects` (Inkopolis Square drawings backed by `CoreDataStore`), `0x32` Coconut action, `0x37 GetAnemoOrder` & `0x38 CompleteAnemoOrder` (Annie's Gear Shop & OpenPak Rewards Murch delivery, persisted under `s2_anemo`, emitting `splatoon2_anemo_pickups`), `0x42 PreparePostPlayLog`, `0x43 PrepareGetPlayLog`, and `0x3D`/`0x45` VS/Salmon Run battle history recording (`s2_playlog`, emitting `splatoon2_battles`), plus `NX_INTERNAL_KEY`-gated `/internal/v1/s2/anemo/{pid}` and `/internal/v1/s2/playlogs/{pid}` endpoints.
  - Enable `FindByParticipant` (`0x6D/0x33` friend session discovery) and `MatchModeAttribute` (mode queue isolation across Turf War, Ranked, League, Splatfest, and Salmon Run) on `splatoon-2`, plus PersistentGathering (`0x6D/0x11..0x16`, `0x36`).
  - Expose read-only `GET /api/v1/league.json` (with resolved team player display names) and `GET /api/v1/xpower.json` on the `splatoon-2` health listener (`:22322`), and mirror League Pair/Team and X Power per-rule best scores into `openpak-leaderboards` for all team members.
- Register Grounded (`01006F301AE9C000`, GameServerId `0x46D0AE00`, port base `23240`) in `cmd/switch-nexd/main.go` and `bin/title-ports.json` with `LegacyPia()` and `MatchmakeExtension` (`FinalizeCreateSession`, `JoinEchoSession`, `JoinRecapParticipate`, `FindByParticipant`); runtime access key injected via `NEX_ACCESS_KEY_GROUNDED` (`docs/grounded.md`, `deploy/nex-grounded.yml`).
- Subtract MK8D's `+1` wire tournament score offset (clamped at `0`) in the HTTP read/admin APIs (`internal/mk8dstore/api.go`, `api_admin.go`) so OpenKart displays the exact in-game point total while storage and `0x70/0x10` keep the raw `+1` wire value (`openpak/prds#587`).
- Enable `MatchModeAttribute` for `mario-kart-8-deluxe` in `cmd/switch-nexd/main.go` so tournament `AutoMatchmake` requests (`gameMode=5`, `attribs[0]=<tournament_id>`) only match the same tournament instead of joining Worldwide/Battle rooms (`openpak/prds#587`).
- Emit MK8D official cup `0x5a5a` `ChunkData` in the client's exact chunk order (`0, 2, 4, 5, 6, 7, 8, 3, 9, 10, 11, 1`) with `0x0000` always present for empty chunks `7`, `8`, and `10`, leave omitted `community_id` as `0`, and populate a non-zero packed UTC `UpdateDate` (`YYMMDDHH` + `minute/10`) on upsert (`openpak/prds#587`).
- Match MK8D 4.0.0 official cup defaults and validation in `internal/mk8dstore/api_admin.go` (default attributes `[1, 3, 1, 1, 1, 1, 1, 1, 3, 1, 1, 0xffffffff, 0xffffffff, 0, 0, 0, 0, 0, 0, 0]`, team-game toggle at index `3` instead of vehicle index `4`, Fixed Period defaults `repeat_type=3`, `gameset_num=5`, `battle_time=4`, `end_daytime=395616`, `end_time=4800`, metadata `revision=0x6a` and `version=0` without forcing `0` to `1` in `EncodeTournamentMetadata`, and `swkbd` limits of 20 runes for name and 12 runes for `red_team`/`blue_team`). In `SaveTournament`, splice a deterministic 12-digit `101`-prefixed `community_code` into player-created `SimpleSearchObject` blobs when the client sends `""` (preserving raw metadata, schedule, and trailing bytes), and reload the stored descriptor in `0x6D/0x3D` (`CreateCompetition`) so the echoed reply carries the assigned code (`openpak/prds#587`).
- Encode MK8D `0x5a5a` tournament `ChunkData` metadata as little-endian (matching Switch MK8DX's `uint16` LE lengths, `uint32` LE fields, and UTF-16LE strings), enforce the `0x200` (512-byte) client buffer cap on official cup admin validation/upsert, keep a strict big-endian read fallback in `parseTournamentMeta`, and repair legacy big-endian official cup blobs to little-endian on read in `officialCupBlob` while preserving liveliness bytes. In `SearchSimpleSearchObject` (`0x6D/0x39`), strip whitespace/hyphens from community codes, treat NEX `DateTime::Future` (`year >= 9999`) as unbounded, skip the `starts`/`ends` window for exact ID or code lookups so upcoming tournaments can be found and favorited, and emit a compact redacted search diagnostic log (`openpak/prds#587`).
- Align `mario-kart-8-deluxe` `MatchmakeExtension` (`0x6D`) and `Ranking` (`0x70`) tournament/competition handlers (gated on `env.mk8dReady()`) with `NintendoClients` `matchmaking_mk8d.proto` / `ranking_mk8d.proto`: return ordered `list<SimpleSearchObject>` from `0x41` (`GetFavoriteCompetition`), implement `0x3B` (`JoinMatchmakeSessionWithExtraParticipants`) returning `buffer session_key`, route `0x3D`/`0x3E` to `CreateCompetition`/`DeleteCompetition`, log hex and return `NotImplemented` for undocumented `0x42`/`0x43` without mutating tournaments, and return bool `true` from `0x70/0x11` (`UploadCompetitionRankingScore`) while leaving non-MK8D titles unchanged (`openpak/prds#587`).
- Raise `animal-crossing-new-horizons` core `title-storage` limits to `32 MiB` max object size and `256 MiB` account quota when `SWITCH_NEX_CORE_STORAGE=datastore` is enabled, supporting ACNH 3.0+ Slumber Islands (`openpak/prds#582`).
- Treat NEX `DateTime::Future` (`year >= 9999`, e.g. `9999-12-31 23:59:59`) as an unset date bound in `coredatastore` `SearchObject` queries so clients like ACNH 3.0 Slumber Islands find saved slots instead of filtering with `created >= 9999-12-31` (`openpak/prds#582`).

## v0.23.21 — 2026-12-16

- **Super Smash Bros. Ultimate Shared Content (`openpak/prds#143`):**
  - Implement SSBU Shared Content publishing (`0x3E`, returning 8-character Content IDs), tab and Hot! browsing (`0x42`), batched Yeah/action updates (`0x60` on rating slot `0`), and post-playback telemetry (`0x4A`/`0x4B`) over `title-storage` (`internal/coredatastore/smash.go`).
  - Raise `super-smash-bros-ultimate` `title-storage` limits to `32 MiB` max object size and `256 MiB` account quota.
  - Add authenticated read-only HTTP API (`internal/smashapi` on `SMASH_API_ADDR`) and optional OpenVerse activity emission on publish (`SMASH_ACTIVITY_URL` / `SMASH_ACTIVITY_KEY`, `docs/smash-shared-content.md`).

## v0.23.20 — 2026-12-16

- **Super Smash Bros. Ultimate idle keepalive fix:**
  - Acknowledge connected PRUDPLite packets outside types `0..4` when `NeedsAck` is set (covering Pia 5.19's type-8 secure-stream keepalive sent roughly every 3s), mirror each packet's virtual ports on ACK, and record unknown packet types and short `<5B` `DATA` frames in the post-CONNECT close summary (`post=[...]`). Fixes the ~35–60s `2306-0332` disconnect while idling in the Online menu, Quickplay, or waiting in a Battle Arena.

## v0.23.19 — 2026-12-16

- **Super Smash Bros. Ultimate Quickplay, Shared Content, and PRUDPLite fixes (`openpak/prds#390`):**
  - Answer SSBU `DataStore` (`0x73`) methods `0x5E` (Quickplay eligibility pre-check) and `0x52` (Quickplay match-start report) with empty replies, `0x50` with an empty list, and `0x42` (Shared Content search) with `Struct{empty list}` + `Struct{u16 0}` in both core-backed and legacy modes.
  - Enable outbound PRUDPLite `DATA` fragmentation (`FragmentData: true`) for `super-smash-bros-ultimate`.
  - Carry the negotiated PRUDPLite `MinorVersion` on `CONNECT-ACK` (matching `SYN-ACK`) instead of `0`.
  - Probe idle WebSocket-upgraded secure sessions with RFC 6455 WebSocket `Ping` (`0x9`) frames instead of injecting synthetic PRUDPLite `PING` frames, keeping bare TCP fallback on PRUDPLite `PING`, and record compact post-CONNECT non-RMC frame counts (`post=[...]`) on session close.

## v0.23.18 — 2026-12-15

- **Super Smash Bros. Ultimate online fixes (`openpak/prds#390`):**
  - Answer SSBU `Utility` (`0x6E`) method `0x0A` with `Struct{bool false, u32 0}` so pre-Quickplay eligibility checks do not fall through to the empty `UpdateCurrentUser` reply and trigger the in-game unstable network connection error.
  - Serve exact SSBU startup `DataStore` (`0x73`) extension shapes consistently with and without core storage (`0x3C`/`0x3D`, `0x53`/`0x61` empty replies, `0x54` list + `Struct{u32, u32, u32, u64}`, `0x5F` `Struct{bool false}`).
  - Title-gate `MatchmakeExtension` (`0x6D`) method `0x3A` for SSBU so queue-mode probes return the requested `u32` group (defaulting to `2` on empty/zero) without colliding with MK8D's tournament ID list parser.
  - Keep idle connected secure PRUDPLite sessions alive by refreshing the read deadline on WebSocket `ping`/`pong` control frames and sending server-initiated PRUDPLite keepalive `PING`s (on a separate sequence counter) before closing on idle timeout (fixing the ~2-minute `2306-0332` menu disconnect). Log `CONNECT-ACK` write errors cleanly instead of discarding them.

## v0.23.17 — 2026-12-15

- Clear cached NAT classes when a player disconnects or opens a new secure connection (`Register`/`RegisterEx`), preventing stale strict-NAT state from stranding players in solo auto-match rooms after changing networks.
- Log incompatible-NAT skips in `autoMatchmakeStep` once per skipped room per search so NAT-gated Worldwide/Regional searches are visible in server logs.

## v0.23.15 — 2026-12-15

- Send the participant roster to a Mario Kart 8 Deluxe player joining by room ID so the game can connect to the host.

## v0.23.14 — 2026-12-15

- Fix Mario Kart 8 Deluxe private room creation by fragmenting large replies and completing version 1 official cup descriptors. Existing cups work without a database migration.

## v0.23.13 - 2026-12-15

- **Prevent low-NAT joiners from disconnecting MK8DX and P2P rooms:**
  - Infer peer NAT classes from StationURL `natm`/`natf` parameters on `Register`/`RegisterEx`, `ReplaceURL`, and `RequestProbeInitiationExt` (not only `ReportNATProperties`, which MK8DX does not use to report a NAT type), and prevent unclassified `(0, 0)` reports from erasing a known class.
  - Mask Switch Pia's upper flag bits in `classifyNAT` (`natf=33`/`34` -> open/moderate) and keep unreported mappings (`natm=0`) from classifying as open.
  - Enforce `canSeat` on explicit joins (`joinByGID` `0x6D/0x07,0x1E,0x27` and `Participate` `0x15/0x0B`), allow same-household LAN peers behind strict NAT (`sameLAN`), and evict non-host joiners whose post-join `ReplaceURL` reveals an incompatible NAT before `GetSessionURLs` / `GetParticipantsURLs` hands out peer endpoints.
  - Enforce gathering ownership on `UnregisterGathering` (`0x15/0x02`), `UnregisterGatherings` (`0x15/0x03`), and `DeleteGathering` (`0x15/0x21`) so a non-owner cannot tear down a room for everyone.

## v0.23.1 - 2026-12-14

- Restore Smash Ultimate's empty-list replies for DataStore methods `0x3D` and `0x53` when core storage is enabled. Online startup still needs verification on a console.

## v0.23.0 - 2026-12-14

- **Mario Kart 8 Deluxe Weekend Cups (`protocols/mk8d.go`, `matchmaking*.go`, `internal/mk8dstore/`)**:
  - Title-gated MK8D `MatchmakeExtension` (`0x6D`) handlers `0x36`..`0x41` (`Create/Update/DeleteSimpleSearchObject`, `SearchSimpleSearchObject` with `SimpleSearchParam` filtering, `SearchSimpleSearchObjectByObjectIds`, `Register/Unregister/GetFavoriteCompetition`) on `env.MK8D != nil`, keeping Smash Ultimate room codes (`0x37`/`0x38`) and probes (`0x3A`) unchanged.
  - Added full `0x5a5a` tournament metadata & `SimpleSearchObject` encoder/parser (`EncodeTournamentMetadata`, `EncodeSimpleSearchObject`), `mk8d.tournaments.official` mutation locks, `mk8d.favorite_tournaments` with account erasure, real per-season `TeamScores` aggregation, public-only filtering on `GetCompetitionInfo`, extended `/api/v1/tournaments` (`?official=true`), and `MK8D_TOURNAMENT_ADMIN_KEY`-gated `/internal/v1/tournaments/{validate,,{id},{id}/participants}` routes.
  - Namespaced MK8D `kart_tournaments_entered` Rewards keys per season (`mk8d:<id>:<season>`).
- **ARMS Party Crash (`protocols/arms_festa.go`, `datastore*.go`, `cmd/switch-nexd/arms_festa_http.go`)**:
  - Added binary-verified `Utility::GetIntegerSettings(2)` schedule delivery (keys `0..9`, decimal `YYMMDDHHMM` start, optional `1070`), `DataStore::RateObjectWithPosting` (`0x2B`/`0x2C`) & `GetRating`/`GetRatings` interception for `900000 + FestaID`, durable `scores.blobs` tallies/player records, Rewards emissions (`arms_party_crash_joined`, `arms_party_crash_points` capped `<= 500`), account erasure, `GET /api/v1/fests.json`, and `ARMS_FESTA_ADMIN_KEY`-gated `/internal/v1/fests/*`.
- **Tetris 99 Maximus Cup Referee Tracking (`protocols/t99_events.go`, `ranking2.go`, `cmd/switch-nexd/t99_events_http.go`)**:
  - Recorded `MatchmakeReferee::StartRound` Eagle `eventID > 0` participants in `scores.blobs` (`t99_event_player`), emitted `tetris99_maximus_cups_joined` (`t99:<event_id>`), wired account erasure, and mounted `NX_INTERNAL_KEY`-gated `GET /internal/v1/events/{id}/participants` on `:23152`.

## v0.22.0 - 2026-12-14

- Splatoon 2 Splatfest Rewards & participant export (`protocols/splatoon2_fest.go`, `cmd/switch-nexd/`):
  - Namespace `splatfests_joined` distinct keys as `s2:<id>` and emit `splatfest_matches.s2` on `UploadFestivalScore` (`0x70/0x14`), keyed by match `uniqueId` when nonzero.
  - Track per-player Splatfest match counts and mount `GET /internal/v1/fests/{id}/participants` (`NX_INTERNAL_KEY`, `Cache-Control: no-store`) on the `splatoon-2` health listener for Pakka Rewards badge grants.

## v0.20.0 - 2026-12-14

- Expose read-only `GET /api/v1/fests.json` on the `splatoon-2` health listener (`:22322`) so Pakka can monitor recorded Splatoon 2 Splatfest votes, team scores, and current leader (`openpak/prds#268`).

## v0.16.0 - 2026-12-13

- Add optional [MK8D play groups](docs/mk8d-rankings.md#optional-private-and-modded-play-groups)
  for consenting players, with private unranked rooms and separate modded course boards.
  Standard matchmaking stays unchanged when no roster is configured.

## v0.15.3 - 2026-12-02

- **Fix Pia `StationLocation` mismatch (`2618-0502` in Kirby's Dream Buffet) and `GetSessionURLs` lock/wait stall (`openpak/prds#180`):**
  - Removed `carryMappedPortToPublic` and `learnSelfStation` (`protocols/secureconnection.go`, `protocols/nattraversal.go`). Pia's `JoinMeshJob::AnalyzeJoinResponse` validates exact `StationLocation::operator==` between the host's `(public, local)` station URLs returned by `GetSessionURLs` (`0x15/0x29`) and the host's own `StationLocation` inside `JoinResponse`. Because the console never updates its own `public.port` after `Register`/`RegisterEx` (nor its `local.port` to its ephemeral NAT-probe socket), rewriting either on the server caused joiners to immediately remove the host station and abort with `2618-0502` on both same-LAN and cross-household connections. Same-LAN hairpin withholding in `pushInitiateProbe` is preserved.
  - `stationURLListWithHostWait` (`protocols/secureconnection.go`) now releases `env.mu` while polling so a concurrent host `ReplaceURL` (`0xB/0x7`) is no longer blocked behind the joiner's 2.5 s wait, and `hasValidReplaceURL` no longer requires `CID > 0` for legacy Pia titles (`!env.Pia.SetPa`, such as ARMS and Splatoon 2) that never send `CID` in `ReplaceURL` (eliminating an unconditional 2.5 s stall on every `GetSessionURLs` call).

## v0.15.2 - 2026-12-02

- **MatchMaking `GetParticipantsURLs` (`0x15/0x10`) excludes the caller (`openpak/prds#58`):** `gatheringStationURLs` now skips `pid == self` when `self != 0` so `GetParticipantsURLs(gid)` returns only the *other* participants' station URLs. Previously it echoed the caller's own stations back; NEX `NATTraversalClient::StartNATSession` probes every `RVCID` in the returned list without filtering out self, so Rivals of Aether tried to hole-punch its own CID, waited 10 s for a self-probe that the server ignored, reported `FAILED (detail=200)` even though the punch to the host succeeded in ~53 ms, and aborted with "There was an error making a connection." Verified live between two `--netns` Harbor consoles on Rivals of Aether (36 ms P2P lobby/match).

## v0.15.1 - 2026-11-30

- **Tetris 99 integer settings (`openpak/prds#49`):** added `protocols.Tetris99IntegerSettings` as the default `GetIntegerSettings(0)` table for the `tetris-99` profile (32 keys: `0..9` public lobby fill schedule, `20..22` garbage delay seconds, `30..31` phase-transition thresholds, `32` attacker cap, `40..42` skill-tuning flags, `50` table index, `60..61` private-lobby schedule, and `70..79` attacker-bonus table). Derived directly from Tetris 99 v2.6.0's validation table (`0xa1eafc..0xa1eb74`, where any missing key raises `2-ARZNA-0008`) and built-in offline defaults (`0x4edf4`, `0x4a9f8`, `0x3d310`). Still overridable via `TETRIS99_INTEGER_SETTINGS`.

## v0.15.0 - 2026-11-29

- **Core-backed DataStore adapter (card openpak/prds#131):** opt-in `SWITCH_NEX_CORE_STORAGE=datastore` (default off) routes standard Switch NEX DataStore (`0x73`) calls to OpenPak's core `title-storage` service (`v0.7.0`: D1 blob tier, D2 recipients, D3 search/filters, D4 ratings, D5 metadata-only updates) using 64-bit Switch PID <-> account resolution via the account core `Links` service (`internal/lb.DialIdentity`, namespace `switch`, subject `%016x`).
  - Covers all 17 DataStore titles (`mario-kart-8-deluxe`, `super-mario-maker-2` generic methods, `super-mario-odyssey`, `super-smash-bros-ultimate`, `splatoon-2`, `animal-crossing-new-horizons`, `arms`, `clubhouse-games-51`, `dont-starve-together`, `kirbys-dream-buffet`, `mario-party-superstars`, `mario-strikers-battle-league`, `mario-tennis-aces`, `monopoly`, `risk-of-rain`, `risk-of-rain-2`, `risk-of-rain-returns`). Mario Kart 8 Deluxe's OpenKart read API (`MK8D_API_ADDR`) also reads ghosts and bodies from `title-storage` when flipped. SMM2 custom Course World methods and SMO balloon methods (`0x2F`-`0x35`) stay intact.
  - Fails fast at startup if `SWITCH_NEX_CORE_STORAGE=datastore` is enabled without `SWITCH_NEX_TITLE_STORAGE_ADDR`, `SWITCH_NEX_TITLE_STORAGE_KEY` (or `TITLE_STORAGE_INTERNAL_KEY`), or `SWITCH_NEX_CORE_ADDR`/`SWITCH_NEX_CORE_KEY` (falling back to `MK8D_CORE_*` / `ACCOUNT_GRPC_ADDR` / `ACCOUNT_INTERNAL_KEY`).
  - Added `internal/titlestoragepb`, `internal/coredatastore`, `protocols/datastore_core.go`, `cmd/switch-nexd/corestorage.go`, unit tests against mock `title-storage` and `Links` gRPC servers, and [docs/core-backed-storage.md](docs/core-backed-storage.md).

## v0.14.4 - 2026-11-06

- **DataStore trace (card openpak/prds#143):** `SWITCH_NEX_TRACE_DATASTORE=<title>[,<title>]` logs every DataStore (0x73) call of those titles, including ones a stub answers, as `datastore-trace method=0x.. call=N req=.. resp=..` with masked hex bodies (the caller's own PID shown as `[pid]`, printable text runs of 6+ bytes as `[str:N]`, 4096 bytes max). Off by default. Used to map Super Smash Bros. Ultimate's undocumented methods 47-84 from one console session.

## v0.14.3 - 2026-11-05
- **Clean stop (card openpak/prds#131):** SIGTERM/SIGINT exit 0 after a bounded (5 s) shutdown instead of Go's default status 2, which raised a false "unit failed" alert on every stop or restart.

## v0.14.2 - 2026-11-05

- Data duplication audit (openpak/prds#131): SMM2 maker names follow the account. `Env.AccountName` (the display name of a NEX PID whose login this process proved, from the identity answer) overrides the maker name the game sent, on reads and when the game registers or syncs its profile; the stored `smm2.users.name` stays as the fallback for makers who are not signed in (0 rows today). `users.name`, `users.country` and `users.mii` are the game's own profile fields and are listed in `.dedup-allow` with that reason; the CI dedup-lint is wired. No schema change.

## v0.14.1 - 2026-11-04

- **Permanent state** (openpak/prds#85): the tournaments of the non-MK8D titles (with the id counter, so an id is never reused) and the
  notification data each player last published (the "visit a friend" source) are written through to the score store's blob table
  (Postgres when `SWITCH_NEX_DATABASE_URL` is set; namespaces `tourn`, `tournseq`, `notif`) and loaded on first use after a restart.
  Both namespaces are covered by account erasure. `friends` stays a cache refilled from nx-baas.

## v0.14.0 - 2026-11-04

- **Account erasure** (card openpak/prds#120): `DELETE /internal/accounts/{account_id}/data` with `Authorization: Bearer $ACCOUNT_ERASE_KEY`,
  served on every title's healthz port (base+2, container network only). Env unset: 503. Answers `{"service":"switch-nex","rows":N}` and logs
  one line `account erased`. The account's PIDs come from the account core's `switch` links (`SWITCH_NEX_CORE_ADDR/_KEY`, or `MK8D_CORE_ADDR/_KEY`);
  with no core configured the route answers 502, never a silent success. See [docs/erasure.md](docs/erasure.md).
- Erased per PID, in every title: `scores.entries` (including rows still waiting for an account link), the Ranking/Ranking2/Splatfest records in `scores.blobs`
  (`r2board`, `r2common`, `rkcommon`, `festvote`), the reconnect table (address to PID, memory and database copy), the nx-baas proof and voice-room records, and the in-memory copies
  (friends, notification data, title version, NAT class, Ranking records, Splatfest votes, SMM2 profile cache, tournaments).
- Super Mario Maker 2 (`smm2.*`): the maker profile, unpublished and deleted courses with their bodies and relations in the bucket are deleted;
  **published courses stay**, credited to nobody (owner 0), like published mods. Mario Kart 8 Deluxe (`mk8d.*`): profile, score packs, legacy score rows and every
  ghost/data object with its bucket body are deleted; **tournaments a player created stay**, owner 0. The Splatfest tallies (sums) carry no player and stay.
- `smm2store.Blobs.Delete`; `protocols.Env.ForgetPIDs`; `scorestore.Store.ErasePIDs`; `smm2store`/`mk8dstore` `ErasePIDs`.

## v0.13.1 - 2026-11-04

- Docs: unsupported methods listed so the titles page promises nothing it does not do (openpak/prds#113).

## v0.13.0 — 2026-11-04
- **The Ranking / Ranking2 titles file their scores in the core leaderboards** (card #63, parent #40), the way Mario Kart 8 Deluxe does since v0.12.0.
  Set `SWITCH_NEX_LEADERBOARDS_ADDR/_KEY` and `SWITCH_NEX_CORE_ADDR/_KEY` on a title's unit to turn it on (unset: the old local store and contract, unchanged).
  Generic uploads, Ranking2 puts and Splatfest contributions (`fest<id>`, sum) go to the core for players with an account link; the Ranking2 board,
  `GetRanking` and `EstimateMyRank` are read back from the core, so the board is no longer kept in memory or in the `r2board` blobs.
- **Never dropped:** a score from a player with no link yet, or met by a core outage, stays in `scores.entries` (new columns `uid`, `misc`, `latest`, `is_add`, `migrated`);
  an importer (start, then every ten minutes) moves those rows into the core when the link exists and only marks them `migrated`. Existing rows and the old `r2board` blobs
  are imported the same way. Prod held 0 score rows and 0 `r2board` blobs at cut-over.
- Kept where they were: Ranking2 common data (name, Mii, binary) and Ranking common data (blobs, keyed by PID), the Splatfest votes and team tallies (`festvote`, `festsum` blobs),
  the reconnect table. The per-title rankings contract (`RANKINGS_ADDR`) is not served once the core is on; the website reads the core's `/t/<title>`.
- Tests: routing between core and local rows, import once linked, core outage, restart, rows from before the core, Ranking2 served from the core.

## v0.12.0 — 2026-11-04
- **Mario Kart 8 Deluxe scores moved to the core leaderboards service** (card #63, parent #40). Time trials, tournament seasons,
  the ranking reads (global, around, self, by PID, by unique id, group filter) and the OpenKart read API all go through
  `openpak-leaderboards` (gRPC) with PID <-> account resolved through the account core's links (`internal/lb`). The server keeps the wire
  and the common data/ghosts; it keeps no score table. `MK8D_LEADERBOARDS_ADDR/_KEY` and `MK8D_CORE_ADDR/_KEY` are required (the title
  refuses to start without them, like the database).
- **Migration:** `MigrateLegacy` copies `mk8d.scores` and `mk8d.competition_scores` into the core at start, oldest first, marks rows
  `migrated` and never deletes them; a PID with no account link waits and is retried every ten minutes; a row on a last-upload-wins board is
  skipped when the core already holds a newer entry. Production held 0 rows in both tables at cut-over.
- The MK8D rankings contract (`RANKINGS_ADDR`) is no longer served by this title; the website reads the core's `/t/mario-kart-8-deluxe`.
- Tests: legacy migration (no row dropped, unlinked PID waits, newer entry kept), a restart over the same core, core outage, no account link.

## v0.11.0 — 2026-11-03
- Per-RMC logging: one line per auth and secure RMC call (title, stage, protocol, method, reply size, ms) on stderr. Never the body.

## 2026-11-03 — v0.10.4: no silent fall back to memory, reconnect table and session clock in Postgres

- A title with Ranking or Ranking2 now refuses to start (after four attempts) when `SWITCH_NEX_DATABASE_URL` is
  unset or unreachable; Mario Kart 8 Deluxe does the same for `MK8D_DATABASE_URL` and Super Mario Maker 2 for
  `SMM2_DATABASE_URL`. `SWITCH_NEX_ALLOW_MEMORY=1` is the explicit local-development override. One score store
  (two connections) now serves the whole process.
- The `-recall-file` reconnect table (address to PID, 24 h TTL) is kept in the score store's blob table when
  `SWITCH_NEX_DATABASE_URL` works. The first start carries the existing file over and leaves it in place; without a
  database the file is used as before. The honeypot's `handshakes.jsonl` is a capture log, not player state, and stays a file.
- rewards-emit v0.3.0: the session clock goes through `PersistSessions` (`sessions/<metric>`), so a restart no
  longer loses a half-served session; with `REWARDS_EMIT_DATABASE_URL` the reward event outbox is durable too. Session
  event ids are now `<metric>:<gathering>-<created>:switch:<pid hex>`; the SMM2 title no longer creates a second client.

## 2026-11-03 — v0.10.3: Ranking2 boards, common data and Splatfest tallies survive a restart

- Persistence audit (card openpak/prds#83): the Ranking2 in-game boards, Ranking2 and Ranking common data and the
  Splatoon 2 Splatfest votes and team tallies were memory only. They are now written through to a new
  `scores.blobs` table of the score store (Postgres with `SWITCH_NEX_DATABASE_URL`) and loaded on the first request
  after a start. Covered by `TestRestartKeepsRankingState`.

## 2026-11-03 — v0.10.2: two players behind one router keep their LAN stations

- Brings the `fix/same-public-ip-lan` work (commits 294a3bb, 6e23daf, until now only in a hand-built binary mounted
  over the image on clubhouse-games-51) onto main: two consoles sharing one public IP are given each other's LAN
  station instead of the NAT-mapped one. That binary predated the rankings listener, which is why
  clubhouse-games-51 never started `RANKINGS_ADDR`; it runs the image binary again.

## 2026-11-03 — v0.10.1: score store keeps at most two short Postgres connections

Postgres is shared and capped at 100 connections.

## 2026-11-03 — v0.10.0: session events for every matchmaking title, persisted rankings

- Rewards: every title with a matchmaking store reports online sessions as `game_sessions.<title name>`
  (36 titles; the Eagle titles super-mario-bros-35, pac-man-99 and tetris-99 included, counted from their
  gatherings). The three family metrics (`kart_sessions.mk8dx`, `turf_sessions.s2`, `brawl_sessions.ult`) are kept.
  tmnt-shredders-revenge and super-mario-odyssey have no matchmaking store and report none.
- Rewards: `splatfests_joined` (distinct key: festival id) on Splatoon 2 UploadFestivalScore;
  `kart_tournaments_entered` (key: tournament id) when a Mario Kart 8 Deluxe competition score is stored.
- New `internal/scorestore`: scores of Ranking UploadScore / UploadScorePack, Ranking2 PutScore and the Splatoon 2
  Splatfest contributions are kept per (title, board, player), best per board (order flag and update mode honoured),
  in Postgres (`SWITCH_NEX_DATABASE_URL`, schema `scores`) or in memory without it, and served through the rankings
  contract on `RANKINGS_ADDR` (`auto` = port base + 5). Answers to the game are unchanged. Mario Kart 8 Deluxe keeps its own store.
- Not stored: Ranking 0x11 SubmitScore outside Mario Kart 8 Deluxe (layout unconfirmed), Mario Maker 2 point rankings.

## 2026-11-03 — v0.9.2: login token trimmed at the first non-token byte

An emulator handed its title an id_token without a terminator; the title sent the token with
339 bytes of stale buffer behind it and nx-baas refused every login (2306-0806). switch-nexd
now cuts the login token at the first byte outside the base64url-and-dots alphabet before
asking nx-baas. A retail console never trips this. Found in the Harbor title sweep (card #11).

## 2026-11-02 — v0.9.1: rankings contract for Mario Kart 8 Deluxe

- `mario-kart-8-deluxe`: serves the OpenPak rankings contract (network `switch`) on `RANKINGS_ADDR` (for example `:9090`; off when empty), read-only, container network only. Boards: one time-trial board per course with a stored time (fastest first) and one board per tournament season with a stored score (highest first), straight from the existing Postgres tables. Rows carry the NEX pid only. The other titles keep their boards in memory or store none, so they serve nothing.

## 2026-11-01 — v0.9.0: Mario Kart 8 Deluxe rankings, competitions and ghosts

- `mario-kart-8-deluxe`: Ranking 0x70 now stores and serves (Postgres, `MK8D_DATABASE_URL`): UploadScore with
  best-time / overwrite update rules, GetRanking / GetRankingByPIDList / GetRankingByUniqueIDList as real
  `RankingResult` (global, around-self, self modes, standard and ordinal ranks, group filter, top-1000 ceiling),
  GetCompetitionRankingScore / UploadCompetitionRankingScore / GetCompetitionInfo, UploadScorePack /
  GetScorePack, persisted common data. The one-zero-byte answers and the 0x04/0x16 behaviour are unchanged.
- Fixed the `ranking: ... upload category=` log, which printed the structure length as the category.
- Tournaments (MatchmakeExtension create / search / delete) are durable with a store.
- DataStore ghosts (`DSMK8D`, bucket `nex-mk8d`): PreparePostObject / CompletePostObject / PrepareGetObject
  with presigned S3, GetMeta(s), SearchObject, persistence slots, DeleteObject. Parameters are logged in hex
  for the first console capture.
- Read API for OpenKart on `MK8D_API_ADDR` (`:22854`): courses, rankings, ghosts, objects, players, tournaments.
- `smm2store.Blobs.Fetch` (object body read) for the ghost body endpoint.
- See `docs/mk8d-rankings.md` (FACT vs INFERRED, console test). Not console-tested.

## 2026-11-02 — v0.8.8: rewards online sessions

- Mario Kart 8 Deluxe, Splatoon 2 and Smash Ultimate report online sessions (two players sharing a gathering for 3 minutes, `REWARDS_SESSION_MIN`) to the rewards service.

## 2026-11-01 — v0.8.7: rewards events from SMM2

- Super Mario Maker 2 reports completed course uploads and course downloads (plays) to the rewards service
  (`REWARDS_EVENTS_URL` / `REWARDS_EVENTS_KEY`; unset = off). Async, never blocks a call.

## 2026-11-01 — v0.8.3: Splatoon 2 Splatfest Ranking methods

- `splatoon-2` only: Ranking 0x12 GetFestivalResult, 0x13 UploadFestivalVote, 0x14
  UploadFestivalScore, 0x15 DeleteFestival, layouts from the public NintendoClients wiki, in-memory
  tallies. 0x19 GetEventMatchResult stays NotImplemented (no public layout). See
  `docs/splatoon2-fest.md`. Not console-tested.

## 2026-11-01 — v0.8.6: SMM2 settings may reference variables

- `SMM2_*` values go through `os.ExpandEnv`, so a quadlet can say `$PGPASSWORD` and take the secret from the shared .env.

## 2026-11-01 — v0.8.5: SMM2 creates its bucket

- `super-mario-maker-2` creates the `nex-smm2` bucket on start when missing. An end-to-end test client
  (`internal/smm2store/e2e_test.go`) drives upload, completion, thumbnail, download and the read API
  against a real Postgres and MinIO; run on 2026-11-01 against production MinIO.

## 2026-11-01 — v0.8.4: Super Mario Maker 2 course storage

- `super-mario-maker-2`: courses are stored. Upload (66, 68, 26, 132), download (25), delete
  (4), `GetCourses` (70) and the Latest, Advanced, PostedBy and PointRanking searches
  (73, 72, 74, 71) are served from Postgres (`smm2` schema) with bodies and thumbnails in the
  `nex-smm2` bucket through presigned URLs (hand-rolled SigV4, checked against AWS examples).
  Maker profiles are durable. Off unless `SMM2_DATABASE_URL` is set. New dependency: pgx v5
  (MIT). Read API for the OpenMaker course site on `SMM2_API_ADDR`. Field meanings the wiki
  lists as Unknown are inferred and flagged in `docs/smm2-courses.md`; no console upload has
  been seen yet.

## 2026-10-27 — v0.8.2: Astroneer friend join (FindByParticipant)

- Console-measured with two Switches: hosting works both ways, but the
  friend lookup (`0x6D/0x33 FindMatchmakeSessionByParticipant`) got an
  empty list, so the joiner never received a gathering id and sent no
  join at all. `FindByParticipant` is now on for `astroneer` (same
  shape as the risk-of-rain-2 friend-join fix). Invites already notify
  (type 3001); this unblocks the join itself.

## 2026-10-27 — v0.8.1: duplicate wave-2 entries removed

- Castle Crashers Remastered, Nobody Saves the World and Pico Park
  were briefly re-registered at 23200-23220 before the existing
  23060/23070/23080 entries were found. The duplicates never served
  traffic (the live units kept running) and are removed here; only
  Nidhogg 2 (`28DDB000`, base 23230) is new. The re-derivation
  confirmed the three live keys byte-for-byte.

## 2026-10-27 — v0.8.0: Astroneer real pair + four wave-2 titles + honeypot (superseded by v0.8.1)

- Astroneer re-pointed at its production pair (`2EE4D000`,
  `REDACTED_KEY`, read from the plaintext pak ini): the
  `openpak_astro_key` patched-client profile is retired, the patch
  set superseded, and the `ga57-lp1` router gives way to
  `g2ee4d000-lp1`. See `docs/astroneer.md`.
- New registered titles: Castle Crashers Remastered (`2458D100`,
  base 23200), Nobody Saves the World (`2CA9E100`, base 23210),
  Pico Park (`2C3C9A00`, base 23220), Nidhogg 2 (`28DDB000`, base
  23230) — same-call/same-pool native evidence; see their docs.
  (The first three duplicated the live 23060/23070/23080 entries
  and were removed in v0.8.1; only Nidhogg 2 is new.)
- NEX SNI honeypot (`-honeypot-base`, base 23190 on prod): unknown
  game SNIs route to a handshake-logging endpoint for offline key
  recovery; see `docs/honeypot.md`.

## 2026-10-27 — v0.7.0: Astroneer registered (patched-client profile)

- New registered title: Astroneer (routing ID `A57`, base 23180,
  empty access key) — production pair unrecoverable statically
  (AES-encrypted pak), so consoles run the `openpak_astro_key`
  patch; see `docs/astroneer.md`. Runtime confirmation still open
  (patched SNI `ga57-lp1`, empty-key CONNECT).

## 2026-10-27 — v0.6.0: Rivals of Aether registered

- New registered title: Rivals of Aether (`2A28FB00`, base 23160,
  access key `REDACTED_KEY`) — GameMaker NEX-login literal pool in the
  update main; see `docs/rivals-of-aether.md`. Runtime/DNS
  confirmation still open (derived SNI `g2a28fb00-lp1`).

## 2026-10-27 — v0.5.1: Gang Beasts moves to base 22390

- First pick 22210 was already bound on the production host by the
  Splatoon 3 service (a non-NEX title outside the registry survey);
  Gang Beasts moves to 22390/22391/22392, verified free with `ss`.

## 2026-10-27 — v0.5.0: three new titles, Eagle relay answers

- New registered titles: SpeedRunners (`2C186B00`, base 22360),
  Gang Beasts (`2F56A000`, base 22210), Lethal League Blaze
  (`21117E00`, base 23170) — server IDs and access keys recovered
  from IL2CPP metadata and native construction; see
  `docs/speedrunners.md`, `docs/gang-beasts.md`,
  `docs/lethal-league-blaze.md`.
- Also newly registered since v0.4.1: PAC-MAN 99 (lobby schedule,
  relay sessions kept after rounds), Tetris 99 (libeagle 2.6.1
  measurement entry), TMNT: Shredder's Revenge (Ranking2
  leaderboards).
- Eagle: answers a client's Disconnected with our own close
  (WebSocket close frame) before closing.
- Diag: registered/participant station logging with full URLs.
- CI: builds on GitHub-hosted runners, publishes images with the
  org `GHCR_TOKEN`.

## 2026-10-23 — v0.4.1: station diagnostic carries the NAT type

- `SWITCH_NEX_DIAG_STATIONS` lines now include each station's `type`, `natm`
  and `natf`, so a failed P2P pair (ARMS 2618-0513, phone hosting on mobile
  data) shows which side reports a symmetric mapping. Still opt-in per title.

## Unreleased — identity enforcement is the default (ALPHA-11)

- `-require-identity` defaults to true: logins whose BAAS token cannot be
  proven are refused instead of falling back to the unproven name, and the
  ticketless-recall path stays closed. Development-only probes pass
  `-require-identity=false` explicitly.
- Startup refuses to serve enforcement with no resolver (`-identity-url` /
  `NX_INTERNAL_URL` unset): fail closed, not fail open. `NX_REQUIRE_IDENTITY`
  sets the flag from the environment (explicit flag wins); an unparseable
  value is fatal.
- `resolveLogin` refuses even if the startup gate were bypassed. Banned
  accounts were already refused enforced or not; unchanged.
- Coverage: startup-gate, enforced-without-resolver, tokenless, foreign
  (404) and env-override tests; full module suite green. Production quadlets
  need no new setting beyond the `NX_INTERNAL_URL` they pass — verify the
  `identity: enforcing` startup line (docs/deploy.md).

## Unreleased — Duck relay investigation

- Resolve shared relay source rewriting through production host networking;
  migrate and reverify all 18 NPLN API paths without changing coturn or binaries.
  External exact-destination/STUN mapping checks prove bidirectional UDP
  forwarding and reject an unbound third source.
- Add a Duck-only operator probe mode that advertises an inactive relay socket
  without binding reported addresses. Retail relay use and crash resolution
  remain unverified; the existing permissive TLS fake is not real-service proof.
  Evidence and rollback locations are recorded in docs/duck-game.md.

## Unreleased — shared participant endpoint replies

- MatchMaking 0x15/0x10 now accepts a gathering ID and returns a flat
  list of StationURL strings, as specified by the NEX IDL. The old nested
  lists were not RVConnectionData and were unparseable by a standard client.
- MatchMakingExt 0x32/0x04 now accepts 32-bit gathering IDs and returns
  GatheringURLs structures instead of interpreting inputs as player IDs.
- Initial public station fallback preserves the reported game port instead
  of substituting the unrelated TLS/TCP source port. Client-reported public
  mappings and per-console LAN endpoints remain intact.
- StationURL updates retain one dictionary entry when switching between
  string and integer representations; parsed fields no longer duplicate.
- Regression coverage exercises station identity/ports across all 29 title
  profiles and reads flat two-console endpoint replies over real TLS for
  Castle Crashers, Nobody Saves the World and PICO PARK.
- Real-game household acceptance remains pending. This change does not
  establish external UDP mappings or implement a relay.


## 2026-10-12 — v0.3.45: joins answer per the NEX IDL

- The plain (0x07) and Ex (0x1E) joins answer the session key as a Buffer.
  The NEX IDL reads both replies as session_key (NintendoClients'
  IDL-generated matchmaking client); only the 0x27 WithParam join takes the
  full session. PICO PARK joins with 0x1E, which explains every failed run:
  the bare bool has no length prefix to read a buffer from and the session
  parses as a garbage length — both rejected game-side in under two seconds
  with no follow-up, whatever the notification pairing. This is the first
  profile change that predicts a *different* console behavior rather than
  another identical failure.
- Clubhouse join test now pins the key buffer for 0x07/0x1E; new
  end-to-end pico test walks create/browse/0x1E and checks the returned
  key equals the created session key. Full suite and vet pass. Awaiting
  the console verdict: station fetch and P2P should follow the join.

- The shape/presence matrix so far: echo+recap, bool+recap, echo+default and
  echo+silent all fail identically (RPC accepted, game-side rejection under
  two seconds, no station fetch). bool+silent is the remaining cell: if the
  NEX IDL shape is right and the pushes were the poison, this proceeds.
- First-batch test expects the bare bool for pico-park again. Full suite
  and vet pass. Awaiting the console verdict.

- PICO PARK seats explicit joiners without pushing anything: neither the
  recap nor the default pairing survived console runs, and the pushes are
  the last join-time element never isolated — every failure looks identical
  (RPC accepted, game-side rejection in under two seconds, no station fetch
  ever) across both reply shapes and both pairings. If the joiner proceeds
  now, the pushes were the poison and the pairing gets bisected next; if it
  fails identically, pushes are innocent and the reply content is next.
- New `JoinMutePushes` Env flag with a regression test; `-dump` lists it.
  Full suite and vet pass.

## 2026-10-12 — v0.3.42: Heroes of Hammerwatch initial profile

- Registered Heroes of Hammerwatch — Ultimate Edition
  (`heroes-of-hammerwatch`) on 23110/23111/23112 with game server
  `2075E100` and access key `REDACTED_KEY`. The pair is adjacent-config
  evidence in the updated main (ID built at 0x7c7d44/0x7c7d48, key
  literal at 0xa615b3); the derived SNI is DNS-confirmed by the
  2026-10-12 retail trace (`g2075e100-lp1` dialled 21:58:02 UTC,
  websocket upgrade, catch-all 404 while unrouted), and the game uses
  the websocket carriage the server already speaks per connection.
  CONNECT signatures still need the first routed boot. Ticketed
  `prudps` stations, modern Pia shape (Pia 5.24.0: type 0x0B with Pa),
  independent matchmaking, normalized creation, full-session joins and
  participant recaps; only the linked
  MatchmakeExtension/NATTraversal/SecureConnection set is registered
  (the Ranking hits are a LAN job name and DDL boilerplate).
  Provenance and the deployment bundle:
  `docs/heroes-of-hammerwatch.md`. No version exception needed: the
  installed v524288 (`00080000`) equals the gated latest.
- The same image carries the Duck Game scaffold and the Full Metal
  Furies profile (both still undeployed; their sections below stand).
- TLS checks cover both login methods, distinct identities behind one
  address, modern station registration, browsing, joining, participant
  notifications and the explicit-join recap. These are not retail
  gameplay results.

## Unreleased — Full Metal Furies initial profile (console-verified)

- Registered Full Metal Furies (`full-metal-furies`) on
  23120/23121/23122 with game server `2C82EE00` and access key
  `REDACTED_KEY`. The pair was adjacent-config evidence in the available
  (outdated, content 131072) main — ID built into w8 at 0x2d95c/0x2d960
  and stored at 0x2d964, key literal at rodata 0x40a9f47 loaded by
  adrp/add at 0x2d968/0x2d96c — and is now console-measured (below).
  Ticketed `prudps` stations, legacy Pia shape (Pia 5.11.3:
  type 0x03 with no Pa), independent matchmaking, normalized creation,
  full-session joins and participant recaps; only the linked
  MatchmakeExtension/NATTraversal/SecureConnection set is registered
  (the `NEX_R2`/`NEX_RK` banners have no protocol clients behind them;
  the Ranking hit is a LAN job name). Provenance and deployment:
  `docs/full-metal-furies.md`. Deployed 2026-10-12 ~22:15 UTC as
  `openpak-switch-full-metal-furies` (local arm64 binary mount,
  Traefik SNI `g2c82ee00-lp1`, secure TCP 23121 admitted and
  persisted).
- Console-verified 2026-10-13: Harbor and Switch logged in proved
  (title `010079300AD54000`, version `00050000`), created/joined gid
  914033 and completed the NAT punch (`rtt=102ms`); the owner played
  the game between the two, with a clean leave/idle teardown. A
  sustained full co-op run and leave/rejoin are still unverified.

## 2026-10-12 — v0.3.41: Pico Park default join pairing

- PICO PARK drops the recapped join for the default pairing (3001 about the
  joiner to the room, 122000 to the joiner). The recap was applied from the
  pattern, never console-measured — and it is the one join-time element
  constant across every failed console run: with either reply shape the join
  is accepted at the RPC layer and rejected game-side in under two seconds,
  with no station fetch ever following. Static RE of the updated client
  (0x6D call sites, notification dispatcher range, NEX spec reply shapes)
  constrained everything else; the pairing is what a clean two-console run
  now decides.
- TestRoomJoinRecapsTheHost no longer lists pico-park; the first-batch
  browse/join regression still covers its echoed session. Full suite and vet
  pass.

## 2026-10-12 — v0.3.40: Pico Park back on session-echo joins

- PICO PARK's boolean join reply (v0.3.36) was accepted at the RPC layer in
  four console runs but the game never followed up: no station fetch, no P2P,
  "failed to connect to the lobby" on screen, and the abandoned seat lingering
  as a ghost owner. A bare bool carries no session key and no stations, so the
  joiner has nothing to start P2P with; the 3x retry that motivated the bool
  predates the gid-only participants-URLs fix and may have been the station
  fetch failing rather than the echo. Joins answer the full session again, as
  every other P2P title does.
- The join regressions cover the echoed session for all three first-batch
  profiles once more. Full suite and vet pass. Awaiting one clean two-console
  run: join, station fetch, P2P.

## Unreleased — Duck Game scaffold (trace pending)

- Registered Duck Game (`duck-game`) on 23100/23101/23102 with an
  intentionally empty access key: the game server ID and key are still
  unknown (no ASCII/UTF-16 key literal and no same-call login pair in the
  117 MB updated main; the auth hostname formats `g%08x` at runtime), so
  CONNECT signatures go unverified and no route, quadlet or catalogue
  entry exists yet. Ticketed `prudps` stations, legacy Pia shape
  (Pia 5.12.1), independent matchmaking, normalized creation,
  full-session joins and participant recaps; only the linked
  MatchmakeExtension/NATTraversal/SecureConnection set is registered.
  Provenance and the reserved (not deployed) bundle:   `docs/duck-game.md`.
- TLS checks cover both login methods, distinct identities behind one
  address, legacy station registration, browsing, joining, participant
  notifications and the explicit-join recap. These are not retail
  gameplay results.
- Deployed 2026-10-12: the trace recorded console-measured game server
  `25E42700` (`g25e42700-lp1.s.n.srv.nintendo.net` at 21:12:43 UTC, one
  second after Duck Game's aauth). Traefik SNI route, `duck-game`
  container (local arm64 binary mount), host firewall for secure 23101
  and public login/register probes pass. The access key is still unknown;
  retail gameplay validation is pending.

## 2026-10-12 — v0.3.38: one lobby at a time

- A console that creates or joins a gathering now leaves every other room it
  is still seated in. Game-side a console is in one lobby; server-side the old
  seat survived — a failed join the game never backs out of, a new room hosted
  while the old one still lists its host — and the abandoned room stayed
  browsable under a ghost owner (PICO PARK 2026-10-12: gid 870838 outlived its
  players while both sat in 870839).
- Seating moves through the shared leave helper, so counts, notifications,
  ownership and empty-room deletion stay consistent on the move.
- leave_test.go replays the trace (host leaves, ghost hosts anew, join
  follows) and the mirrored join path. Full suite, race detector and vet
  pass.

## Unreleased — Monopoly for Nintendo Switch

- Registered Monopoly for Nintendo Switch (`monopoly`) on 23090/23091/23092
  using the same-call ID/key pair from the owner's updated client
  (`2E041D00` / `REDACTED_KEY` at key load `0x560370`, call `0x560394`,
  NEX 4.3.1 / Pia 5.9.0). Ticketed `prudps` stations, legacy Pia shape,
  independent matchmaking, normalized creation, full-session joins and
  participant recaps; Ranking, Ranking2, MatchmakeReferee and an empty-list
  DataStore are registered because the binary links those modules.
  Ubisoft's own HTTPS (`public-ubiservices.ubi.com`) stays out of scope.
  Profile choices still require a game trace.
- Added a Traefik routing fragment (`deploy/nex-monopoly.yml`) and
  per-title provenance notes (`docs/monopoly.md`). The existing quadlet
  generator picks up the new unit automatically.
- TLS checks cover both login methods, distinct identities behind one
  address, legacy station registration, browsing, joining, participant
  notifications and Ranking2 common-data. These are not retail gameplay
  results.

## 2026-10-12 — v0.3.37: leave paths keep the full bookkeeping

- Participate/CancelParticipation (0x15.0x0B/0x0C) only flipped the roster map:
  Cancel left the count up with nobody told and ownership never moving, while
  Participate added an uncounted seat. Both now share the EndParticipation
  bookkeeping (count, notify, ownership migration, delete-when-empty), and a
  duplicate leave is a no-op instead of a second decrement.
- EndParticipation and connection teardown delete the gathering once the last
  participant is gone, whatever path they left by; ownership pointing at an
  already-departed player is repaired while someone remains to hand to.
- Console-observed on PICO PARK (gid 870055 stayed browsable after its host
  left): the host's exit migrated ownership to a joiner whose game had already
  failed the join, so the room outlived everyone actually in it. Rooms now tear
  down reliably when the last server-side participant leaves; a failed join
  that never leaves server-side still holds its seat until that console
  disconnects.
- New leave_test.go pins the Cancel-then-EndParticipation exit sequence and
  the all-disconnected teardown. Full race suite and vet pass.

- Pico Park's first console trace showed JoinMatchmakeSessionEx succeeding at
  the RPC layer but being retried three times, with no subsequent request for
  participant stations. Its full-session join reply was an unverified profile
  assumption; Pico Park now gets the standard boolean result while keeping its
  participant recap notifications.
- Repeated explicit joins no longer inflate participation count. A fresh
  two-console gameplay run is still needed to confirm the handoff.
- The explicit-join regression now checks Pico Park's boolean reply while
  continuing to verify the participant recap notifications.
- The browse/join regression checks the boolean result and continues through
  participant station lookup.

## 2026-10-12 — v0.3.33: Castle Crashers gid-only participants URLs

- Castle Crashers Remastered calls MatchMaking GetParticipantsURLs (0x15/0x10)
  with only the gathering ID and no PID list (4-byte body). The server answered
  Core::InvalidArgument and the console dropped with "lost connection to
  Nintendo Switch Online" right after creating its room. A missing or empty PID
  list now answers every current participant's stations instead of refusing.
- Regression test replays the retail call shape (gid only, req=4B) and fails
  with 0x1000a without the fix. Full race suite and vet pass. Gameplay
  verification on console/Harbor remains pending.

## 2026-10-12 — v0.3.32: first new NEX batch

- Registered Castle Crashers Remastered, Nobody Saves the World and PICO PARK
  on 23060/23070/23080 using ID/key pairs traced in the owner's updated clients.
  Each gets ticketed secure stations, independent matchmaking, normalized
  creation, full-session joins and participant recaps. Castle Crashers also
  gets Ranking2. Profile choices still require a game trace.
- Added a Traefik routing fragment and per-title deployment/provenance notes.
  The existing quadlet generator picks up the three new units automatically.
- TLS checks cover both login methods, distinct identities behind one address,
  station registration, browsing, joining, participant notifications and
  Castle Crashers' Ranking2 endpoint. These are not retail gameplay results.
- Deployed: all three new quadlets active on the published 0.3.32 image; auth
  SNI routes and host firewall installed. External CA-verified probes pass both
  login methods, ticketed secure connects and Register, plus Castle Crashers'
  Ranking2 call. Internal health checks pass; voice URLs are loaded and catalogue
  state is alpha/NEX. Actual game-client acceptance remains pending.

## 2026-10-12 — v0.3.31: SMB35 accepts the winner's end-of-round report

- The owner confirmed Switch/Harbor gameplay after v0.3.30, but whichever
  device placed first received `2306-1807` at the end of the round. Production
  logs show the eliminated player's EndRound succeeded and deleted the shared
  round; the winner's later EndRound failed with MatchmakeReferee::RoundNotFound
  (`0x006F0007`). Eagle reports now retain the shared round so all participants,
  partial reports and retries can complete. The existing one-hour pruning on
  new round creation limits retention. Other titles keep their lifecycle.
- TLS NEX regression tests exercise both finishing orders, partial/final/no-report
  completion, retries, late parameter lookup and genuine unknown-round errors.
  The test reproduces the failure before the fix.
- Full-room tests cover 35 authenticated WebSocket players, membership bitmaps
  and notices, StartMatch broadcast, shared counters and selective updates across
  byte boundaries. Referee tests accept all 35 players' partial/final/retry
  reports with the winner last, and verify old rounds still expire.
- Deployed 09:10 UTC. The running image matches the published `0.3.31` digest;
  NEX and CA-verified Eagle health pass. The public two-client NEX/Eagle probe
  accepts both 81-byte EndRound reports in both finishing orders and retains
  the shared parameters. Retail end-of-round confirmation remains pending.

## 2026-10-12 — v0.3.30: SMB35 gets its Eagle gameplay relay and handoff

- Super Mario Bros. 35 could match players and relay lobby state but never leave
  the countdown: the Eagle gameplay listener and its handoff were absent.
  The title now sends each participant a revision-1 notification with the room's
  relay URL and a signed, player-specific ticket. A separate TLS/WebSocket
  listener on 22163 shares the NEX gathering's lifetime and admission state.
- Eagle v2.0.4 login, fragmented tickets, readiness and node notices, ping/pong,
  addressed and broadcast game RPC routing, and the 32 shared counter RPCs are
  implemented. Departures revoke admission; gathering destruction closes the
  relay room. Session counts include the creator, detailed participants carry
  their protocol names, and the Eagle referee names the round ID in its start
  notification to all participants, including the initiator.
- Two-client WebSocket tests cover login, shared counters, JoinMatch/StartMatch
  and game-packet forwarding, room isolation, forged/expired/wrong-room tickets,
  revocation and cleanup. TLS NEX tests cover per-player handoffs, session counts
  and the referee notification. The full suite passes with the race detector;
  retail Switch/Harbor gameplay still needs the owner's retest.
- Protocol and license sources: [Eagle provenance](eagle/provenance.md).
  `github.com/coder/websocket` v1.8.15 is pinned with its ISC notice in the image.
- Deployed 08:46 UTC; CA-verified external health and a live synthetic two-client
  NEX-to-Eagle probe pass (handoffs, relay login/readiness, shared counters and
  StartMatch broadcast). Retail-game acceptance still requires the owner's test.

## 2026-10-12 — v0.3.29: Minecraft can resolve a friend's hosted world

- Minecraft: Nintendo Switch Edition discovered a friend's world but selecting
  it failed with a network error in both hosting directions. The joiner's
  FindBySingleID (`0x15/0x15`) always received `RendezVous::SessionVoid`
  (`0x80030073`), even with the host's gathering alive: the handler was an
  unconditional error stub. It now looks up the gathering and returns a true
  result plus a length-framed `MatchmakeSession` holder with the current world
  data. Missing gatherings still fail; malformed requests answer InvalidArgument.
- Response layout follows the public [Match Making protocol, method 21](https://github.com/kinnay/NintendoClients/wiki/Match-Making-Protocol#21-findbysingleid).
  Protocol and TLS integration tests cover live-world lookup, its holder framing,
  current application data, missing worlds and malformed input.
- **Owner-verified after deployment:** a retail Switch hosts with Harbor joining,
  and Harbor hosts with the Switch joining; both directions work (2026-10-12).

## 2026-10-11 — v0.3.28: Mario Tennis Aces sessions get the measured server's create-time shape

- **Mario Tennis Aces** online Free Play: matchmaking, the NAT punch (16 ms and 128 ms) and the
  Pia mesh all completed, the host closed participation, and then both consoles sat on the match
  loading screen indefinitely with no server call and no error (2026-10-11, a real Switch and
  Harbor on the ROG 3, both roles, gid 741123 and 741124). Tennis was one of five titles without
  `FinalizeCreateSession` (with Mario Party Superstars, Super Mario Bros. 35, Strikers and
  Odyssey), and none of the five has been seen playing peer-to-peer here; every title that does
  play has it. Its sessions therefore kept the creating client's own count and key, and a join
  only added one to that count. The measured server Tennis was measured working against normalises
  every session at create: host counted, 32-byte session key, start time, attributes padded to
  6, `@SR`/`@GIR`. Tennis now gets `FinalizeCreateSession` + `FinalizeParams`, and
  `JoinEchoSession` + `JoinRecapParticipate` for friend joins.
- Tennis links NEX 4.3.5 and Pia 5.9.6 (its SDK banners), not Pia 5.19 as docs/parity.md
  had it. The public station keeps the 5.19 shape the measured server served it; the punch works.
- Not console-verified at release: the retest is the same Switch + ROG 3 Free Play match.

## 2026-10-11 — v0.3.27: simultaneous "join random" meets in one room

- Kirby's Dream Buffet: two players pressing join random together ended in two rooms
  (37 ms apart). The title creates its room closed and opens it itself ~2 s later, and
  searches only see open rooms, so the second search found nothing and created its own.
  A search that fits a room an earlier search just created, still closed, now waits for
  the host's OpenParticipation (`Env.HoldForOpening`, 4 s, Kirby's Dream Buffet and
  Risk of Rain 2) and joins it once open, so the joiner still gets the host's real station.
  A room that never opens releases the searcher after 4 s to create its own. Rooms made by
  an explicit create, and titles without the setting, behave as before.
- Find-or-create is atomic under the store's matchmaking lock, and searches pick the
  oldest fitting room first (were: map order), so searches arriving in the same
  millisecond cannot both create. The participation flag is read and written under the
  store lock.

## 2026-10-10 — v0.3.26: no personal data in logs

- Logs no longer carry pids, NSA ids, nicknames, login names, tokens or client
  addresses. Where two lines have to be matched, they carry a short per-process tag
  (`redact.Tag`: keyed HMAC prefix, key random per start, so tags cannot be compared
  across restarts or reversed).
- RMC bodies (names, ids, tickets inside) are not logged any more; the `rmc` line keeps
  sizes only. `NEX_TRACE_BODIES=1` brings the hex back for a local debug run.
- Room codes, code words, session descriptions and matchmake parameters are logged as
  presence or length only. Read errors drop the `net.OpError` addresses.
- `TestLogsCarryNoPersonalData` runs a proven login and a secure session and fails if a
  known id, name or token reaches the log.

## 2026-10-10 — v0.3.25: Mario Party's settings, Super Mario Maker 2's profile and Course World

(v0.3.24 carried the same changes; its CI failed on a startup race in `serve`, fixed here: `Endpoint.Listen` runs inline, so a `Close` right after `serve` no longer finds a nil channel.)

- **Mario Party Superstars** logged in, got an empty GetIntegerSettings map and went
  back to its menu. Its v1.1.0 main parses a real map and looks up keys 0-5 of index 0
  (an empty map: give up; a missing key: abort). The default is now the game's own
  built-in table: `0=1000` (peer-drop RTT, ms), `1=1000 2=500 3=250` (RTT-icon
  thresholds), `4=20` (rejoin host wait, s), `5=1` (rejoin on). `MPS_INTEGER_SETTINGS`
  still overrides it, and the box sets the same six values.
- **Super Mario Maker 2**: GetUsers (0x73.0x30) carries a `GetUsersParam` structure and
  failed its parse on every boot ("Couldn't retrieve uploaded courses", Course World
  communication error). Now: GetUsers answers UserInfo v3 or NotFound per PID (an empty
  list is the caller), RegisterUser stores the Mii picker's profile, SyncUserProfile
  answers `SyncUserProfileResult`, and the Course World hub's lists, endless mode,
  battle rating and event status answer valid empties. The station is `prudps`, so the
  CONNECT carries the ticket.

  **Still missing for course sharing** (shapes in kinnay's `datastore_smm2`):
  - profiles persist only in memory (a restart sends a maker back to the Mii picker);
  - upload: PreparePostObjectCourse (0x42) and PreparePostRelationObject (0x84,
    thumbnails and the clear-check replay) need an object store and presigned POSTs,
    then CompletePostObjectsCourse (0x44);
  - download: PrepareGetObject (0x19, now NotFound) with real URLs, and
    GetReqGetInfoHeadersInfo (0x86);
  - a course table (9-character codes, metadata, stats, CourseInfo with thumbnail
    relations, 32 slots per maker) behind every search: latest, popular/point
    ranking, advanced, pick-up, endless, and the Network Play battle pools
    (SearchCoursesBattleMode 0x4D/0x4E), which an empty catalogue probably leaves
    unable to start a versus or co-op match;
  - play-side writes: PostPlayResult*, ratings, death positions, comments, follows,
    super worlds, events; StartBattleMode/EndBattleMode (0x76/0x77) answers;
  - methods with no public shape (0x7D, 0x7F, 0x81, 0x82, 0x97, 0x98, 0xA7, 0xA8)
    still answer NotImplemented; the request bytes are logged if a console calls them.

## 2026-10-10 — v0.3.23: four titles from the multiplayer sweep

(v0.3.22 carried the same changes; its CI run failed on a racy relay test and published nothing.)

- **Mario Golf: Super Rush** private rooms and **Super Mario 3D World + Bowser's Fury**
  listed rooms: the joiner left exactly 10 s after a clean join (`Unable to enter the
  room.` / `An error has occurred.`). An explicit join (0x6D.0x27) now sends the recap
  (`JoinRecapParticipate`): 3001 about the joiner to everyone, then one 3001 per
  existing participant to the joiner. 3D World also echoed `count=0` (a created room
  counting nobody, no session key) and gets `FinalizeCreateSession`. Golf keeps
  `FinalizeParams`: its ranked lobbies were measured working with it.
- **Mario Tennis Aces** 2306-0116 after login: the empty-list DataStore profile answered
  PostMetaBinary (0x73.0x15) with a bare u32; it now answers the u64 data id the client
  reads. Data ids start from the clock, so a restart never reissues one.
- **Super Mario Bros. 35** matchmaking never completing (host 2/2, joiner 1/1):
  DeliverMessage (0x1B.0x1) is now a relay, as on the measured server: no RMC answer, the
  message stamped with sender, sender name and reception time and pushed to the
  recipient principal or every participant of the gathering, the sender included.

## 2026-10-10 — v0.3.21: a ticketless secure connection binds to its own login or none

A title whose station URL is `prudp` (MK8D, Tennis, Risk of Rain, SoR4, DST and
the rest without `prudps`) opens its secure connection with an empty CONNECT: no
ticket, nothing naming the player. It used to take **the title's latest login in the
last 30 s**, so two consoles logging in in the same second were both handed the
second one's PID (multiplayer sweep 2026-10-10, MK8D note 1). Now (`recall.go`):

- every login is claimable **once**, for 30 s, by a CONNECT for the same title, and
  only from the login's own address when that address is known;
- when more than one login could be meant, the CONNECT is **refused** (the console
  retries) instead of guessed; only a ticket (`prudps`) separates two consoles behind
  one address that log in in the same second;
- a re-CONNECT with no login in flight is answered only by an address that has played
  the title as exactly one PID (persisted, 24 h; the old one-PID-per-address file is
  ignored on load, its addresses were all Traefik's).

The auth stage reaches us through Traefik's TCP passthrough, so the login only ever saw
Traefik's address. The title listeners now read a **PROXY protocol** header (v1 or v2)
from a private/loopback peer, so with `proxyProtocol` on the `nex-*` Traefik services
the login is recorded under the console's address and two households never compete for
each other's login. Without the header the listener behaves as before. The bind log
lines carry no PID or address.

Deployed 2026-10-10 with `proxyProtocol: version 2` on all 22 `nex-*` services. Traefik
itself only sees rootless podman's 10.89.x forwarder address, so for now the header names
10.89.x and pairing is by title (claim once, refuse when ambiguous); see docs/deploy.md 2e.

## 2026-10-09 — v0.3.20: latest version only, and versions never share a match

aauth (nx-baas) already turns an outdated title away with 2124-3001. The login now
checks too: the token's `nintendo.ai`/`av` go to nx-baas's `/internal/title-version`
(the same table), and a version below the latest is refused with
`Authentication::ApplicationVersionIsOld` (0x00680013, 2306-0819), which carries the
console's own update-required dialog. That catches a token cached from before an update
was published. An nx-baas that cannot answer lets the player in.

Matchmaking keeps versions apart: a gathering takes its creator's version, and a player
of another version is not auto-matched into it, not shown it by any browse (ACNH's code
browse included) and not let in by its id (SessionVoid). An unknown version (no token,
or not 8 hex digits) meets everyone, as before. Every auto-matchmake now logs its search
criteria and the searcher's version.

## 2026-09-28 — v0.3.18: Don't Starve Together gets the measured server's whole create-time shape

Hosting got as far as a created gathering, its own Participate push, both shards
running — and then each shard reported "no available shard [Master|Caves] connected"
forever, with no socket call behind it. DST's RakNet on Switch is backed by Pia (the
binary links the whole `nn::pia::transport` stack), so a shard link that never opens is
a netgroup that never opened: the Risk of Rain failure with the crash filed off.

`FinalizeCreateSession` was already on, so the session was bounded, keyed, timestamped
and occupied. What it stops short of is the half the measured server applies **unconditionally
to every session of every title**: attributes padded to 6 and `@SR`/`@GIR` stamped. DST
was reading a session with short attributes and neither param. Both halves are on for it
now, `State = 1` included.

Not console-verified yet; this is the next thing a host run tests.

## 2026-09-28 — v0.3.17: Don't Starve Together (game server 251BB200)

One registry entry, ports 23050–23052, access key `REDACTED_KEY`. Both the id and the
key were read out of the title's own executable rather than guessed: its
`nxInternetStartup` passes `0x251BB200` in `w2` beside the literal key at
`main.nso 0x227dc4`, in the call that logs "nxInternetStartup: Performing NGS
login...". Neither value appears in Kinnay's Switch game-server list.

DST is a **two-stack title** — the first one here. Klei's own HTTPS backend
(`platforms/switch/games/klei`) carries the account and the server browser; NEX carries the
session and NAT traversal. Hosting runs Klei login, TokenPurpose, NGS login,
start NAT session, then a RakNet UDP server, and when any of it is missing the
player sees the same "Server failed to start".

NEX 4.6.7 with Pia 5.45.0, so the default 5.19 station shape applies. It links
MatchmakeExtension, NATTraversal, SecureConnection, Ranking, Ranking2,
MatchmakeReferee, DataStore and Utility; which it calls is the first boot's
NotImplemented log. Not console-verified.

## 2026-09-26 — v0.3.16: CI, one container per title, and auto-update

No server code change; `v0.3.15`'s `GetInt` fix is still the newest behaviour.

- **`release.yml`, at last.** switch-nex was the only OpenPak repo with no
  workflow — nothing matching `.github/**` in its whole history — so every image
  through v0.3.15 was cross-compiled and `podman build`-ed by hand. A `v*.*.*`
  tag now builds and publishes `:X.Y.Z`, `:X.Y` and `:latest` for both arches on
  the self-hosted runner, from a `Dockerfile` that compiles from source in a
  cross-compiled build stage (no QEMU). `Dockerfile.deploy` stays for the
  by-hand path.
- **One container per title.** 21 quadlets running the same image with
  `-only <title>`, as the Wii U/3DS lineage has always done. A panic, a hang or
  a deploy now touches one title instead of 21. Generated by
  `deploy/make-quadlets.sh` from the registry in `main.go`, so a title is named
  in one place and no hand-written file can forget the per-title recall volume —
  one shared `recall.json` across 21 titles is how two of them could hand each
  other a PID.
- **`AutoUpdate=registry` on `:latest`**, now that a restart costs one title
  rather than all of them. Watch the trap this walked into first: the registry's
  `:latest` was still v0.3.14 while production ran v0.3.15, because hand-built
  releases had only pushed version tags. Enabling auto-update against it would
  have reverted the Kirby fix within five minutes.
- Two things the split needed, both easy to miss: `VOICE_GATHERING_URLS` must
  list all 21 healthz ports (the lookup answers for a *process*, which used to
  mean every title), and the INPUT chain must admit `10.89.2.0/24` to the title
  ports. The latter had never existed — only MK8D's 22152 was ever opened, so
  the status page had been reporting every other Switch title down.

## 2026-09-26 — v0.3.15: GetSessionURLs stops burning its 2.5s wait (Kirby regression)

- **`StationURL.GetInt` never read a parsed station.** `Parse` puts every field
  in `Params` as a string; only `SetInt` fills `IntVals`, and `GetInt` (added
  with the wait on 2026-09-20) read `IntVals` alone — so it returned 0
  for RVCID, CID and port on every station that came off the wire.
  `hasValidReplaceURL` therefore never fired, and
  `stationURLListWithHostWait` slept the whole 2500 ms on **every** join before
  returning the same stations it already had. It now reads the string side too,
  the way `Get` does.
- **Kirby's Dream Buffet is what this broke.** Its host opens its room for only
  ~13 s after the search and then closes it to fill CPUs, so the joiner has to
  finish its mesh inside that window. Journal 2026-09-26 19:06: the joiner
  auto-joined at +8 s, spent 2.5 s of dead wait in `0x15/0x29`, punched
  successfully at +13 s — the same second the host sent CloseParticipation —
  and sent `EndParticipation` one second later. The same pair on 2026-09-19
  (before the wait existed) went join → probe → punch in 2 s and played for
  7 minutes. Every other NEX title paid the 2.5 s too; Kirby is just the one
  with no slack to pay it from.

## Unreleased — risk-of-rain-2 pairs and meshes; the game crashes on its own null

No code change. `v0.3.14` was measured on a console 2026-09-26 04:21 UTC (Ryujinx hosting as
<user-a>, a real Switch joining as <user-b>) and **every server-side gate passed**:

- `FindByParticipant` worked — the friend lookup found the host and `matchmake: joined gid=454173
  pid=12297829382472990722 count=1` at 04:21:33, where before the fix both sides got an empty list.
- The recap landed: a `3001` per participant to both PIDs.
- NAT: both `moderate` (mapping=1 filtering=2), probes relayed in both directions, and
  **`nat: punch to cid=1 ok (rtt=48ms detail=0)`** at 04:21:38.
- **The Pia mesh formed and carried game data both ways.** Ryujinx's own BSD log shows 186
  packets sent to the Switch's LAN address (144×80B, 20×336B, one 1008B) and 174 successful
  `RecvFrom` in the same window. This is further than either other Risk of Rain title has gone:
  RoR2 links the whole Pia 5.45 stack (PiaSession/Sync/Clone/Reckoning/Transport/Local), so it
  needs a *sustained* mesh, not just a successful probe.
- Zero `NotImplemented` across the run. The host's last call is `0x6D.0x01` CloseParticipation
  at 04:22:00 — the normal "we are starting" — and the joiner's is `0x6D.0x29`
  FindMatchmakeSessionByGatheringIDDetail at 04:21:39, answered with the full 437-byte session.

**What fails is past our edge, and the order matters.** The Switch gave up at 04:22:12 showing
"the host player has ended the game" — 34 s after the punch, 12 s after the host closed
participation — and the host crashed **33 s later**, at 04:22:45. So the joiner left first and
the host's crash follows it rather than causing it.

The crash is the game's own null dereference, not an emulator fault: Ryujinx logged
`Invalid memory access at virtual address 0x0000000000000000` with a guest stack trace entirely
inside `SwitchPlayer.nss` (PC `0x1cfeea0`, LR `0x182a84c`, 20 frames down to `nnMain`), then
aborted — SIGABRT, coredump truncated but not needed. Same class as `risk-of-rain`'s v0.3.7 host
crash: a method called on an object that was never built.

**Next experiment, one variable: let the Switch host and Ryujinx join.** That separates "Ryujinx
cannot host RoR2 gameplay" from "the pairing is wrong", and it is free. Also unknown because we
have no log for it: why the Switch decided the host was gone while the host was demonstrably
still sending it packets. Both clients share one public address (37.228.205.45, Switch
10.87.0.10, Ryujinx 10.87.0.2) — the hairpinning variable the playbook names for MK8D — though
risk-of-rain-returns plays in exactly this topology, so same-NAT is not on its own an
explanation.

## 2026-09-25 — v0.3.14: risk-of-rain-2 finds your friend's game

- **`risk-of-rain-2` gets `FindByParticipant`.** Console-measured (a real Switch as <user-b>,
  Ryujinx as <user-a>, both directions): the title hosts correctly — login, register, create, NAT
  and its own `OpenParticipation` all succeed — but "join your friend's game" found nothing. The
  friend lookup is MatchmakeExtension `0x33` (`FindMatchmakeSessionByParticipant`) and both
  clients send their friends' real PIDs in it; with the flag off we answered an empty list to
  both, so neither ever received a gathering id. First title in this server to need `0x33`.
- **The access key `REDACTED_KEY` is CORRECT** — this run settles it. CONNECT carried a valid Lite
  signature on both clients (`prudplite: CONNECT bad signature` never appeared, and the secure
  stage reached `calls=12`), so the metadata string-literal guess was right after all even
  though the game server id found the same way was not.
- **Quickplay opening two rooms is a race, not a server fault — measured, and deliberately not
  "fixed".** This title creates its session closed and opens it itself ~2 s later, after the NAT
  check and station update: `0x6D.0x02 OpenParticipation` arrived at 21:40:26 for a gathering
  created at 21:40:24. `autoMatchmake` only considers `Match.open()`, so two players pressing
  quickplay inside that window each create their own room — precisely the log
  (451906 at :24, 451907 at :26, neither open yet). `ForceOpenParticipation` would paper over it
  and Kirby's Dream Buffet measured the price: a joiner gets in before the host's station update
  and probes a `port=1` placeholder (2618-0502). Staggering the two searches is the test.
- Carries the unreleased `-dump` fix, so `JoinRecapParticipate`, `FinalizeParams` and
  `MatchModeAttribute` finally print. `risk-of-rain-2` now reads
  `behaviour: FindByParticipant, FinalizeCreateSession, JoinEchoSession, JoinRecapParticipate`.
- **Tagged, unlike v0.3.11-v0.3.13.** Those three shipped images with no git tag; this one has
  one.

## Unreleased — shipped in v0.3.14 above

- **`risk-of-rain-2`'s game server id was wrong, and it cost a boot: 2855FF00, not 23C34600.**
  Console-measured 2026-09-25 on a real Switch *and* on Ryujinx, both failing identically with
  **2306-0502**: the title resolves `g2855ff00-lp1.s.n.srv.nintendo.net` and nothing else. With
  no Traefik router for that name the console's TLS landed on the catch-all, got an HTTP answer
  where NEX expected a carriage, and gave up without ever spending its ticket — the same
  signature Minecraft showed with 2306-0502 on 2026-09-18. `switch-nexd` logged nothing at all
  for the title, which is the tell: a routing failure, not a protocol one. Router repointed, no
  restart needed (Traefik watches the file), backup
  `dynamic.before-ror2-gsid-fix-20260925.yml`. **Fixed in config only — the code change here is
  comments.**
- **`gsid.py` could not have found it, and this is the lesson for the next Unity title.**
  `2855FF00` is absent from `main.bin` entirely: not a little-endian word, not ASCII, not a
  movz/movk pair at any distance up to 24 instructions — and not in `global-metadata.dat`
  either. Every candidate the scan *did* offer (`23C34600`, `2E040301`, `20104000`, `2E090300`)
  was wrong. Picking `23C34600` on shape ("ends in 00, sits in the right era") was reasoning
  over a candidate set that never contained the answer, which no amount of care about the
  shortlist would have caught. **For a Unity IL2CPP title, boot it and read the DNS line before
  scanning anything** — that is one run, and it is decisive.
- **The access key `REDACTED_KEY` is now doubtful and should be treated as unconfirmed.** It was
  picked as "the only 8-char hex-shaped literal in global-metadata.dat", but it sits in a long
  alphabetical run of 32-char Unity asset GUIDs, so hex-shapedness does not separate an access
  key from an asset id in this game — and the game server id, reached by the same style of
  argument, did not survive contact. It is left in place for exactly one test because a wrong
  key announces itself: `prudplite: CONNECT bad signature got=… want=…`. If that appears, empty
  the key (how `risk-of-rain-returns` runs, and it plays), and recover the real one offline from
  the logged signature — HMAC-MD5(md5(key), md5(key) || connSig) over 32 bytes.
- **`risk-of-rain-2` is missing from the status page's checks.** Gatus on Draughts probes
  `streets-of-rage-4`, `risk-of-rain` and `risk-of-rain-returns` every minute from
  145.241.228.207 and has never probed 23041. Not this repo's file, but nobody would have
  noticed the title was unroutable from the monitoring either.

- **`-dump` was hiding a third of each title's behaviour.** Its list covered
  `FinalizeCreateSession` and `JoinEchoSession` but not `JoinRecapParticipate`, `FinalizeParams`
  or `MatchModeAttribute`, so a title with all three of the session-lifecycle flags printed
  exactly the same two as a title with two of them. `risk-of-rain` has printed
  `behaviour: FinalizeCreateSession, JoinEchoSession` all evening while demonstrably recapping,
  and `risk-of-rain-2` on the deployed v0.3.13 prints it too. Found by `openpak-56` while
  verifying v0.3.13. The three missing flags are now in the list.
- This matters beyond tidiness: "`behaviour: none` on a matchmaking title is a defect" is the
  rule that predicted the `streets-of-rage-4` and `risk-of-rain-2` fixes, and `-dump` is how it
  gets checked. It was only ever able to confirm two thirds of the cure. Until a build carries
  this, the runtime check for the recap is the join pushing a `3001` per participant rather
  than one `AddedToGathering`.
- Diagnostic only, no behaviour change. **Not built or deployed** — the box is mid-console-test
  and a diagnostic does not earn a restart. Rides the next build.

## 2026-09-25 — v0.3.13: risk-of-rain-2 gets the three flags after all

Shared release: `openpak-56` folded this in with its own `streets-of-rage-4` recap (c9d0e0c,
tagged v0.3.12 and pushed but never deployed) so one restart covered both; that session writes
its own bullets. v0.3.11 was skipped — I reserved it, then stayed off the build.

- **`risk-of-rain-2` gets `FinalizeCreateSession`, `JoinEchoSession` and `JoinRecapParticipate`**
  (commit b6673db, written by `openpak-56` at this title's request). Predicted, not measured: the
  trio went 4-for-4 across the matchmaking titles touched on 2026-09-25 — Clubhouse Games before
  them, then `risk-of-rain`, `risk-of-rain-returns` and `streets-of-rage-4`, each arriving at it
  from a different symptom. Shipping the title without them in v0.3.10 was the wrong call and
  reversing it cost one restart.
- `FinalizeParams` stays off. It is the one member of the family that has actually hurt a title
  (ACNH, 2306-0116, foreign keys in a strict parse), and nothing about this title has been
  measured yet.
- **Still not console-verified**, and the two static findings still stand unconfirmed: game
  server `23C34600` and access key `REDACTED_KEY`. The first boot settles both for free — a wrong id
  shows as the console resolving some other `g<hex>-lp1` host, a wrong key as a CONNECT
  signature that does not verify, and the fix for that is to empty the key, which is how Returns
  runs and plays.
- **No git tag exists for v0.3.11, v0.3.12 or v0.3.13** — origin carries tags only up to
  `v0.3.10`. The deployed image is therefore not reproducible from a tag, and CI (which builds
  on `v*.*.*` tags only) never saw these three. Worth tagging `v0.3.13` at b6673db retroactively
  so the running image has a name in git.

## 2026-09-25 — v0.3.10: Risk of Rain 2

Shared release: `openpak-56`'s `streets-of-rage-4` flags (commit 47db0d1) are in the same
unreleased build and that session writes its own bullets here.

- **New title `risk-of-rain-2`** (010076D00E4BA000, update v1.4.1, NEX 4.6.7 + Pia 5.45.0) on
  port block 23040 (auth 23040, secure 23041, healthz 23042). 23040 rather than 23010 so the
  block collides with nothing in ports.md's development table — 23000/23001 already sit on two
  Postgres reservations and a third strikethrough was avoidable.
- **The access key is a C# literal, not an ARM64 immediate.** `keys.py` finds no 8-char
  immediate in `main.bin` and the key is not a string there either, the same dead end Returns
  hit. It is in the Unity metadata: `REDACTED_KEY` is the only hex-shaped 8-char string literal in
  all 29 230 literals of `Data/Managed/Metadata/global-metadata.dat`, which is where the
  managed side keeps the `accessKey` it hands the SDK. Returns has no metadata to read
  (GameMaker), so the same search there had nowhere to go.
- **Game server `23C34600`, chosen from `gsid.py`'s candidates on shape.** It is the only value
  in the Switch range the binary builds as a movz/movk pair that also ends in `00`, as every
  allocated Switch id does; the higher-frequency candidates (`2EDBE6FE`, `24924925`,
  `2AAAAAAB`) are division magic and hash constants. Not console-measured — the first boot's
  DNS log settles it, and a wrong guess shows as the console resolving some other `g<hex>-lp1`
  host.
- Registers matchmaking, Ranking, Ranking2 and an empty-list DataStore, from the SDK banners
  the binary carries (`NEX_MM`, `NEX_RK`, `NEX_R2`, `NEX_DS`, `NEX_UT`, `NEX_SS`, `NEX_CO`).
  **No `MatchmakeReferee`** — there is no `NEX_MR` banner, which is where this title differs
  from both Risk of Rain and Returns.
- **No session-lifecycle flags.** `JoinEchoSession`, `JoinRecapParticipate` and
  `FinalizeCreateSession` were each a response to a named console symptom in the other two
  titles; setting them here pre-emptively would change what the first boot's failure means.
  **Reversed the same evening in v0.3.13 — the argument was wrong.** This boot's job is
  confirming the game server id and the access key, and both are settled at DNS and handshake
  time, nowhere near matchmaking; the flags could not have blurred it.
  Pia 5.45 is well past 5.19, so the default public station shape applies (not `LegacyPia`).
- No new flags or environment variables. Not console-verified.

## 2026-09-25 — v0.3.9: session fixes for both Risk of Rain titles

Shared release: `openpak-56` took this number for `risk-of-rain: JoinEchoSession` in the same
build. Both titles' bullets belong here.

- **`risk-of-rain-returns` gets `FinalizeCreateSession`.** The v0.3.7 recap worked — the joiner
  now receives a `3001` per participant instead of only `AddedToGathering` about itself — and it
  still timed out, with the join echo logging `count=0`. `ParticipationCount` is only ever set to
  1 (the host) inside `finalizeCreatedSession`, and `createSession` never generates the 32-byte
  `SessionKey`, so a title that leaves this off hands its joiner a session that reports nobody in
  it and carries no key. ACNH's provenance records Pia using that key to seed the P2P session
  *before* JOIN, which matches the measurement: the probe and its reply cross the LAN fine, three
  times, and nothing follows them.
- `FinalizeParams` stays false, so the normalisation returns before touching attributes or the
  param map — foreign keys and padded attributes are what broke ACNH with 2306-0116.
- Reached independently from the host side by `openpak-56` for `risk-of-rain` in v0.3.8: create is
  the same code for both titles, so two sessions converging on it from opposite ends of the
  session lifecycle is the better part of the evidence.
- No new flags or environment variables.
- **Console-verified playable 2026-09-25**, `ghcr.io/openpak/switch-nex:v0.3.9`. Ryujinx hosted
  `gid=450172` and a real Switch joined it: `matchmake: joined … count=1`, the recap delivered a
  `3001` per participant, and the session held — no joiner disconnect, where every previous
  attempt dropped 15-95 s after the join. Four fixes were needed end to end, v0.3.5 through
  v0.3.9: the title itself (gsid 45559E00, NEX not NPLN), `JoinEchoSession`,
  `JoinRecapParticipate` and `FinalizeCreateSession`. The access key is still unrecovered, so
  CONNECT signatures go unverified; nothing else about the title depends on it.

## 2026-09-25 — v0.3.7: Risk of Rain gets the legacy station shape (does NOT fix its crash)

- **`risk-of-rain` moves to `LegacyPia()`.** The title is bare NEX 4.5 with no Pia, and
  `Register` was writing its public station in the Pia 5.19 shape (`type=0x0B` plus `Pa=`),
  which its station parser predates. First user of `LegacyPia()`, unused since it was written.
  Correct on its own terms — the register line now reads `type=3` with no `Pa=`.
- **It does not fix the hosting crash, which is still open.** Console-measured on a real Switch
  and on Ryujinx alike, before and after this change: the gathering is created and NAT
  reported, then the game dies ~2 s later. Its own log reads `netgroup: OpenSocket` /
  `Open failed` with not one socket call behind it, and it then calls a method on the object
  `Open` never built (null `this`, PC `RiskOfRain_NX.nss:0x184838`, LR `0x16bc90`). A failure
  decided before any syscall is a parse or precondition on something already in hand; the
  station shape was the candidate and it was wrong. Next step is disassembling the title at
  those offsets — the remaining alternatives are guesses.
- Risk of Rain Returns is NEX 4.6 and keeps the 5.19 shape. It creates, browses and joins on
  the same daemon; it does **not** yet play — see its own bullet below. That contrast is what
  made the station shape look like the answer.
- **`risk-of-rain-returns` gets `JoinRecapParticipate`** (shipped in this same image, commit
  3b955d6). With the join answer fixed in v0.3.6, a quick lobby showed two players to the host
  and counted down while the joiner's screen stayed empty: the default pairing tells everyone
  already in the gathering about the joiner, and tells the joiner only about itself
  (`AddedToGathering`), so it never hears the host exists. The recap is the same cure
  `risk-of-rain` needed in v0.3.4. Measured working — the joiner now receives a `3001` per
  participant — and the title still times out afterwards, so it is not the last problem.
- **The Pia punch is not what is wrong with Risk of Rain Returns.** `tcpdump` on the LAN caught
  the probe and its reply crossing in both directions between the console and the emulator,
  three attempts, each succeeding and then going quiet (25-byte request, 27-byte reply). Host
  firewall, routing and NAT were all ruled out this way.
- No new flags or environment variables.

## 2026-09-25 — v0.3.6: Risk of Rain Returns joins

- **`risk-of-rain-returns` gets `JoinEchoSession`.** First two-client contact (Ryujinx
  hosting, Eden joining) got through login, register, create, NAT and browse: the host's
  lobby was listed on the joiner's screen, `browse code="" -> 1 session(s)`, and the join
  was accepted server-side (`matchmake: joined gid=443384`). The joiner then failed on
  screen with **2306-0116** and sat for 95 s before closing. That code is
  `Core::InvalidArgument` — a parse rejection, not a timeout — and JoinMatchmakeSession
  (`0x6D.0x27`) had answered a bare `Bool(true)`, one byte where the client reads a whole
  session. Same shift ACNH documents for the same code. The join family now echoes the
  session, with the pre-join participation count as Clubhouse Games measured.
- Not the recap: `risk-of-rain`'s cure (`JoinRecapParticipate`) addresses a joiner that
  joins cleanly and then never learns of the host. This joiner never got that far — it
  rejected the join answer itself. Left off until a run needs it.
- No new flags or environment variables.
- Deployed to quilted-waffle 2026-09-25 (`ghcr.io/openpak/switch-nex:v0.3.6`, quadlet previous
  saved as `.before-v0.3.6-20260925`). **Confirmed**: the join is accepted on screen,
  2306-0116 is gone and `matchmake: joined … count=0` shows the echo path ran. The game then
  reaches the NAT probe exchange and both peers exchange InitiateProbe.
- **Still not playable together, and not a server fault.** Both clients ran on one machine
  behind one NAT, both classified `moderate` (mapping=1 filtering=2). Each advertises its
  public pair plus a LAN path in `Ntrpa`/`Ntrpp`, and reaching the public pair from inside the
  same NAT needs router hairpinning. Same wall Mario Kart 8 Deluxe hit on 2026-09-20; see the
  comment in `protocols/nattraversal.go`. The relay itself is correct: the prober's own `self`
  station, with its real port, is what gets pushed — not the `port=1` placeholder the clients
  register before Pia binds its socket. Two separate networks, or a relayed P2P path through
  the existing coturn, is what would settle it.
- Emulator-side note: both emulators defaulted to the same host NIC, so both advertised
  `10.87.0.2` and probed themselves. Eden is now pinned to `enp5s0` (`10.87.0.3`).

## 2026-09-25 — v0.3.5: Risk of Rain Returns

- **New title `risk-of-rain-returns`** (0100D1801A0F4000, game server 45559E00) on port
  block 23000 (auth 23000, secure 23001, healthz 23002) — a new range, because
  22700–22899 filled up with `risk-of-rain` and every earlier NEX range was already full.
  ports.md now carries 23000–23499 for Switch NEX and leaves 23500–23999 unallocated.
- **The game server id is console-measured, not read out of a config file.** The title
  resolves `g45559e00-lp1.s.n.srv.nintendo.net` and nothing else, on three separate
  attempts in one Ryujinx run, and never asks for a `t-*-lp1` NPLN tenant. This corrects
  `research-switch-dump-stacks.md`, which had it as NPLN on the strength of the
  `switch_npln_*` symbols its GameMaker runner exports: the runner links both stacks in
  every build it produces, so the symbols prove nothing and the
  `SDK MW+Nintendo+NEX-4_6_7` banner was right.
- **Access key unknown, and empty on purpose.** Unlike `risk-of-rain` this title ships no
  `nx/config.csv` (its RomFS has none), the key is not in `game.win`, and no 8-hex string
  sits in `main`/`subsdk0`/`subsdk1`/`sdk` — it is built as an ARM64 immediate. Empty
  means CONNECT signatures go unverified, which costs nothing here: the server never signs
  its own CONNECT-Ack, so the client has nothing of ours to check. Recovering it later is a
  brute force over one logged handshake, since the signature is
  HMAC-MD5(md5(key), md5(key) || connSig) over 32 bytes.
- Registers matchmaking, Ranking, Ranking2, MatchmakeReferee and an empty-list DataStore —
  the same set the binary links. The game drives `switch_matchmaking_*` and
  `switch_leaderboard_{get_scores,post_score,post_common_data}`, and calls
  `session_open_participation`/`session_close_participation` itself, so participation is
  left alone rather than forced open. Not console-verified.
- No new flags or environment variables.

## 2026-09-25 — v0.3.4: Risk of Rain joins

- **`risk-of-rain` gets `JoinRecapParticipate`.** First console contact (Eden hosting,
  Ryujinx joining) got all the way through login, browse and join: the key `REDACTED_KEY` and
  game server `29C91300` read out of the game's own `nx/config.csv` are correct, and nothing
  answered NotImplemented. The joiner then sent MatchMakingExt EndParticipation two seconds
  after the join without ever asking for participant URLs — the ACNH shape: it heard only
  `AddedToGathering` (122000) about itself and never learned the host was there. The recap
  notification set is the measured cure.
- Measured protocol use, narrower than v0.3.3 assumed: MatchmakeExtension `0x34`/`0x27`,
  MatchMakingExt `0x32`, Secure and NAT traversal. Ranking, Ranking2, MatchmakeReferee and
  DataStore were never called. They stay registered — the binary links them, and a single
  matchmaking session is not the whole game.
- No new flags or environment variables.
- Deployed to quilted-waffle 2026-09-25: image `ghcr.io/openpak/switch-nex:v0.3.5` pushed and
  pinned in the quadlet (previous saved as `.before-v0.3.5-20260925`), Traefik SNI router
  `g45559e00-lp1.s.n.srv.nintendo.net` → `host.containers.internal:23000` (delta backup
  `dynamic.before-risk-of-rain-returns-20260925.yml`), INPUT ACCEPT for 23001/tcp inserted
  before the REJECT and persisted to `/etc/iptables/rules.v4`, OCI ingress opened for
  23000–23999/tcp. Verified: `[risk-of-rain-returns] serving auth :23000 secure :23001
  healthz :23002`, all three bound, in-container binary sha256 `a1d6b913…` equal to the
  released `switch-nexd-arm64`, and both stages serve the OpenPak leaf from outside the host
  (23001 direct, 443 via SNI). Not console-verified.

## 2026-09-25 — v0.3.3: Risk of Rain

- **New title `risk-of-rain`** (0100AAA00ACBE800, game server 29C91300, nnSdk 4.5.0, no Pia)
  on port block 22890 (auth 22890, secure 22891, healthz 22892). Game server id and access
  key `REDACTED_KEY` come from the game's own RomFS config (`nx/config.csv`), not from the
  binary's defaults — those are the NEX sample demo's 0x27851C01 / `12345678`, which would
  have been wrong. Registers matchmaking, Ranking, Ranking2, MatchmakeReferee and an
  empty-list DataStore, matching the protocols the binary links. Not console-verified yet.
- No new flags or environment variables.

## 2026-09-24 — v0.3.2: Streets of Rage 4

- **New title `streets-of-rage-4`** (0100EC9010258000, game server 27C90000, NEX 4.6.3,
  Pia 5.26.2) on port block 22880 (auth 22880, secure 22881, healthz 22882). Access key
  read from our v0 dump. Matchmaking only: the binary links NAT traversal and the
  notification protocols and nothing else. Not console-verified yet — the game reached
  the auth host and got a 404 from the catch-all before this.
- No new flags or environment variables.

## 2026-09-23 — v0.3.1: voice-chat gathering lookup

- **`GET /internal/voice/gathering?account_id=<core id>`** on every title's healthz port
  (`X-Internal-Key` = `NX_INTERNAL_KEY`): the gathering that account is playing in on any
  title this process serves, and its participants with their OpenPak accounts. The website's
  voice chat (phone app) uses it to put a gathering's players in one voice room. 404 when the
  account is in no gathering.
- A proven login now remembers the core `account_id` nx-baas already returns with the
  identity. Unproven (name-fallback) logins have no account and show with an empty one.
- `protocols.Env.GatheringOf(pid)`: the newest gathering a PID participates in, copied
  under the title lock.
- No new flags, ports or environment variables.

## 2026-09-23 — v0.3.0: bans

- **A banned account is locked out** (website/docs/ban-lookup.md). nx-baas answers
  `/internal/switch/identity` with 403 `account_banned`/`account_deleted` for it; the login is
  refused with `RendezVous::AccountDisabled` (0x00030067), the NEX result for a disabled
  account, whether or not `-require-identity` is set (the name fallback would otherwise let
  a banned player straight back in).
- **Live sessions end within a minute.** Every 30 s the secure endpoint re-asks nx-baas (by
  the nx-baas pid recorded at login) about each connected player and drops the connection of
  one now banned. nx-baas caches an active answer for at most 30 s. An nx-baas outage keeps
  sessions. New `prudplite.Endpoint.Connections` and `Connection.Drop`.
- No new flags or environment variables.

## 2026-09-22 — v0.2.41: Switch principal ids are the NSA id; friend visits

- **A proven login's PID is its network service account id** (the hex
  `baas_user_id` as a number), not nx-baas's minted pid. The game logs in
  with that number as its username, its web API names the user by it, and
  friends-only islands compare the host's PID against the visitor's friend
  NSA ids: with a minted pid a friend never matched (console could not see
  <user-a>'s friends-only island, 2026-09-22). The friend list nx-baas
  returns with the identity is kept per login.
- **Friend notification data (0x6D/0x09, 0x0A, 0x0D) implemented** the
  measured way: a host's published data goes to its online friends as
  type*1000 at once, and a friend asking gets the open gates (Param2 != 0)
  back, each pushed again at type*1000 after the answer. This is the "visit
  a friend" menu; it was an empty list.
- Gathering ids seed from the clock so ACNH's Dodo Codes (derived from the
  id) stop repeating after every deploy.

## 2026-09-22 — v0.2.40: ACNH visitors get the join recap

- **`JoinRecapParticipate` for ACNH.** On an explicit join the measured server
  pushes Participate (3001) about the joiner to every participant, joiner
  included, then one Participate per pre-existing participant to the joiner.
  We sent 3001 to the others and 122000 to the joiner; ACNH's visitor waited
  ten seconds for the recap, sent EndParticipation and showed "A
  communication error has occurred" (Ryujinx visiting the console's NMT18).
  Auto-match titles keep their measured pair.
- Dodo-code visits now reach the join (v0.2.37–v0.2.39). Friends-only
  islands are still invisible to a friend: the console does not see the
  host PID as a friend. Open.

## 2026-09-22 — v0.2.38: ACNH islands carry @SR/@GIR again

- **`FinalizeParams` back on for ACNH.** With the 0x34 answer parsed and
  code-matched (v0.2.37), the visitor still refused the island ("no island
  I can take you to right now"). The measured server stamps `@SR`/`@GIR` and pads
  attributes on every ACNH island and its visits work; v0.2.36 had removed
  them blaming a 2306-0116 that was in fact the ResultRange prefix.

## 2026-09-22 — v0.2.37: ACNH Dodo codes work

- **UpdateMatchmakeSessionPart (0x6D/0x2C) reads the whole param.** The
  wire body carries every field of UpdateMatchmakeSessionParam and the
  modification flags only say which to apply; reading just the flagged
  fields took the attribute count as the open flag and the zeroed
  attributes as the codeword, so every Dodo Code was stored as six NULs and
  the island stayed closed. Console-measured (host flags 0x4002, 93B).
- **BrowseMatchmakeSessionNoHolderNoResultRange (0x6D/0x34) answers a raw
  session list filtered by codeword.** The visitor's Dodo-code lookup
  carries the code in the criteria and expects `u32 count + bodies` — no
  ResultRange, no holder. The ResultRange prefix was the 2306-0116 on
  "locate island by code". The session key stays in the answer: the code
  is the pass.
- nx-baas v0.12.54 (same session): Orville's "Passport violates the Code
  of Conduct" refusal was a verdict the game remembered from an earlier
  failed passport upload, cleared by a changed passport being re-uploaded.
  `profile_status` values do not gate it either way.

## 2026-09-21 — v0.2.36: ACNH sessions carry no foreign keys

- **Param-map normalisation is per-title (`FinalizeParams`).** The shared
  create-time finalise stamped Clubhouse-measured `@SR`/`@GIR` and padded
  attributes to 6 on every title that opts into it. ACNH's binary knows
  `@SR` and has never heard of `@GIR`: the foreign key broke its parse of
  Dodo-code browse results (2306-0116, KYRWJ visit). Golf, MK8D, Kirby and
  Clubhouse keep the measured behaviour unchanged; ACNH (and everyone else)
  now keeps exactly the parameters its client sent, plus key/count/time.

## 2026-09-21 — v0.2.35: ACNH identity + joinable islands

- **A numeric login username is used verbatim as the NEX PID.** ACNH logs
  in with its numeric account id (`"12297829382472990721"`), and hashing it
  minted a second, unrelated identity: `FindMatchmakeSessionByParticipant`
  looked for the number the game knows and found only the hash, so every
  island visit answered empty ("no island to visit"). Opaque names keep the
  stable hash; `0`/empty never become PID 0.
- **ACNH sessions are created joinable and joins echo the session.**
  `FinalizeCreateSession` (host counted, 32-byte key, timestamps) plus
  `JoinEchoSession`: the Dodo-code browse result for NMT18 carried a keyless
  session the visitor could not start P2P with. Same treatment MK8D,
  Clubhouse Games and Kirby already get.

## 2026-09-21 — v0.2.34: Golf explicit joins echo the session

- **Golf-only `JoinEchoSession`** (same flag MK8D and Clubhouse carry).
  Ranked joins go through auto-match, which already echoes the full session
  — this changes nothing there. It covers explicit joins (friend/private
  rooms) only. No mesh effect expected; the mesh join is now a client-side
  question (tap evidence: transport up both ways, join payloads
  retransmitted unanswered ~3.5 min, Pia error 2219-0021 both directions).

## 2026-09-21 — v0.2.33: match Golf rooms on the primary option

- **Golf-only `MatchModeAttribute`:** auto-match rooms compare the search
  criteria's GameMode plus the FIRST attribute string only. The later
  attributes are per-player settings (console-measured: constant per player
  across every mode and round) that never agree between two players, so
  matching them — v0.2.32 following the measured server's exact-match rule —
  stranded every pair in private rooms. The criteria decoding itself
  (AutoMatchmakeParam tail) stays, verified against a captured console body.
- Other titles are untouched: without the flag, matching is password + NAT
  as before.

## 2026-09-21 — v0.2.32: auto-match follows the search criteria

- **Rooms are matched against the search criteria, as the measured server matches
  them.** `AutoMatchmakeWithParam` carries an `AutoMatchmakeParam` past the
  source session: a block-list, option, join message, and the search-criteria
  list. Each criterion names a GameMode and attribute strings; a room
  qualifies when the GameMode agrees and every non-empty attribute string
  equals the room's attribute at the same index (or falls in its min,max
  range). Attribute index 1 is reserved for the selection method and never
  filters. No criteria (the pre-param path) matches everything, and an
  unreadable criteria block fails open to the same.
- **This is the real Speed/Standard split.** The criteria carry the mode and
  settings as strings (console-measured: `["3","","259",""…""]` vs
  `["1","","320",""…""]`, GameMode `"2"`); the source sessions alone do not
  tell the queues apart, which is what sank v0.2.29.

## 2026-09-21 — v0.2.31: log raw auto-match searches

- **Diagnostic:** confirmed on console that Golf's Speed and Standard ranked
  searches are identical in every parsed field (GameMode 2, same attributes,
  same params, empty appBuf/description) — the v0.2.29 attribute theory is
  dead. Each auto-match search now also logs its raw bytes (capped) so the
  marker can be found by offline diff, if the server ever sees it.

## 2026-09-21 — v0.2.30: revert mode-split matching, log session templates

- **Reverted:** v0.2.29 matched auto-match rooms on GameMode plus the full
  attribute list. The attributes vary per search even inside one mode, so
  same-mode lobbies stopped meeting entirely — both Golf ranked queues sat
  alone. Matching is back to v0.2.28 behaviour (password + NAT) while the
  real mode marker is found.
- **Added:** every auto-match search now logs its full session template
  (`matchmake: template …` — gameMode, attributes, application buffer,
  matchmake-param map, description). That line is what will name the field
  that distinguishes Speed from Standard.

## 2026-09-21 — v0.2.29: Golf's match points upload is acknowledged

- **Ranking `UploadScore` (0x70.0x01) answers bool true.** Mario Golf posts its
  match points the moment a ranked match ends (console-measured 2026-09-21:
  `EndParticipation`, then 0x70/0x01, category 26, score 1037). It got
  `NotImplemented`, hung up with 2306-0103, and the game reported the points
  as lost. Scores are acknowledged, not stored — same stance as DataStore.

## 2026-09-21 — v0.2.28: ACNH gets its secure station scheme

- **Animal Crossing: New Horizons serves `prudps`, not `prudp`.** Its entry
  carried no scheme override, so the default went out in every login station
  URL. The title builds its secure station with the secure scheme, and on
  `prudp` its CONNECT arrives empty and dies when Pia needs the session
  (platforms/switch/games/switch-nex provenance). Untested live — no ACNH
  client has completed a login yet — but the wrong scheme fails closed on
  first contact, so it ships before the title's first session, not after.

## 2026-09-20 — v0.2.27: Golf gets the Pia shape the measured server gives it

- **Mario Golf: Super Rush moves to the Pia 5.19+ station shape.** The
  measured server's Golf profile defaults to the MODERN shape — its own
  `GOLF_LEGACY_PIA` is `0`, and the legacy type=0x03 is the opt-in. We had the
  two the wrong way round: Golf's public station went back `type=3` with no
  `Pa`, and Pa is what a Pia 5.19+ title punches toward. Its era-guess is now
  measured — Ryujinx reports Golf linking **Pia 5.33.0**, well past the 5.19
  cutover, and a working title on this server (Kirby) already gets
  `type=11;Pa=`.

## 2026-09-20 — v0.2.26: Golf's lobby is normalised like every other

- **`FinalizeCreateSession` on for Mario Golf: Super Rush.** The measured server
  normalises every session it creates, for every title; we had it behind a
  per-title flag set only for Clubhouse Games and MK8D. Golf's lobby went back
  keyless, unstamped, and counting one participant while two stood in it. Both
  sides hole-punched through to each other and neither ever started; each gave
  up after ~60 s and re-matchmade.
- **`@SR` and `@GIR` are stamped on a created session**, as the measured server does.
  Without them the param map goes back exactly as the client sent it.

## 2026-09-20 — v0.2.25: Mario Golf gets past its first call

- **Ranking `GetRanking` (0x70.0x09) is answered.** Golf's first call after
  CONNECT is a board read (mode 1, category 1280, a window of one around
  itself). It got `NotImplemented`, took it as fatal and hung up one second
  in — on the console, "could not connect to the server". The answer is a
  RankingResult structure: empty list, zero total, a sinceTime. The two
  by-list reads (0x0C, 0x0D) share the shape and are answered the same way.

## 2026-09-19 — v0.2.21: Kirby's host opens its own room again

- **`ForceOpenParticipation` off for Kirby** (added in v0.2.17). Kirby creates
  its room closed and opens it only after its NAT check and station update.
  Forced open, the joiner arrived first, got the host's pre-NAT station
  (`port=1;CID=0`), probed nothing reachable until the host's 10 s lobby
  closed, and failed with 2618-0502. Searches ~2 s apart now meet; searches
  in the same ~2 s still each host.

## 2026-09-19 — v0.2.20: auto-matchmake tells the joiner who it joined

- **Auto-join notifications follow the measured server.** The joiner is announced
  (Participate 3001, count in Param3) to every member, itself included, then
  gets one Participate per member already in the room. Before, only the
  existing members heard anything: Kirby's joiner sat at Pia's notification
  wait for 10 s and ended its participation — "a network error has occurred".

## 2026-09-19 — v0.2.19: Kirby sends its ticket

- **Kirby's secure station is `prudps`.** Decompiled: the client picks its
  transport from the scheme, and only the `prudps` one (SecureStream) puts
  `[ticket][check-data]` in CONNECT; on `prudp` it connects with an empty
  payload and the PID had to be guessed from the latest login — a console
  and Ryujinx logging in the same second were both handed <user-b>'s account.

## 2026-09-19 — v0.2.18: Kirby rooms carry a session key

- **Kirby's Dream Buffet takes the create-time normalisation**
  (`FinalizeCreateSession`): a 32-byte session key, the host counted as the
  first participant, a start time. With v0.2.17 Ryujinx auto-joined the
  console's room, then sat 10 s without asking for any station and left
  (EndParticipation) — the room it joined had nothing for Pia to join with.

## 2026-09-19 — v0.2.17: Kirby's random match, password rooms kept private

- **Kirby's Dream Buffet opens its sessions at create** (`ForceOpenParticipation`).
  Its sessions arrive closed and open ~2 s later, so a console and Ryujinx
  searching a second apart each hosted a room (gid 2 and 3) instead of
  sharing one — the Mario Tennis Aces deadlock.
- **Auto-matchmake keeps password rooms private.** A searcher only lands in a
  room whose password equals its own: a random search never joins a password
  room, and a password search only finds its room. Before, any open room took
  any searcher.

## 2026-09-19 — v0.2.16: per-title /healthz

- **`GET /healthz` on every title's base+2**, the port ports.md always gave
  it and `-dump` already printed, but nothing listened on. Stdlib `net/http`,
   bound on all interfaces like the game ports. The body is the platforms/switch/games/switch-nex
  shape: `ok <title> auth=<base>/tls secure=<base+1>/tls`, 200 only once both
  of the title's listeners are serving. A title whose auth or secure port
  failed to bind still answers healthz — 503, `down <title> auth=… secure=…
  not listening: <which>` — rather than refusing the connection, so a probe
  tells "title broken" from "process gone".
- A title whose secure port fails to bind now releases its auth port too
  (it used to stay bound with nothing accepting on it).
- **Two data races fixed** (`go test -race` was failing on main): a push
  from another connection bumped a connection's send sequence outside its
  write lock, and a disconnect removed a player from gatherings while other
  handlers read them. Each title's secure-stage dispatch and disconnect
  handling now share one mutex.

## 2026-09-18 — v0.2.15: Super Mario 3D World + Bowser's Fury and Kirby's Dream Buffet

- **Two titles registered from our own dumps.** Game server IDs and access
  keys were read out of the games' code, confirmed by the key and ID being
  loaded side by side (the shape MK8D shows): 3D World `2B306A00` /
  `REDACTED_KEY` (NEX 4.6.4, matching the Measured server), Kirby
  `25374500` / `REDACTED_KEY` (NEX 4.6.6). Ports 22370 and 22380.
- **`ParticipateDelay`**: 3D World's Participate pushes are held back 100 ms,
  the measured server's measured policy, alongside full-session join answers.
- **`switch-nexd -dump`** prints every title's resolved configuration.
- Neither title is console-verified; their first boots' NotImplemented lines
  are the backlog.

## 2026-09-18 — Minecraft online: the hostname, the route, and the first login

- **The last unrouted title found its name by booting.** Minecraft's NEX
  game-server hostname was recorded nowhere — not our repos or captures, not Kinnay's Game
  Server List (Switch table ends at ACNH). OpenPak's earlier Ryujinx port resolves
  the whole `.nintendo.net` suffix to the box, so the moment the game booted,
  its own DNS line named it: `g28c77600-lp1.s.n.srv.nintendo.net`. A temporary
  `g2` regexp route was live for the first attempt; the specific
  `nex-minecraft` router replaced it the same hour.
- **First real Minecraft login against switch-nexd** (2026-09-18 04:45 UTC):
  auth over the websocket carriage, method 0x2, `login pid=1900000001
  nickname="<user-a>"` — the account name resolved through nx-baas — and the
  station URL handed out for 22311. The secure-stage close line carries
  `37.228.205.45`, a real client address: the host-networking cutover doing
  exactly what it was for.
- **Open:** the client spent ~29 s and 17 frames on the secure stage without
  ever sending CONNECT, then quit with 2306-0502 — the ticket was never
  spent. Next: the secure websocket handshake on 22311.

## 2026-09-17 — Host networking: the server sees real client addresses

- **The punch gate was deployment, not matchmaking.** Behind rootless podman's
  published-port forwarder every client arrived from the gateway
  (`10.89.2.253`), so every public station named the server's own bridge and
  no mesh could form. The cutover: the quadlet now runs `Network=host` with
  no `PublishPort=` at all — switch-nexd binds its fifteen secure ports
  directly in the host netns, and inbound traffic reaches INPUT with the
  console's real source address (no DNAT in the path).
- **Consequences handled.** Traefik's fourteen nex routers retargeted from
  `switch-nexd:<base>` to `host.containers.internal:<base>` (Traefik stays a
  rootless container; `127.0.0.1` inside it is itself). nx-baas's internal
  identity API — port 20070, baked into the image and never published — now
  rides `PublishPort=127.0.0.1:20070:20070`, and `NX_INTERNAL_URL` became
  `http://127.0.0.1:20070`. The INPUT multiport ACCEPT was missing **22151**
  (MK8D secure) all along; published-port DNAT had been masking it, and the
  cutover would have blackholed exactly that port. Fixed and persisted.
- **Verified without a console:** nexprobe login through the whole chain
  (`login UNPROVEN (id token not proven)` — nx-baas really consulted, over the
  new loopback path), all fifteen SNIs serving the OpenPak wildcard leaf,
  direct secure dial on 22151 answering TLS, `/state` still writable, fifteen
  serving lines, no errors. What only a console proves: a secure-stage log
  line carrying a real client IP, and two clients exchanging probes. Backups:
  `dynamic.before-hostnet-20260917.yml`, both quadlets `.before-hostnet-20260917`.
- The image is unchanged — still `v0.2.12`, and that is the point: the freeze
  was never in the binary.

## 2026-09-17 — The joiner gets the session and the host's stations

- **A room join told the joiner nothing.** The join family (0x6D.0x07/0x1E/0x27)
  answered a bare `bool` where the client parses a full MatchmakeSession: no
  session key, no pre-join count, nothing to build a P2P mesh from. The
  emulator hung up two seconds after joining a room — matchmaking answered
  success on every call and the join still failed. MK8D now joins Clubhouse on
  the echo rule: the join answers the full session.
- **GetSessionURLs (0x15.0x29) was a stub.** The joiner's next question after
  joining is "where is the host", and the stub answered an empty list —
  nowhere to probe. It now serves the host's registered stations, lan then
  public, to participants only (PermissionDenied otherwise, SessionVoid for a
  gathering that is gone).
- Found by comparing the failing join in the production log against the AGPL
  `nex-protocols-common-go` measured shapes (the harness agreed with the
  server, which is exactly the failure mode the harness cannot catch). A new
  harness test walks create → room code → resolve → join → station handover
  with two clients and insists the joiner can parse every answer.
- First client pass against the fix (2026-09-17 20:03 UTC): the console's
  flows are clean; the Ryujinx fork created a room, drew code `BHFBB`, then
  froze waiting for a mesh it cannot form — with v0.2.12 the matchmaking
  answers are right and the UDP punch is what fails. The stations the server
  hands out are the addresses it sees: behind rootless podman's forwarder
  every public station names the gateway (10.89.2.253), not the client, and
  the client-reported LANs were container-range addresses. The cutover that
  gets real client addresses to the server (host networking, Traefik retarget
  and all) is written up as the gate in `next-session.md`.

## 2026-09-17 — Websocket carriage

- MK8D on the Ryujinx fork opens its TLS stream with a websocket upgrade; the
  server read the `GET` as a malformed frame and hung up, which the game shows
  as **2306-0502**. `prudplite` now sniffs the first bytes of a connection:
  an upgrade is answered and that connection is served one frame per binary
  message, anything else stays bare. Found with a guest-side SSL plaintext
  trace; the server log had been silent because nothing reached CONNECT.
- The server now logs a connection dropped before its first frame, and each
  upgrade — the silence was the expensive part of this one.
- `nexprobe -ws` opens the way the game does.
- Secure-stage recall works behind the production NAT. Rootless podman's port
  forwarder and Traefik each rewrite the source, so the login arrived from one
  internal address and the ticketless secure CONNECT from another, and the
  by-IP recall refused it every 2 s until the game gave up. When the source is
  a private address the title's latest login (30 s window) pairs them instead.
  Known ceiling, marked in the code: simultaneous logins to one title can
  cross. The real fix is getting client addresses to the server.
- **MatchmakeSession was parsed and written with the wrong nesting.** An
  inherited structure travels as siblings — Gathering under its own header,
  then MatchmakeSession's header over only its own fields. The server nested
  Gathering inside MatchmakeSession, so every session a console sent misparsed
  and `AutoMatchmakeWithParam_Postpone` answered `Core::InvalidArgument`; MK8D
  showed "a communication error has occurred" on create and join. Reader and
  writer were wrong symmetrically, which is why the harness never noticed. The
  parser is now bounded by each header's length (fields a newer client appends
  are skipped) and structure versions are echoed as the client sent them. Found
  by the diagnostics below on their first run.
- **MatchmakeParam is a structure, not a bare map.** It carries its own 5-byte
  header; read without it the header became a map count of 1024 and
  `CreateMatchmakeSessionWithParam` (0x6D/0x26) answered InvalidArgument. This
  is the "5 unexplained bytes" of the previous entry, explained.
- A call that ends in an error or no answer now logs its **full** request, not
  just the head: that is what the fix gets written from.
- **The room-code answer is a structure.** 0x6D/0x44 (and Smash's 0x37)
  answered the bare pair `(String, DateTime)`; the wire wants it under a
  structure header. MK8D left its freshly created room 0.2 s after reading the
  bare answer. Codes are now 5 characters, the length the measured server
  issues (ours was an invented 6), and resolve accepts the code bare or inside
   a header. Shape and length are facts read from the prior measured server implementation's matchmaking
   handlers; the code here is our own. A numeric-code guess was tried first and
   reverted once the measured server implementation was read — read the measured server implementation first.
- ZNC (`api-lp1.znc.srv.nintendo.net/v1/NX/getToken`, the voice-chat path) is
  called by MK8D after create and gets 404 from nx-baas. The measured server
  does not serve it either, so it is presumed non-fatal; recorded, not fixed.
- **The creator hears its own join.** After a successful create MK8D sat for
  exactly 10 s — no call, no P2P socket — then unregistered the gathering and
  showed a communication error. A create now pushes the creator its own
  Participate (3001) event before the answer, as Pretendo's common matchmaking
  does, and MK8D's created session goes back finalised (occupied by its host,
  keyed, timestamped). Two changes in one step, both from the same measured server
  behaviour; which one MK8D was waiting for is not separated.
- **Connections were tabled by client address alone.** Two players behind one
  NAT — in production, *every* player, since the forwarder rewrites the source
  — shared one slot: the newer connection evicted the older, pushes to the
  evicted player went nowhere, and the first to close deleted the other's
  entry. Keyed by address and port now. Found by the new test for the push
  above, whose host and joiner both dial from 127.0.0.1.
- **Catch-all diagnostics, for every title.** Each connection now ends with one
  line saying how: who hung up (client closed / idle timeout / DISCONNECT /
  malformed frame / handler panic, with the stack), at which stage, on which
  carriage, after how many frames and calls, and what the last call was. Each
  RMC call on both stages logs its outcome — `ok`, `ERROR 0x…` or `NO ANSWER
  SENT` — with the heads of request and answer, and an answer that could not be
  delivered is logged instead of dropped. A handler panic no longer takes the
  process down. Read the `closed` line first, then the `rmc` lines above it.
- The leaf certificate carries `IP:145.241.199.19`: the game dials the secure
  stage by raw IP and verifies the name.

## 2026-09-16 — Clubhouse Games: 51 Worldwide Classics

- New title `clubhouse-games-51` (010047700D540000, game server 2035BB00) on
  port block 22870 (allocated from the ports.md pool), access key `REDACTED_KEY`.
   First title whose measured facts were taken straight from a prior measured server implementation
   — provenance in `docs/parity.md`.
- `protocols/`: new `DSClubhouse` DataStore mode (GetPersistenceInfos answers
  empty + NotFound per slot — the "nothing saved yet" signal the game's
  account setup needs; GetMeta NotFound; everything else a bare empty list),
  plus two Env knobs: `FinalizeCreateSession` (create-time normalisation:
  bound, host-counted, 32-byte key, start time, active state, padded
  attributes, `@SR`/`@GIR` params) and `JoinEchoSession` (joins answer the
  full session with the pre-join participation count). The title also rides
  the existing forced-open-participation fix.
- Tests: create normalisation + browsability, join echo (new joiner hears the
  pre-join count, store counts the join, rejoin does not double-count), and
  the three DataStore answers.
- Deployed to quilted-waffle 2026-09-16: image rebuilt from the shipped
  arm64 binary, quadlet publishes 22871, Traefik SNI route
  `g2035bb00-lp1.s.n.srv.nintendo.net` → `switch-nexd:22870` (delta backup
  `dynamic.before-clubhouse-20260916.yml`), nftables ACCEPT + rules.v4
  persisted for 22871. Verified: 15/15 listeners, edge SNI handshake serves
  the `*.s.n.srv.nintendo.net` leaf, secure port 22871 reachable externally.
- Firewall closure: the cutover had left every switch-nexd secure port
  except MK8D's blocked at the host REJECT (auth via 443/SNI worked, secure
  direct-dial did not). One multiport ACCEPT for
  22111,22131,22141,22161,22171,22181,22191,22301,22311,22321,22331,22341,22351
  now sits before the REJECT (rules.v4 persisted); all 15 secure ports
  verified externally serving the OpenPak leaf.

## 2026-09-16 — deployed to quilted-waffle (all titles)

- `openpak-switch-nexd.service` quadlet + `localhost/switch-nexd:latest`
  image; Traefik SNI re-pointed for 13 titles (MHGU restored to its nex-go
  container); nex-go Switch-title services stopped and disabled.
- Verified: 14/14 listeners, 13/13 SNI handshakes through the edge with the
  OpenPak-issued leaf cert.
- Known gap carried over: minecraft has no SNI router in dynamic.yml (its
  game-server hostname was never recorded) — auth via the edge is unreachable
  for it until the hostname is identified and a router added.

## 2026-09-15 — Server parity for every Switch-era NEX title

- `protocols/` new package: SecureConnection, Utility (+AcquireTagId /
  UpdateCurrentUser), NAT traversal, Notification, Messaging/MessageDelivery,
  the matchmaking trio (0x15/0x32/0x6D) over a real in-memory gathering store
  with a full NEX4 MatchmakeSession codec, Ranking (scores + common data),
  SMB35's Ranking2 + MatchmakeReferee (round store, raw param echo), and LM3's
  0x79 presence stub. Response behaviour matched to the measured
  answers per title — `docs/parity.md` is the comparison record.
- `cmd/switch-nexd` serves 14 titles (all Switch-era NEX except MHGU, whose
  UDP transport stays on nex-go), with per-title protocol sets, MPS detail-
  find sanitisation, the MTA open-participation fix, ACNH 0x2C codeword
  updates, SMB35's 17-entry settings table / 16-byte source key / retail
  secure PID, and auth-stage TicketGranting methods 0x02 and 0x06.
- `rmc` gained the Switch byte-stream types (structure headers, strings,
  buffers, variants, result codes).
- Tests: session byte round-trip + header-framing fidelity, create→find
  flows, sanitisation and session-key preservation, SessionVoid/RoundNotFound
  errors, referee lifecycle, RegisterEx shape, 0x79 stub, SMM2 GetUsers shape,
  SMB35 settings table.

## 2026-09-15 — initial import

## 2026-09-16 — server parity pass

Closed all 43 findings from `docs/gap-report.md`.

Login and connection setup:
- `ValidateAndRequestTicketWithParam` (0x0A/0x06) now answers its own structure
  instead of the LoginEx body with a header on it — no retval, and the secure
  endpoint as a plain URL string plus the server time. The old shape was
  rejected as an invalid argument by every NEX 4.4+ title.
- `Login` (0x0A/0x01) shares the LoginEx answer.
- The login special-station field renders as `prudp:/`, not the bare word.
- `SecureConnection::Register` (0x0B/0x01) answers the same three fields as
  RegisterEx, and both hand back the CLIENT's public station — derived from the
  stations it reported, stamped with its PID and connection id — rather than our
  own secure address, which Pia cannot recognise as itself.
- Connection ids are per connection; they were all 1.
- `ReplaceURL` stores the re-reported station instead of discarding it.
- Public-station `type` and `Pa` follow each title's Pia version, and the
  station scheme is per title (`prudps` for MPS, Golf, ARMS, SMO).
- The IP-to-PID recall table survives a restart (`-recall-file`).

Wire fixes:
- `DataStore::NotFound` went out as 0x80069004; the measured value is
  0x80690004. The constant had two digits transposed.
- Ranking2 common data uses QBuffers for the Mii and binary blobs, and a
  zero-length string for an unnamed player.
- Ranking2 category settings write the reset month as a u16.
- `GetEstimateMyRank` is method 11, not 10.
- `GetCommonData` for an unknown player answers an empty structure, not an error.
- Referee `EndRoundWithoutReport` is method 5; method 4 is the partial report.
- Utility unique ids derive from the PID and answer a framed structure on
  methods 2 and 5.
- Integer settings and matchmake parameters are written in key order; Go's map
  iteration made both non-deterministic between calls.
- RMC protocol ids from 0x80 up escape to a u16.

New behaviour:
- Server-initiated pushes: participation, disconnect, ownership, host change,
  gathering teardown, referee round start, and the NAT `InitiateProbe` relay.
- `GetRelaySignatureKey` answers a well-formed "no relay offered".
- NAT properties are classified and incompatible peers are not seated together.
- Host migration on 0x15 (0x24/0x28/0x2A/0x2B/0x2C) and when an owner leaves.
- Room and arena codes (0x37/0x38/0x44/0x45) and tournaments (0x39/0x3F/0x42/0x43).
- `CustomGetSimplePlayingSession` (0x6D/0x3C) resolves a friend's gathering; it
  answered an empty list, which is why friend-joins failed.
- `FindMatchmakeSessionByParticipant` parses its structure header, and serves
  real results only for the title that uses it.
- Ranking 0x70 serves the measured server's method set, including common-data-by-PIDs.
- Mario Strikers' bring-up shape table on 0x6E/0x73/0x78/0x79/0x7A.
- DataStore stub shapes are per title.

Corrected `docs/parity.md`: the per-title table wrongly recorded eight
titles as having no Ranking, and SMB35's secure PID as a retail constant rather
than 2.
