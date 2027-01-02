# Super Mario Maker 2 course storage

`switch-super-mario-maker-2` stores uploaded courses durably when `SMM2_DATABASE_URL`
is set. Unset, it behaves as before (profiles in memory, empty Course World lists).

## Where things live

| What | Where |
| --- | --- |
| Makers (profile, Mii, maker code, prefs, multiplayer stats) | Postgres `smm2.users` (database `smm2`) |
| Courses (metadata, tags, auto-difficulty, stats, status, raw param) | `smm2.courses`, ids from `smm2.course_ids` (start 1000000) |
| Thumbnails and replays | `smm2.relations` (size per relation type), bytes in the bucket |
| Course fetches (pause-menu rating eligibility) | `smm2.fetches` (`(course, player)`); never counts as a play |
| Course comments (text, stamps, drawings) | `smm2.comments`; drawings in `comment/<id>` and `comment_rel/<id>` |
| Death markers | `smm2.deaths` (`x`, `y`, `is_subworld`) |
| Mii clothes unlocks | `smm2.clothes` |
| Maker follows | `smm2.follows` |
| Durable Endless runs & global high scores | `smm2.endless_runs`, `smm2.endless_highscores` |
| Active Multiplayer Versus / Co-op sessions | `smm2.battle_sessions` |
| Super Worlds & player progress | `smm2.world_maps`, `smm2.world_progress`; thumbnails in `world/<id>` |
| Event courses / Ninji Speedruns & ghost replays | `smm2.event_courses`, `smm2.event_results`; blobs in `event/<id>/*` |
| Notifications & in-game reports | `smm2.notifications`, `smm2.reports` |
| Level body (`.bcd`) | MinIO bucket `nex-smm2`, key `course/<dataId>.bcd` |
| Course thumbnail / replay | `relation/<dataId>/<type>` (1 one-screen, 2 entire, 3 report, 4–5 course assets) |
| Play / world-record replay | `replay/<dataId>/<type>/<objectId>` (types 6–13, player-uploaded before `PostPlayResult`) |

The schema is created on start. The console never talks to Postgres or MinIO through this
process: it POSTs the body to a presigned S3 form and GETs through presigned URLs, both signed
(SigV4, `internal/smm2store/s3.go`, checked against AWS's published examples) for
`SMM2_S3_PUBLIC_URL`, the host the console resolves.

## Methods

Numbers and structures are kinnay's NintendoClients `datastore_smm2` (MIT) and its wiki page.

| Method | Behaviour |
| --- | --- |
| 66 `PreparePostObjectCourse` | new pending course (cap 100 per maker), parses metadata/tags/clear-check time, answers `DataStoreReqPostInfo` |
| 67 `CompletePostObjectCourse`, 68 `CompletePostObjectsCourse`, 26 `CompletePostObject` | course becomes visible; body size read back from the bucket |
| 69 `UpdateCourseTag` | updates `tag1`/`tag2` when called by owner or when `tags_enabled` is true |
| 132 `PreparePostRelationObject`, 133 `CompletePostRelationObject` | S3 POST form for comment picture aux blobs (type 0), owner course assets (types 1–5), player play/WR replays (types 6–13), Super World thumbnails (type 15, plus legacy 20–29), and Ninji Speedrun ghosts (type 40) |
| 25 `PrepareGetObject` | presigned GET for a visible course body; records non-owner fetch in `smm2.fetches` for pause-menu voting |
| 4 `DeleteObject` | owner only; the course disappears from every list |
| 70 `GetCourses`, 71 `PointRanking`, 72 `Advanced`, 73 `Latest`, 74 `PostedBy`, 77/78 `BattleMode`, 82 `FolloweePostedBy`, 83 `TermsRanking` (Hot), 84 `PickUp` | full `CourseInfo` lists with signed thumbnail URLs, tags, weekly stats, clear-rate difficulty, and per-caller play/rating status; `Advanced` filters by difficulty, style, theme, tags, rejected regions, and sort mode |
| 75/76 Liked and played | caller-only lists of published courses, newest activity first |
| 80/81 First clear and best time | paginated published courses where the requested player holds the record |
| 61 `CanPostRatingAndComment` | grants rating permission on unvoted published courses by other makers and comment permission respecting the creator's `comments_enabled` flag |
| 88–95 Comments | text (`0x5B`), stamps (`0x5C`), hand-drawn pictures (`0x58` → `0x84` type `0` → `0x5A`), deletion (`0x5D`), paginated & in-course search (`0x5E`/`0x5F`) |
| 96–98 `PostPlayResult*` | records single-course and batch attempts/clears, auto-recalculates difficulty from clear rate, persists death coordinates (`smm2.deaths`), awards First Clear / World Record notifications and OpenPak Rewards events |
| 103 `GetDeathPositions` | returns up to 200 newest death markers (`DeathPositionInfo{u64, u16, u16, bool}`) |
| 104–107 `PostRatingInfo*` | records Like (`rating=1`, increments `stars`, emits `smm2_likes_received` reward & notification) or Boo (`rating=2`, private) in solo and multiplayer modes |
| 108–116 Endless Challenge | durable Postgres runs (`smm2.endless_runs`) with suspend/resume across sessions (`SuspendEndlessMode` 113 + 15-byte `GetEndlessModePlayInfo` 115 entries), persistent per-difficulty high scores (`smm2.endless_highscores`), global rank (`GetEndlessModeRank` 116), and `smm2_endless_clears` rewards |
| 79 `SearchCoursesEndlessMode` | up to 100 published courses matching difficulty, excluding the caller's uploads and courses already played in the active run |
| 117–122, 99–101, 148–150 Multiplayer Versus & Co-op | persistent Versus rating & rank (`D`–`S+`), win/loss/streak/kill tracking, `GetBattleModeRating` (`117`) returning `penaltyApplied=false` after completed matches and applying a one-time disconnect penalty only when an unfinished Versus session (`mode=0`) remains in `smm2.battle_sessions`, disconnect handling (`ForceEndBattleMode` 120), Co-op tracking (`StartMultiClear`/`EndMultiClear`/`PostPlayResultCoop`) isolated from Versus rating, and `smm2_versus_wins` / `smm2_coop_clears` rewards |
| 50–58, 123–124, 147, 167–168 Social & User Leaderboards | Maker Points (`50`), Endless (`51`), Versus (`52`), Course Played/Cleared/Liked players (`53`–`55`), Followees (`56`, `168`), Clears/First Clears/WRs (`57`), Weekly Maker Points (`58`), Official Makers (`147`), Friends (`167` via `nx-baas`), Follow/Unfollow (`123`/`124`) |
| 62–64, 143–146 Mii Clothes & Quests | full built-in Mii outfit catalog (`GetMiiClothes` 63, 4 categories × 100 slots) with durable `is_new` overrides (`UpdateMiiClothes` 62), `PostActivityQuest` 64, additional clothes lists (`143`/`144`) |
| 125–130 Notifications & Operating Info | binary-verified `NewNotification` (`125`), popup ack (`126`) vs per-tab read markers (`128`), `Item1` Course Info & `Item3` News feed (`127`), NG course notices (`129`), operating info (`130`) |
| 135–142 Reporting | `CanReportFrom*` (`135`–`138`) and durable `ReportFrom*` (`139`–`142`) stored in `smm2.reports` |
| 85–87, 102, 153–158, 169 Events / Ninji Speedruns | durable event courses (`smm2.event_courses`), clear submissions & ghost replays (`102`), stamp counts (`153`), live status (`154`), 20-bin histograms with medal thresholds (`156`), global & friend ghosts (`157`/`169`), and `smm2_ninji_clears` rewards |
| 159–166 Super Worlds | publish with owner-course verification (`159`), fetch/pickup/played lists (`160`–`162`), durable progress save/resume (`163`/`165`/`166`), deletion (`164`), `UserInfo.super_world_id` & `unique_super_world_clears`, and `smm2_super_worlds_published`/`cleared` rewards |
| 131 `GetUserOrCourse` | compact or grouped ID, visible course first, then registered maker |
| 47–49, 59–60, 65, 151–152 Profiles & Login | durable profiles with full live stats, maker points, badges, `comments_enabled`/`tags_enabled` sync (`49`), 100 upload slots (`60`), and login activity timestamps |

Course World formats the nine characters received in `CourseInfo` itself. On the web, course codes are `XXX-XXX-XXX`: a 36-bit data id plus an 8-bit checksum in base 30
(`SMM2CourseCode`). They are OpenPak's own and do not match Nintendo's.

Large secure responses for this title use ordered PRUDPLite DATA fragments of up to 1024 bytes. Each fragment has its own sequence number. The final fragment has ID zero. This also applies to the signed thumbnail URLs in course search results.

### Utility integer settings (`0x6E/0x07`, index `0`) & Endless Challenge

At login, SMM2 v3.0.3 calls `Utility::GetIntegerSettings(0)` and copies keys `0..37` into its runtime feature/tuning table (`protocols.SMM2IntegerSettings`, overridable via `SMM2_INTEGER_SETTINGS`). Returning only key `0` leaves Normal/Expert/Super Expert Endless, Multiplayer Versus/Co-op/Friends, and Super Worlds disabled ("This feature is not available yet"), sets the pre-match `State::cCheckRTT` cap (key `35`) to `0` ms, and sets `SearchWorldMapPickUp`'s requested count (key `36`) to `0`.

| Key(s) | Value | Meaning (verified in v3.0.3 `exefs/main`) |
| --- | --- | --- |
| `0..3` | `1, 1, 1, 1` | Enable Endless Challenge per difficulty (Easy, Normal, Expert, Super Expert; `> 0`) |
| `4`, `5`, `6` | `1, 1, 1` | Enable Multiplayer Versus (`4`), Local/Friends check (`5`), Multiplayer Co-op (`6`) |
| `9` | `25` / `40` / `60` | Matchmaking waiting-room countdown (seconds; scales by live online players `<= 4` / `5..12` / `> 12` unless overridden via `SMM2_INTEGER_SETTINGS` or disabled via `SWITCH_NEX_DYNAMIC_TIMERS=off`) |
| `10`, `11`, `12` | `300`, `3`, `5000` | In-match RTT lag-spike threshold (ms), max consecutive lag windows, RTT check window (ms) |
| `13..14`, `15..16` | `3, 1` / `3, 1` | Internet sync parameters for Versus/Friends and Co-op (matching local defaults) |
| `17..20` | `250, 180, 120, 60` | Connection quality bar RTT thresholds in ms (1..4 bars) |
| `22` | `10` | In-game multiplayer timer (seconds) |
| `33`, `34` | `60`, `50` | Course/user cache TTL (seconds), random course weight percentage (`0..100`) |
| `35` | `1000` | Pre-match `State::cCheckRTT` max allowed RTT (ms; `rtt >= key[35]` rejects) |
| `36`, `37` | `20`, `1` | `SearchWorldMapPickUp` requested count (`36`); Super Worlds enabled (`37`, client checks `== 1`) |

Active Endless runs and per-difficulty high scores persist in PostgreSQL (`smm2.endless_runs` and `smm2.endless_highscores`). Players can suspend and resume runs across restarts (`SuspendEndlessMode` 113, `GetEndlessModeStatus` 108, `GetEndlessModePlayInfo` 115), see their global rank (`GetEndlessModeRank` 116), and appear on the Endless Challenge leaderboards (`SearchUsersEndlessMode` 51). Courses already played in the active run are excluded while unplayed courses remain in that difficulty band. The regular single-course report records the play independently, so the Endless clear message never increments course totals a second time.

### Matchmaking (`0x6D`) — Play with Friends, Versus, and Co-op

* **Play with Friends** (`GameMode=3`): `State::cFriendFindMatchReady` discovers friends' rooms via `0x6D/0x33` (`FindMatchmakeSessionByParticipant`) and filters on `GameMode == 3`, `OpenParticipation != 0`, and `HostPID == OwnerPID == friendPID`. `super-mario-maker-2` enables `FindByParticipant = true` (SMM2 does not call `0x6D/0x33` at boot).
* **Versus (`GameMode=1`, `Attribs[0]=1`) & Co-op (`GameMode=11`, `Attribs[0]=11`)**: `MatchModeAttribute = true` keeps Versus, Co-op, and Play with Friends rooms strictly isolated in `AutoMatchmake`, and `HoldForOpening = 4s` lets simultaneous searchers converge while the first host opens participation.

## Binary-verified & inferred wire details

* `PreparePostCourseParam` (`0x42`, verified in v3.0.3 `PreparePostCourseParam::Add` @ `0x5f2950`): after `name`, `description`, `clear_check_tries` (`+0x60`), `bool`, `style`, and `theme`, the four `u32` fields are hardcoded constant `5` (`+0x68`), `unk_game_version` (`+0x6c`), `game_version` (`+0x70`), and `clear_check_time` in milliseconds (`+0x74`, `0xFFFFFFFF` when unset). `smm2store.Open` backfills existing `smm2.courses` rows with `upload_time_ms IN (0, 5)` from the stored raw parameter (`smm2.courses.raw`).
* `CourseInfo.time_stats.world_record` & `EventCourseInfo` personal-best sentinels (verified in v3.0.3 @ `0x5dee40`, `0x14daf60`, `0x1772c74`, `0x12ca110`, `0x1be47b0`, `0x1be6130`, `0x1b71e70`, `0x1aa5030`, `0x14f3140`, `0x1ac1fe0`, `0x1acd440`, `0x1bbded0`): SMM2 expects `0xFFFFFFFF` (`math.MaxUint32`) when a course has no World Record yet (`RecordMS == 0`) and when a Ninji Speedruns event course has no personal best yet (`PersonalBestMS == 0`, both `+0x274` and `+0x278`). Sending `0` fails the client's `== 0xFFFFFFFF` First Clear / uncleared checks and unsigned `clear_ms < record_ms` World Record / replay upload / PB checks, and formats unset records as `00:00.000` instead of `--:--.---`. `CourseInfo.time_stats.upload_time` (`UploadTimeMS`, formatted at `0x1aa5030` without a `0xFFFFFFFF` check) stays `0` when unknown, and internal DB/API structs keep `0` for unset times.
* `SyncUserProfileParam` / `SyncUserProfileResult` (`0x31`, verified in v3.0.3 @ `0x5f61c0`, `0x5f6d80`, `0x14cef40`, `0x152ba00`, `0x1532ea8`): v3.0.3 sends struct version `1` containing `comments_enabled` (`+0xb8`), `tags_enabled` (`+0xb9`), `device_id` (`+0xc0`), a `u32 sync_flags` change bitmask (`+0xe8`: `0x20` = comments changed, `0x40` = tags changed, `0x100` = v1 bool changed), and trailing v1 `bool` (`+0xec`). The client writes `SyncUserProfileResult`'s `comments_enabled` (`+0xc1`) and `tags_enabled` (`+0xc2`) directly back into its local save flags. The server only mutates `comments_enabled`/`tags_enabled` when bits `0x20`/`0x40` are set, echoes the authoritative flags in `SyncUserProfileResult` (matching v0/v1), and runs a one-time idempotent startup migration (`smm2.schema_migrations` id `20261221_reset_sync_user_profile_prefs`) to restore accounts affected by the earlier hardcoded `false/false` response.
* `EndBattleModeParam` (`0x77`, verified in v3.0.3 @ `0x1437770`, `0x1504a54`, `0x1587ad0`, `0x1bf0ec8`): `battleResults` (`Map<u64, u8>`) encodes `0` = lose (did not reach goal), `1` = win (1st to reach goal), `3` = draw / time up, `5` = disconnect / unfinished, `6` = non-participant / quit, and `7` = reached goal after winner (reduced loss penalty). The response returns `(prev, cur)` `BattleModeRating` structs with `rating` capped at `8000` (`0x1f40`, above which v3.0.3 zeroes both values on the result screen) and 1-indexed `rank` (`1=D` .. `6=S+`, 1000 points per rank).
* `CourseInfo` trailing status bytes & multiplayer voting (`0x6A`/`0x6B`, verified in v3.0.3 @ `0x5e0314`, `0x14db118`, `0x15055d0`, `0x1be9bd8`): the four consecutive `u8` fields after `comment_stats` are solo `playStatus` (`+0x178`), solo `ratingStatus` (`+0x179`), multiplayer `playStatus` (`+0x17a`, combined via `max`), and multiplayer `ratingStatus` (`+0x17b` → `[course+0x1bc]`). In Multiplayer Versus, `CanRateCourse()` (`0x15055d0`) checks `((3 >> (multiRatingStatus - 1)) & 1) != 0`, requiring `1` (unplayed) or `2` (played/unrated) to enable Boo (`No mola`) and Like (`¡Genial!`) alongside Normal (`0`, `3`, `4` disable Like/Boo). `0x6A` (`PostRatingInfoBattleModePersonal`) records the caller's own Like (`1`) / Boo (`2`) vote; `0x6B` (`PostRatingInfoBattleModeEntire`) carries the host's aggregated room tally without overwriting the host's personal vote.
* `CommentPictureReqGetInfoWithoutHeaders.filename` & `GetReqGetInfoHeadersInfo` (`0x5E`/`0x5F`/`0x86`, verified in v3.0.3 @ `0x14b7530`, `0x14b84b0`, `0x151fc7c`, `0x15285d0`, `0x14c635c`, `0x14e1a00`, `0x17bd5b0`): hand-drawn comment pictures uploaded via `0x58` are zlib-compressed images decompressed by `nn::util::DecompressZlib` (`0x17bd5e4` → `0x8b3ab0`). When populating its comment picture cache (`0x14b7530`), SMM2 keys each entry at `+0x1c200` by `CommentInfo.id`, and on download completion (`0x151fc7c`) looks up that entry in `0x14b84b0` using `CommentPictureReqGetInfoWithoutHeaders.filename`; `filename` must equal `CommentInfo.id` verbatim (no `.png` suffix) or the cache entry never transitions to loaded and the client re-downloads forever. In `GetReqGetInfoHeadersInfo` (`0x86`), `0x14e1a00` returns early without recording `expiration` (`+0x438`) or `valid` (`+0x440`) when `headers` is empty; returning a short header (`X-Rel: 1`, fitting the 8-byte `FixedSafeString` key buffer at `0x14c635c`) lets SMM2 cache the TTL across batches.
* `RegisterUserParam` / `SyncUserProfileParam` language vs `UserInfo.region` & user leaderboard region filters (`0x2F`, `0x31`, `0x32`–`0x34`, `0x39`–`0x3A`, verified in v3.0.3 @ `0x281120`, `0x0cbe560`, `0x14ce79c`, `0x14cf188`, `0x14cf6c0`, `0x14d18b4..0x14d2258`): the `u8` field before `country` in `RegisterUserParam` and `SyncUserProfileParam` is `RegionLanguageType` (`0..15`, e.g. `0=JPja`, `1..4=US*`, `5..12=EU*`, `13..15=KR/CN/TW`), whereas `UserInfo.region` and `SyncUserProfileResult`'s post-country `u8` use the 4-region enum (`0=Asia`, `1=Americas`, `2=Europe`, `3=Other`). The server persists both `language` and country-derived `region` (`0..3`, with a one-time idempotent startup migration `20261223_normalize_smm2_user_regions` in `smm2.schema_migrations`). For user leaderboards, SMM2's `region_mask` defaults to `0` (all regions accepted): `0x32` (`SearchUsersUserPoint`), `0x33` (`SearchUsersEndlessMode`), `0x34` (`SearchUsersBattleMode`), and `0x39` (`SearchUsersClearRanking`) transmit `accept_regions` (`[0, 1, 2, 3]` for All, `[2]` for Europe), while `0x3A` (`SearchUsersTermsRanking`) and `SearchCourses*` transmit `reject_regions` (`[]` for All, `[0, 1, 3]` for Europe). Rankings filter out zero scores, derive `maker_points` (`0x32`) and `weekly_maker_points` (`0x3A`) strictly from Likes received on published courses (`likes*100` and past-7-day `weeklyLikes*100`, matching `GetUserStats` so players without liked courses never earn Maker Points or appear on Course Makers leaderboards), and assign competition ranks with SQL `RANK()`.
* `FollowUser` (`0x7B`) & `UnfollowUser` (`0x7C`, verified in v3.0.3 @ `0x5c2500`, `0x5c2710`, `0x14d7b00`, `0x14d7c30`): accept full 64-bit unsigned Switch PIDs (including PIDs with bit 63 set) and return an empty RMC response; any RMC error surfaces as `"A communication error occurred"` with no error code.
* `GetEndlessModeStatus` (`0x6C`), `DominateEndlessModeCourse` (`0x6F`), `GetEndlessModePlayInfo` (`0x73`), & `StartEndlessModeCourse` (`0x6E`, verified in v3.0.3 @ `0x5e7680`, `0x5ecdf0`, `0x5ed160`, `0x5ebdb0`, `0x5ec430`, `0x5ec1b0`, `0x12c7bf0`, `0x14ec2d0`, `0x1520fd0`, `0x1521760`, `0x1521950`, `0x172fd20`, `0x1a26850`):
  - `GetEndlessModeStatus` (`0x6C`) returns `Struct(v0)` containing two maps keyed by `u8 difficulty` (`0..3`): Map 1 carries `Struct(v0){ u8 modeState, u8 coins, u32 points, u64 started, u64 updated, u8 activeLives, u8 initLives }` (`modeState`: `0`=idle, `1`=playing [client overwrites `lives` with `activeLives` at `0x14ec2d0`], `2`=suspended/resumable, `3`=finished), and Map 2 carries `EndlessModePlayRecord` `Struct(v0){ u8 lives, u32 score }` only for active/suspended runs (presence sets `hasPlayRecord` at `+0x28`, required by `0x1a26850` to offer Continue; high scores come from `UserInfo`, not Map 2).
  - `DominateEndlessModeCourse` (`0x6F`) sends `(u8 difficulty, u64 courseID, u8 livesEarned, u8 coins, u32 points, u8 style, u8 theme)`. The store persists `coins` (`0..99`), `points` (`0..999999990`), and up to 48 cleared-course nodes in `smm2.endless_runs.play_history` (`jsonb`), and marks `state = 2` (resumable). `SuspendEndlessMode` (`0x71`) sets `state = 2` and clears `active_course = 0` so resuming never penalizes a life.
  - `GetEndlessModePlayInfo` (`0x73`) returns `Struct(v0){ Map<u8 difficulty, List<Struct(v0){ u64 courseID, u8 status, u32 courseIndex, u8 style, u8 theme }>> }` (15 bytes per entry; `status = 0` on cleared courses per `0x1521760`; 1-based `courseIndex` drives `(courseIndex - 1) % 32` map placement and must be non-empty for `0x1a26850` to offer Continue). `StartEndlessModeCourse` (`0x6E`) validates publication, non-empty body, and non-owner without rejecting when auto-recalculated course difficulty shifts after search or suspend.
* `GetNewNotification` (`0x7D`), `ReadNewNotification` (`0x7E`), `GetNotification` (`0x7F`), and `ReadNotification` (`0x80`, verified in v3.0.3 @ `0x5f0170`, `0x5efcc0`, `0x5efa10`, `0x5f0f00`, `0x13fbb00`, `0x13fc510`, `0x13fc800`, `0x1c44590..0x1c45000`, and `CommonMsg_USen.szs` MSBTs): SMM2 calls `0x7E` before showing the "New notifications received!" popup and calls `0x7F` only when the user selects "View" (a deserialization failure silently dismisses the popup). `0x7E` advances `smm2.users.last_notif_read` so `0x7D` clears without flipping individual `is_read` badges; `0x80` marks per-tab watermarks read. Course events are serialized in `Item1` (`RealTimeNotification.msbt`: played/First Clear → `kind=0` slot 1, liked → `kind=1` slot 2, commented → `kind=2` slot 3, World Record → `kind=5` slot 4). `Item3` (`NotificationOfficial.msbt`, including the `u32` at `+0x48`) only renders Ninji Speedruns course deliveries (`kind=0`: `"A new Ninji Speedruns course, <name>, is now available."`) and moderation penalties (`kind=1`); SMM2 has no follower notification template, so `Kind=4` follow rows are not generated and legacy rows are excluded from `0x7D`/`0x7F`.
* `GetMiiClothes` (`0x3F`) & `UpdateMiiClothes` (`0x3E`, verified in v3.0.3 @ `0x14d8360`, `0x14d7f50`, `0x172e1b0`, `0x172e9f0`, `0x140f140`): each entry is `Struct(v0){ u16 category, u16 itemNumber, bool isNew }` with 4 categories (`0..3`) and item numbers `0..99` (400-entry client buffer `0x190`). `0x3F` returns all 400 catalog slots (`is_new=false` by default, overlaid with persisted `smm2.clothes` `is_new` flags); SMM2 unlocks every slot present in `MiiClothesDataList.byml` and ignores unused slots cleanly.
* `PreparePostRelationObject` (`0x84`) & `RegisterWorldMap` (`0x9F`, verified in v3.0.3 @ `0x152d240`, `0x14f5940`, `0x5c4698`, `0x5f2b80`, `0x5c7954`, `0x5f30d0`, `0x16a0d30`): before calling `RegisterWorldMap`, SMM2 uploads the 51204-byte (`0xc804`) Super World thumbnail via `0x84` with `data_id` set to the first course's decimal ID and relation type `u[0]=15` (`0x0f`, `SMM2RelWorldThumbnail`). The server mints a `wm_<16 hex>` object ID stored at `world/<id>`, returns the S3 POST form, validates thumbnail IDs with `SMM2ValidWorldThumbnailID` on both `0x9F` and `GET /preview/{expires}/world/{id}/{signature}`, and persists the world map (`1..8` worlds, `0..7` planet type, `1..40` maker-owned published courses).
* The first u32 of `PreparePostRelationObjectParam` is taken as the relation type and the
  second as its size.
* The trailing bool of the search answers is `true`, as the earlier empty answers sent.
* Method 131 returns UserInfo followed by CourseInfo. The unmatched structure
  has a zero ID and blank code. Confirm the client accepts that convention,
  both option masks and DataStore::NotFound with two independent profiles.
  Test a published course, maker, unknown code and deleted test upload.
* Bookmarks are still unavailable.

## Single-course results

Version 3.0.3 sends a version 1 report (51 bytes when replay strings are empty, longer when world-record or clear replays were uploaded via method 132 types 6–13). Version 0 reports (omitting the second replay ID) are also accepted. A clear has a positive attempt count, positive time in milliseconds and `cleared=1`. An exit has `cleared=0` (or `2`) and an all-ones time (`0xFFFFFFFF`); pause-menu pre-death reports with `attempts=0` are acknowledged without recording a play. A nonzero course ID in the optional position must match the played course. The server takes the player ID from the authenticated connection. These are client-reported times. Repeating an RMC call on the same connection cannot increment totals twice. The game supplies no confirmed cross-session retry identifier. Own uploads and unpublished courses do not earn records. Earlier plays cannot be reconstructed.

## Configuration

`SMM2_DATABASE_URL`, `SMM2_S3_ENDPOINT` (dialled by this process), `SMM2_S3_PUBLIC_URL`
(told to consoles), `SMM2_S3_BUCKET` (default `nex-smm2`), `SMM2_S3_ACCESS_KEY`,
`SMM2_S3_SECRET_KEY`, `SMM2_API_ADDR` and `SMM2_API_KEY` (read API).

### Console previews

Course World truncates thumbnail and comment picture URLs at 255 bytes. Set `SMM2_PREVIEW_URL` to a short public origin and route only GET requests under `/preview/` there to the title’s `SMM2_API_ADDR` listener. Keep the internal `/v1/` routes private. The preview handler verifies the expiry and HMAC before fetching a one-screen/entire thumbnail or comment picture from storage. It returns the original image bytes with a content length. Course bodies still use direct S3 downloads. With no preview origin or listener, the server falls back to direct signed S3 URLs, which can exceed the game’s limit.

## Read API (for the course site)

`GET /v1/courses?sort=newest|stars|plays&q=&maker=&limit=&offset=&updated_since=`,
`/v1/courses/{code}`, `/v1/courses/{code}/thumbnail`, `/v1/makers`, `/v1/makers/{makerCode}`,
`/v1/worlds`, all with header `X-Internal-Key`. Same contract as the Super Mario Maker (Wii U) title; see
the `mario-maker` repo's `docs/api-contract.md`. Course responses include resolved `tags`, `comments`, `world_record_ms`, and `upload_time_ms`.

## Tests

`go test ./protocols ./internal/smm2store`. The Postgres tests run when
`SMM2_TEST_DATABASE_URL` points at a scratch database.

## Deployment (production, 2026-11-01)

* The title runs `switch-nex:0.8.6` on the host network, so it cannot see Postgres or MinIO on
  `openpak.network`. `openpak-switch-bridge` (a Traefik TCP forwarder, config in
  `~/openpak/deploy/switch-nex/bridge`) publishes them on loopback: Postgres 19432, MinIO 19000,
  the Super Mario Maker (Wii U) read API 19584.
* `SMM2_S3_PUBLIC_URL=http://smm2-ds.openpak.org`: a Traefik router on the `web` entrypoint sends
  `smm2-ds.openpak.org/nex-smm2/*` to MinIO. Whether a console resolves that name through OpenPak
  DNS and accepts plain HTTP for the upload is NOT verified; it needs the first console upload.
* The read API listens on `:22333` (X-Internal-Key `SMM2_API_KEY` from the shared .env).
* The host's container keyring quota (`kernel.keys.maxkeys`, 200) is full with 189 containers, so
  a new container fails with "create keyring: Disk quota exceeded". The OpenMaker site therefore
  runs as a user systemd service until the quota is raised (needs root).

## Gameplay result storage

The store accepts one completed play session with a positive attempt count,
a clear time in milliseconds (zero for failure) and an opaque 32-byte retry
key scoped to the authenticated player and course. A retry with different
data fails. A single vote is allowed after play or course body download
(`smm2.fetches`, so pause-menu voting works before `PostPlayResult` arrives).
Likes increment stars, boos remain private. First clear and fastest time are
selected from successful sessions, with the earliest committed run winning a
tie. Account erasure removes the player's result, fetch and vote rows and
retains anonymous totals.

Method 96 writes play results. A body download alone never counts as a play.
Methods 104 and 105 record likes and boos; `CourseInfo` returns per-caller
play and rating statuses so the game enables Like/Boo controls and highlights
existing votes.

## Private Library lookup

OpenMaker sends the current signed-in account as JSON in the body of
`POST /v1/linked-makers` using the existing internal read key. The server consults
the account core with `SWITCH_NEX_CORE_ADDR` and `SWITCH_NEX_CORE_KEY` and returns
a `makers` array of public maker codes. An empty array means no linked Switch
identities. A missing resolver or account service outage returns 503.
Keep this route internal. The site checks each code against the published catalogue
and never receives raw console identifiers. There is no link cache.

### Maker follows

FollowUser (`0x7B`) and UnfollowUser (`0x7C`) accept any non-zero 64-bit Switch PID (including PIDs with bit 63 set). The authenticated session supplies the follower. Repeating either update has the same effect. PostgreSQL stores the directed relationship in `smm2.follows` and removes it when either maker is erased. Without a database the relationship lasts only for the process lifetime. Followee browsing is served via `SearchUsersFollowee` (`0x38`), `SearchUsersFolloweeV2` (`0xA8`), and `SearchCoursesFolloweePostedBy` (`0x52`).
