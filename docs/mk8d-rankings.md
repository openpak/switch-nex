# Mario Kart 8 Deluxe: rankings, competitions, ghosts

`switch-mario-kart-8-deluxe` stores time-trial rankings, tournament leaderboards and ghosts durably when
`MK8D_DATABASE_URL` is set. Unset, it behaves as before: empty boards, every upload acknowledged,
no DataStore.

Sources (facts only, no code): the NintendoClients wiki by Kinnay, MIT: *Ranking Protocol*,
*Ranking Protocol (MK8D)*, *Matchmake Extension Protocol (MK8D)*, *Data Store Protocol*
(github.com/Kinnay/NintendoClients/wiki). The Wii U title in this workspace
(`platforms/wiiu-3ds/games/nex/titles/mario-kart-8`) has the same field types and is the shape of the read API.

## Private rooms and tournament lookups

Deluxe loads tournament descriptors while opening Friends. On the secure endpoint,
responses larger than 1024 bytes use ordered PRUDPLite DATA fragments. A version 1
SimpleSearchObject includes a 32-bit liveliness rate and a 64-bit update time
after the schedule. Official cups with no activity data use zero for both.
The reader supplies these fields for older official version 1 records that end
at the schedule, and also re-encodes legacy big-endian `0x5a5a` official cup
metadata to little-endian on read while preserving the trailing liveliness
bytes. MK8DX expects little-endian `0x5a5a` `ChunkData` (`uint16` lengths,
`uint32` fields, UTF-16LE strings, terminated by `0xff`) within a `0x200`
(512-byte) buffer; the admin validation/upsert endpoints enforce this 512-byte
cap, and parsing retains a big-endian fallback for legacy rows. Official cups
default to MK8D 4.0.0's 150cc Fixed Period attributes
(`[1, 3, 1, 1, 1, 1, 1, 1, 3, 1, 1, 0xffffffff, 0xffffffff, 0, 0, 0, 0, 0, 0, 0]`,
with the team-game flag at 0-based index `3` and vehicles at index `4`),
`repeat_type=3` (Fixed Period), `gameset_num=5` (12 races), `battle_time=4`,
`end_daytime=395616`, `end_time=4800`, and `ChunkData` `revision=0x6a`,
`version=0` in MK8D's chunk order `0, 2, 4, 5, 6, 7, 8, 3, 9, 10, 11, 1`
(always emitting `0x0000` for empty chunks `7`, `8`, and `10`), `community_id=0`
when omitted, a packed UTC `UpdateDate` (`YYMMDDHH` + `minute/10`) on upsert,
enforcing MK8D's `swkbd` limits of 20 runes for tournament names
and 12 runes for team names. Existing stored rows are unchanged, and
player-created tournaments are never re-encoded: when a newly created
tournament (`0x6D/0x3D` or `0x6D/0x36`) sends an empty `community_code`, the
server splices a deterministic 12-digit `101`-prefixed code (disjoint from
`901`-prefixed official cups) into the `SimpleSearchObject` while keeping its
raw metadata, schedule, and trailing bytes intact, and `0x6D/0x3D` reloads and
echoes the stored descriptor. No migration or new configuration is needed.

For `SearchSimpleSearchObject` (`0x6D/0x39`), community codes are normalized by
trimming whitespace and stripping `-`, NEX `DateTime::Future` (`year >= 9999`)
is treated as unset/unbounded, and exact ID or community code lookups skip the
`starts`/`ends` schedule window so players can look up and favorite upcoming
tournaments before they begin.

For private rooms, use **Show Room ID** and **Search by Room ID**. The server
sends the existing participant roster to an explicit joiner before returning
the session. Without that roster the client can leave after ten seconds
without requesting peer addresses. Direct joining from the friend card
remains unverified.

## Configuration

| Variable | Meaning |
| --- | --- |
| `MK8D_DATABASE_URL` | Postgres DSN (database `mk8d`, schema `mk8d`, created on start) |
| `MK8D_S3_ENDPOINT` | bucket endpoint this process dials; unset = no DataStore ghosts |
| `MK8D_S3_PUBLIC_URL` | base URL the console is told (SigV4 binds the host); default the endpoint |
| `MK8D_S3_BUCKET` | default `nex-mk8d`, created if missing |
| `MK8D_S3_ACCESS_KEY`, `MK8D_S3_SECRET_KEY` | MinIO credentials |
| `MK8D_API_ADDR` | read API listener (production `:22854`) |
| `MK8D_LEADERBOARDS_ADDR`, `MK8D_LEADERBOARDS_KEY` | core leaderboards gRPC (`127.0.0.1:20211` on the box) and `$LEADERBOARDS_INTERNAL_KEY`; required |
| `MK8D_CORE_ADDR`, `MK8D_CORE_KEY` | account core gRPC (`127.0.0.1:20001`) and `$ACCOUNT_INTERNAL_KEY`; PID to account links and display names; required |
| `RANKINGS_ADDR` | no longer served for this title; the website reads the core's contract (`/t/mario-kart-8-deluxe`) |

Values go through `os.ExpandEnv`, so the quadlet names `$PGPASSWORD` and the shared `.env` supplies it.

## Where things live

| What | Where |
| --- | --- |
| Scores | the core leaderboards service, title `mario-kart-8-deluxe` (Switch id `0100152000022000`): board `<course>` (ascending ms) and `t<competition>s<season>` (descending points, last upload wins); account = the PID's link in namespace `switch`; columns `uid`, `param` / `team`, `team_score`; info = group bytes / competition metadata. A PID with no account link is acknowledged and not stored. |
| Legacy scores | `mk8d.scores`, `mk8d.competition_scores`: no longer written. `MigrateLegacy` copies every row into the core at start (oldest first) and sets `migrated`; rows are never deleted, a row whose PID has no link is retried every ten minutes |
| Player common data (132 bytes on MK8D) | `mk8d.common_data`, key pid |
| Score packs (UploadScorePack) | `mk8d.score_packs` |
| Tournaments (matchmaking descriptors; the season counter) | `mk8d.tournaments` |
| Ghost metadata | `mk8d.objects`, ids from `mk8d.object_ids` (start 1000000) |
| Ghost body | bucket `nex-mk8d`, key `ghost/<dataId>.bin` |

## Methods

Ranking (protocol 0x70). The method numbers are the MK8D wiki's decimal ids in hex.

| Method | Behaviour |
| --- | --- |
| 0x01 UploadScore | stores; still answers bool `true` (measured with Mario Golf) |
| 0x04 UploadCommonData | kept in memory and in Postgres |
| 0x09 GetRanking, 0x0C ByPIDList, 0x0D ByUniqueIDList | real `RankingResult` (rows, total, sinceTime) |
| 0x10 GetCompetitionRankingScore | seasons current-N..current, top 20 per season, highest score first |
| 0x11 UploadCompetitionRankingScore | stores; answers bool `true` for MK8D (non-MK8D titles keep one zero byte) |
| 0x12 GetCompetitionInfo | competitions by participants |
| 0x13 UploadScorePack | stores the metadata blob and the score; answers ONE zero byte |
| 0x14 GetScorePack | one qBuffer per requested PID, in order |
| 0x16 GetCommonDataByPIDList | unchanged: one entry per PID, in order, struct + QBuffers |

Update rules (`UploadScore`): update mode 1 always overwrites; any other mode keeps the best, and the board
is ascending (lowest time wins). Reads: mode 0 global (offset/length, nothing past rank 1000), mode 1 a window
centred on the caller's own entry, mode 4 the caller's entry only; the by-PID and by-unique-id lists return
the listed players with their GLOBAL rank. Rank calculation 0 is standard (1224, ties share a rank), 1
ordinal (1234). The group filter (`groupIndex`/`groupNum`) selects entries whose `groups[groupIndex]`
equals `groupNum`; index 0xFF means no filter. The time scope is ignored (boards never reset).

Matchmake Extension tournaments (0x6D, gated on `env.MK8D != nil`): `0x36` `CreateSimpleSearchObject` (returns `u32` id), `0x37` `UpdateSimpleSearchObject`, `0x38` `DeleteSimpleSearchObject`, `0x39` `SearchSimpleSearchObject` (with `SimpleSearchParam`), `0x3A` `SearchSimpleSearchObjectByObjectIds`, `0x3B` `JoinMatchmakeSessionWithExtraParticipants` (returns `buffer session_key`), `0x3D` `CreateCompetition` (echoes the stored `SimpleSearchObject`), `0x3E` `DeleteCompetition`, `0x3F` `RegisterFavoriteCompetition`, `0x40` `UnregisterFavoriteCompetition`, and `0x41` `GetFavoriteCompetition` (returns `list<SimpleSearchObject>` in favorite order). `0x42` `GetTeamParticipants` and `0x43` `FindCommunityByOwner` have undocumented schemas; for MK8D they log the request hex and return `NotImplemented` without mutating tournaments (non-MK8D titles keep `0x42`/`0x43` as create/delete). With a store the descriptor is persisted, gets a durable id (written into the descriptor's leading object id when the console sent 0), and name / attributes / start / end are parsed best-effort for the site. The raw descriptor is the source of truth and is always stored.

DataStore (protocol 0x73, `DSMK8D`, only with a store and a bucket): 0x18 PreparePostObject (presigned S3 POST),
0x1A / 0x25 CompletePostObject(s), 0x19 PrepareGetObject (presigned GET), 0x08 GetMeta, 0x09 GetMetas,
0x24 GetMetasMultipleParam, 0x0C / 0x2E SearchObject(Light), 0x1C GetSpecificMeta, 0x1D / 0x1E
GetPersistenceInfo(s), 0x2D GetObjectInfos, 0x04 DeleteObject. Everything else falls back to the stub.
A persistence slot keeps only its newest object. Owner-only objects (permission 3) are served to the owner only.
Ghost size cap 4 MiB.

## FACT vs INFERRED

FACT (the wiki documents it):
- Layouts of RankingScoreData, RankingOrderParam, RankingRankData, RankingResult, the three board reads,
  ranking modes 0/1/4 and the rank calculation values.
- The MK8D ranking method ids (16..20, 22) and their parameter types; the structure field TYPES of the
  competition structures; SimpleSearchObject and the DataStore structures.
- Time-trial scores are milliseconds and rank ascending (Wii U MK8D page, `ranking_mk8d.py`).

The OpenKart read API derives the ranking category from the replay track and engine class,
and the time from the replay itself. See [replay fields](https://github.com/Dinostraw/MK8Leaderboards/wiki/Ghost-Data-%28Deluxe%29)
and [category IDs](https://github.com/kinnay/NintendoClients/wiki/Mario-Kart-8-Deluxe).
Unknown replays are listed under 65535. Ten public replays matched their board times in December 2026.

Still to verify on a console:

2. `orderBy` and `updateMode` values. Treated as: update mode 1 overwrites, anything else keeps the best;
   the board is always ascending. Both bytes are logged on every upload (`ranking: ... upload category=`).
3. The competition upload field order (id, season, unknown, score, team, team score, first-upload flag,
   metadata) and that the competition id equals the tournament id. The wiki lists only types. Unknown
   competition ids create a placeholder tournament row so scores are never lost.
4. `UploadCompetitionRankingScore` answers bool `true` for MK8D (matching `ranking_mk8d.proto` and MK8 Wii U;
   non-MK8D titles keep one zero byte); live console confirmation is still pending.
5. Ghost objects: that a ghost uses a persistence slot, that `name`/`tags`/`metaBinary` carry nothing the
   server needs. Every `PreparePostObject` body is logged in hex (`mk8d: PreparePostObject ... hex=`) and the
   raw parameter is stored in `mk8d.objects.raw`, with the meta binary shown as `meta_hex`.
6. The player's display name inside the 132-byte common data: the wiki documents no Deluxe layout, so the
   read API resolves optional display names from the account core rather than reading common data.
7. ~~The tournament name is read from the metadata chunk format of the Wii U title (chunk 2 name, chunk 4
   description, UTF-16BE)~~ — confirmed little-endian on Switch (`0x5a5a` `ChunkData`, `uint16` LE lengths,
   `uint32` LE fields, UTF-16LE strings, `0x200`-byte cap, `0xff` terminator); big-endian is kept only as a
   read fallback for legacy stored rows.
8. Friends boards: the console is assumed to ask with `GetRankingByPIDList` and a friends PID list.

## Read API

JSON, container network only, never published. Listener `MK8D_API_ADDR` (production `:22854`), no auth header,
the same shape as the Mario Kart 8 (Wii U) API: lists are `{total, offset, limit, items}` (limit default 20, cap
100), PIDs are strings, errors `{"error": "..."}` with 400 / 404 / 503 / 501.

| Endpoint | Returns |
| --- | --- |
| `GET /api/v1/courses` | `{items: [{course, ranked, ghosts}]}` |
| `GET /api/v1/courses/{n}/rankings` | `{rank, player, time_ms, time, updated, ghost?}`, fastest first |
| `GET /api/v1/courses/{n}/ghosts?owner=` | ghost Objects with `course`, `time_ms`, `time` (replay finish time), and optional `owner_name` (`name` remains the object's own name) |
| `GET /api/v1/objects/{id}` / `/body` | one ghost (with optional `owner_name`; `name` remains the object's own name) / its bytes as an attachment (`Cache-Control: public, max-age=3600`, 501 without a bucket) |
| `GET /api/v1/players/{pid}/rankings` | `{items: [{course, rank, of, time_ms, time}]}` |
| `GET /api/v1/players/{pid}/tournaments?limit=&offset=` | paged list (`{total, offset, limit, items}`, `limit` defaults to 50, cap 100) of the player's current-season entries across up to 100 non-deleted tournaments (ordered official, `updated`, `id` descending), sorted by `updated` desc then `id` desc: `{id, name, official?, season, rank, score, team, updated}`. Uses bounded concurrency (8 workers) and a 2-second overall timeout; transient lookup errors or timeouts are skipped, and an unlinked PID (or missing core client) returns an empty `200` page. |
| `GET /api/v1/tournaments` | tournaments, official/newest first (`?official=true` filters to operator Weekend Cups; includes `repeat_type`, `gameset_num`, `icon_type`, `battle_time`, `red_team`, `blue_team`, `start_daytime..end_time`, `team_scores`, `current_season`, and optional `owner_name` on non-official tournaments) |
| `GET /api/v1/tournaments/{id}?season=&limit=&offset=&player=` | one tournament (with optional `owner_name` when non-official), a page of a season's scores (`season` defaults to current, `current_season` preserves the tournament's active season, `total_scores` is the season entry count, `limit` defaults to and caps at 100, `offset` defaults to 0; each score includes optional `name`), and optional `my_score` when `player=<pid>` (`uint64`, `400` if invalid) has an entry in the requested season (copied from `scores` when already on the page, otherwise looked up via `ByAccounts` with a 1.5-second timeout and omitted on miss, unlinked PID, or transient error) |

Optional `name` and `owner_name` fields are resolved best-effort from the account core (`MK8D_CORE_ADDR`) via `Identity.GetAccount` (falling back to handle when `display_name` is empty), cached in memory (5-minute TTL, 60-second negative TTL for missing/empty entries, bounded to 4096 entries), with deduplication, bounded concurrency (8 workers), and a 1.5-second overall timeout per page. Lookups that fail or time out are omitted without failing the HTTP response.

Behind `MK8D_TOURNAMENT_ADMIN_KEY` (`404` when unset, constant-time SHA-256 `X-Internal-Key`, `Cache-Control: no-store`):

- `POST /internal/v1/tournaments/validate` — validate an official cup payload (`SimpleSearchObject` + little-endian `0x5a5a` `ChunkData` round-trip, `<= 512` bytes, name `<= 20` runes, `red_team`/`blue_team` `<= 12` runes) without writing.
- `PUT /internal/v1/tournaments` — create/update an official cup (`official = true`; players cannot modify or delete official cups via NEX).
- `DELETE /internal/v1/tournaments/{id}` — soft-delete an official cup.
- `GET /internal/v1/tournaments/{id}/participants?season=` — export Switch subject hex PIDs, scores, and teams for Rewards grants.

MK8D NEX MatchmakeExtension (`0x6D`) handlers `0x36..0x43` (`Create/Update/DeleteSimpleSearchObject`, `SearchSimpleSearchObject` with `SimpleSearchParam`, `SearchSimpleSearchObjectByObjectIds`, `JoinMatchmakeSessionWithExtraParticipants`, `CreateCompetition`, `DeleteCompetition`, `Register/Unregister/GetFavoriteCompetition` with `0x41` returning `list<SimpleSearchObject>`, and `0x42`/`0x43` returning `NotImplemented` after logging request hex) are gated on `env.MK8D != nil` so non-MK8D titles keep room codes, probes, and legacy `0x42`/`0x43` create/delete unchanged. Competition score uploads emit `kart_tournaments_entered` keyed per season as `mk8d:<tournament_id>:<season>` and aggregate real `TeamScores`. Note that MK8D live tournament/cup flows (`0x36..0x43` and `0x70/0x10..0x12`) still await end-to-end Switch/Harbor capture.

Only finished, public (permission 0) ghosts are listed or served.

## Tests

`go test ./protocols ./internal/mk8dstore`. The Postgres tests (update semantics, rank modes, ties, groups,
competitions, ghosts, the read API, the legacy migration, a restart) run against an in-memory fake of the core when `MK8D_TEST_DATABASE_URL` points at a scratch database.
The group filter and the unique-id list have no index in the core: the adapter reads the board (at most 10000 entries) and filters.

## The console test that is needed

With the console on OpenPak and a fresh Mario Kart 8 Deluxe save:
1. Run one time trial on one course to the end and upload the ghost (finish a lap run, accept "upload").
   Then watch the title log: `ranking: pid=~... upload category=<N> score=<ms> order=<o> update_mode=<m>`
   and `mk8d: PreparePostObject ... hex=...`. Confirm `category` is a per-course id, `score` equals the
   time in ms, and note `order` / `update_mode`.
2. Open the same course's worldwide ranking: it must show your time at rank 1. Run a second, slower attempt:
   the board must keep the first. Run a faster one: it must improve.
3. Download the ghost from the ranking (Download Ghost): the console must fetch the S3 URL; check
   `GET /api/v1/courses/<N>/ghosts` lists it with `time_ms`.
4. Create a tournament, play a round, and check `GET /api/v1/tournaments` and
   `mk8d: UploadCompetitionRankingScore ... hex=` in the log; confirm the competition id equals the
   tournament id returned by the API.
5. Report the logged hex lines; they settle every INFERRED item above.

## Optional private and modded play groups

By default all players use standard matchmaking. The server cannot inspect a
console's installed mods or verify peer-to-peer driving. Group membership is
an operator-managed agreement. Confirm each participant's consent and the
mod pack and version everyone will use before adding their verified Switch
NEX principal ID (16 hexadecimal digits, the NSA ID). Do not use a display
name, friend code or IP address. Keep the roster outside source control.

Set `MK8D_PLAY_GROUPS_FILE` on the MK8D instance of `switch-nexd` to a
readable JSON file, for example `/state/play-groups.json` in the standard
quadlet. The following example uses fictional IDs.

```json
[
  {
    "mode": "private",
    "group": "friends",
    "consenting_players": ["0000000000000001", "0000000000000002"]
  },
  {
    "mode": "modded",
    "group": "custom-courses-v1",
    "consenting_players": ["0000000000000003", "0000000000000004"]
  }
]
```

Each group has separate rooms, searches, room codes, notifications and NAT
probe routing. An enrolled player stays in that group for all MK8D sessions,
including worldwide searches. Unlisted players remain in standard play.
Private play is unranked. Modded time trials use persistent boards named
`mods-<group>-<course>`. Use a new group name for incompatible packs. These
boards may be visible through the core leaderboard service. Both modes omit
standard ghosts, tournament standings, rewards and the public voice lookup.

Group names must be unique and match `[a-z0-9][a-z0-9_-]{0,31}`. Supply a
nonempty list with at least one player per group. Duplicate IDs, unavailable
files, invalid groups, disabled identity enforcement or ticketless mode
prevent startup. Modded groups also require the leaderboard core.

Drain active sessions and restart the MK8D instance after changing the file.
To withdraw consent, remove the player before restarting. Unset the variable
to return everyone to standard matchmaking. Local saves and queued uploads
are outside this policy. Check them before returning to standard play.
