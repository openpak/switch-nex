# Splatoon 2 Ranking (0x70) and Custom DataStore (0x73)

Wire layouts verified directly against Splatoon 2 v5.5.2 (`0100F8F0000A2000`, `RankingProtocolClient` and `DataStoreProtocolClient`).

## Ranking (0x70)

| Method | Name | Request | Response | Status |
| --- | --- | --- | --- | --- |
| 0x10 (16) | UploadLeaguePoint | `LeaguePointUploadParam` (`tagId u64`, `leagueType u8`, `leagueId String`, `point u32`, `map<u64, LeagueMember>`, `applicationBuffer qBuffer`) | none | implemented (`splatoon2_ranking.go`) |
| 0x11 (17) | GetLeagueResult | `leagueId String`, `tagId u64` | `LeagueResult` (`LeaguePointRecord`, `rank u32`, `total u32`, `bestPoint u32`) | implemented (`splatoon2_ranking.go`) |
| 0x12 (18) | GetFestivalResult | `festivalId u32` | `FestivalResult` (revision 1: v0 fields + `u8` + `list<u64>` 64-bit team scores) | implemented (`splatoon2_fest.go`) |
| 0x13 (19) | UploadFestivalVote | `struct{festivalId u32, themeId u8}` | none | implemented (`splatoon2_fest.go`) |
| 0x14 (20) | UploadFestivalScore | `FestivalUploadScoreParam` (v0 + v1 `clout u32`, `mode u8`) | none | implemented (`splatoon2_fest.go`) |
| 0x15 (21) | DeleteFestival | `festivalId u32` | none | implemented (`splatoon2_fest.go`) |
| 0x16 (22) | UploadXPower | `XPowerUploadParam` (`seasonId String`, `name String`, `rule u8`, `xPower u32`, `weaponId u32`, `param2 u32`, `applicationBuffer qBuffer`) | `XPowerRankData` | implemented (`splatoon2_ranking.go`) |
| 0x17 (23) | GetXPowerRanking | `list<XPowerRankingParam>` (`seasonId String`, `rule u8`, `offset u32`, `length u32`) | `list<XPowerRanking>` | implemented (`splatoon2_ranking.go`) |
| 0x18 (24) | UploadEventMatchResult | `EventMatchResult` (`eventId u32`, `flag u8`, `list<EventMatchEntry>`, `timestamp DateTime`, `label String`) | none | implemented (`splatoon2_ranking.go`) |
| 0x19 (25) | GetEventMatchResult | `eventId u32` | `list<EventMatchResult>` | implemented (`splatoon2_ranking.go`) |
| 0x1A (26) | AcquireEventMatchRight | `EventMatchRightParam` (`eventId u32`, `flag u8`, `pids list<u64>`) | none | implemented (`splatoon2_ranking.go`) |

All Ranking state (Splatfest votes/scores, League Battle teams, X Power leaderboards, and Event Match results) is persisted through `scorestore` blobs (`persist.go`) and survives restarts.

## Custom DataStore (0x73)

Standard DataStore methods (`0x01..0x2E`) are served by `CoreDataStore` (`title-storage`). Custom Splatoon 2 methods (`0x2F..0x45`, `protocols/splatoon2_datastore.go`):

- `0x31` `GetCoconutObjects` (`CoconutGetParam` -> `(list<CoconutGetInfo>, list<qResult>)`): serves Inkopolis Square player drawings backed by `CoreDataStore`, excluding PlayLog objects and filtering out entries without a valid `0x1B8+` Coconut `MetaBinary` header (`totalSize == len`, `headerSize == 0x1A0`, `drawingLen <= len - 0x1B8`) because Splatoon 2's `CoconutMgr` dereferences `MetaBinary.data()` unconditionally and crashes on empty metadata.
- `0x32` Coconut post action (`Struct{dataId u64, str1 String, str2 String}` -> empty).
- `0x37` `GetAnemoOrder` (empty -> `Struct(0){int32 gearKind, int32 gearId, int32 mainSkill, int32 price}`): auto-syncs owned `splatoon-2` items from OpenPak Rewards (`GET /internal/v1/adapter/inventory`, ETag-cached, using `REWARDS_URL` or `REWARDS_EVENTS_URL` + `REWARDS_KEY`/`REWARDS_EVENTS_KEY`) into the player's persisted delivery queue, promotes into `Pending` when empty, and returns the pending Annie's Gear Shop / OpenPak Rewards gear order for Murch (`-1,-1,-1,-1` when none).
- `0x38` `CompleteAnemoOrder` (`Struct(0){int32, int32, int32, int32}` -> empty): called by Murch after pickup; clears the pending order, immediately promotes the next queued item (if any), and emits `splatoon2_anemo_pickups` to Rewards.
- `0x3D` (VS battle result) and `0x45` (Salmon Run result): empty success, recording Battle History entries and emitting `splatoon2_battles` to Rewards.
- `0x42` `PreparePostPlayLog` (-> `DataStoreReqPostInfo` backed by `CoreDataStore`, tagged `s2_playlog`), also recording PlayLog history and emitting `splatoon2_battles`.
- `0x43` `PrepareGetPlayLog` (`PlayLogPrepareGetParam` -> `DataStoreReqGetInfo`).
- `0x2F`, `0x30`, `0x33..0x36`, `0x39..0x3C`, `0x3E..0x41`, `0x44`: telemetry uploads (empty success).

Internal companion endpoints on `:22322` (guarded by `X-Internal-Key: $NX_INTERNAL_KEY`):
- `GET|PUT|DELETE /internal/v1/s2/anemo/{pid}` — inspect (with live Rewards sync and `queue`), queue (appending behind an active order rather than overwriting), or cancel a player's Murch SplatNet / Rewards gear order (promoting the next queued item; supports `?index=<n>`, `?scope=queue`, and `?scope=all`)
- `GET /internal/v1/s2/playlogs/{pid}` — read a player's last 50 PlayLog / VS / Salmon Run entries

## Read-only HTTP tallies (`:22322`)

When running as `splatoon-2`, the health listener (`:22322`) serves:
- `GET /api/v1/fests.json` — recorded Splatfest tallies and leader for Pakka and companion dashboards
- `GET /api/v1/league.json` — recorded League Battle Pair/Team leaderboards with resolved player nicknames (rendered by OpenSplat at `splat.openpak.org/splatoon2` and by `nx-baas` on `app.splatoon2.nintendo.net/in_app/league_match_ranking/`)
- `GET /api/v1/xpower.json` — recorded X Rank leaderboards per season and rule (rendered by OpenSplat; also mirrored into `openpak-leaderboards` under `league-pair`, `league-team`, and `xpower-{splat-zones,tower-control,rainmaker,clam-blitz}`)

```json
{"game":"s2","fests":[{"id":9,"participants":1,"team_participants":[0,1,0],"team_scores":[0,500,0],"leader":1}]}
```

`leader` is the 0-based winning team index when strictly leading with non-zero score, else `null`.
Scheduling/publishing a new Splatoon 2 Splatfest (`fesdata/Festival.byaml` BCAT pack + reload) lives in `openpak/news` (`bcatserve`) and is driven by Pakka.

## Rewards & participant export

On accepted `UploadFestivalScore` (`0x70/0x14`), the server emits two OpenPak Rewards events for `namespace: "switch"`, `subject: "%016x"` PID:
- `splatfests_joined` (`event_id` `s2:fest:<id>:<pid>`, key `s2:<id>`, distinct count per festival)
- `splatfest_matches.s2` (`event_id` `s2:fest:<id>:<pid>:match:<uniqueId>`, or sequential fallback when `uniqueId == 0`, delta `1`)

When running as `splatoon-2`, the health listener also serves:

```
GET /internal/v1/fests/{id}/participants
X-Internal-Key: <NX_INTERNAL_KEY>
-> 200 {"game":"s2","fest_id":9,"namespace":"switch","participants":[{"subject":"0000000000000007","team":1,"matches":1,"voted":true}]}
```

Answers `Cache-Control: no-store`, `503` when `NX_INTERNAL_KEY` is unset, `401` on bad/missing key, and `400` on invalid festival id.
