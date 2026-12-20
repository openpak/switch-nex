# Super Mario Maker 2 course storage

`switch-super-mario-maker-2` stores uploaded courses durably when `SMM2_DATABASE_URL`
is set. Unset, it behaves as before (profiles in memory, empty Course World lists).

## Where things live

| What | Where |
| --- | --- |
| Makers (profile, Mii, maker code) | Postgres `smm2.users` (database `smm2`) |
| Courses (metadata, stats, status, the raw upload parameter) | `smm2.courses`, ids from `smm2.course_ids` (start 1000000) |
| Thumbnails and replays | `smm2.relations` (size per relation type), bytes in the bucket |
| Course fetches (pause-menu rating eligibility) | `smm2.fetches` (`(course, player)`); never counts as a play |
| Course comments (text, stamps, drawings) | `smm2.comments` (status, coordinates, text/stamp/picture metadata); drawings in `comment/<id>` and `comment_rel/<id>` |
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
| 66 `PreparePostObjectCourse` | new pending course (cap 32 per maker), answers `DataStoreReqPostInfo` with the S3 POST form |
| 68 `CompletePostObjectsCourse`, 26 `CompletePostObject` | course becomes visible; body size read back from the bucket |
| 132 `PreparePostRelationObject` | S3 POST form for comment picture aux blobs (type 0, keyed by owned `comment_id`), owner course assets (types 1–5), or player play/world-record replays on published courses (types 6–13, unique object ID) |
| 25 `PrepareGetObject` | presigned GET for a visible course body; records non-owner fetch in `smm2.fetches` for pause-menu voting |
| 4 `DeleteObject` | owner only; the course disappears from every list |
| 70 `GetCourses`, 73 Latest, 72 Advanced (newest), 74 PostedBy, 71 PointRanking (hearts) | `CourseInfo` lists with signed thumbnail URLs and per-caller play/rating status (`play_status`: 0/2/3, `rating_status`: 1/2/3/4) |
| 75/76 Liked and played | caller-only lists of published courses, newest activity first |
| 80/81 First clear and best time | paginated published courses where the requested player holds the record |
| 61 `CanPostRatingAndComment` | grants rating permission (`true`, reason `0`) for an unvoted published course by another maker (`false`, reason `2` otherwise) and comment permission (`true`, reason `0`, limit map `{0: 50, 1: 50}`) on any published course |
| 88–90 `PreparePostObjectCommentPicture` / `CompletePostObject(s)CommentPicture` | three-step hand-drawn comment upload (`0x58` → `0x84` type `0` → `0x5A`, with idempotent `0x59`); stored under `comment/<id>` and served via `/preview/` when `SMM2_PREVIEW_URL` is set |
| 91 `PostCommentText`, 92 `PostCommentStamp` | creates a visible text (`kind=1`) or stamp (`kind=2`) comment on a published course (capped at 50 per player per course, 200 per course) and returns its ID |
| 93 `DeleteComment` | deletes a comment when called by either its author or the course creator |
| 94 `SearchCommentsInOrder`, 95 `SearchComments` | lists visible comments on a published course newest first (`0x5E` paginated with `reachedEnd`, `0x5F` up to 100 in-course comments) |
| 96 `PostPlayResult` | records a signed-in player’s single-course attempts and result (version 0/1 with optional replay relation IDs; acknowledges pause-menu `attempts=0` reports without counting a play). An exit without a clear counts as a play. CourseInfo includes the first clearer, fastest player and best time in milliseconds |
| 103 `GetDeathPositions` | empty list of death markers |
| 134 `GetReqGetInfoHeadersInfo` | no extra headers are needed for a signed thumbnail URL. The response includes the cache lifetime in seconds |
| 104 `PostRatingInfo`, 105 `PostRatingInfos` | records a single Like (`rating=1`, increments `stars`) or Boo (`rating=2`, private) per player after fetch or play; ignores `rating=0` skips |
| 108 `GetEndlessModeStatus` | supplies the initial lives for each difficulty |
| 110–114 | checks the course on start, tracks clears and skips on the connection, and releases the unranked run on quit or game over |
| 116 `GetEndlessModeRank` | returns a bare u32 zero for an unranked run. The game interprets the first four bytes as the rank |
| 109 `InitEndlessMode` | accepts one of the four difficulties for an unranked start. No durable run or high score is created |
| 79 `SearchCoursesEndlessMode` | up to 100 published courses with a recorded body size and matching difficulty, excluding the caller’s uploads. An empty pool returns no courses |
| 115 `GetEndlessModePlayInfo` | returns a versioned structure with empty collections because no saved runs are available |
| 125 `GetNewNotification` | accepts an empty request and returns an empty list. Course World has no notification feed yet |
| 152 `UpdateLastLoginInfo` | accepts the observed nine-byte request, updates the signed-in maker’s activity timestamp and returns an empty acknowledgement. It never creates a profile |
| 131 `GetUserOrCourse` | compact or grouped ID, visible course first, then registered maker |
| 47/48/49 | profiles, now durable; `UserInfo` carries the real "n/32" count |

Course World formats the nine characters received in `CourseInfo` itself. On the web, course codes are `XXX-XXX-XXX`: a 36-bit data id plus an 8-bit checksum in base 30
(`SMM2CourseCode`). They are OpenPak's own and do not match Nintendo's.

Large secure responses for this title use ordered PRUDPLite DATA fragments of up to 1024 bytes. Each fragment has its own sequence number. The final fragment has ID zero. This also applies to the signed thumbnail URLs in course search results.

### Endless Challenge

The title reads Utility integer settings at login. Index 0, key 0 set to 1 enables course selection. Returning an empty table causes New Game to report that the service is inactive. The menu uses two difficulty maps. Active course replies carry a versioned life count (u8) and clear count (u32). Starting the same course again without a skip or clear consumes one life. An empty acknowledgement on start fails as the level loads.

Runs are unranked and connection-local. Progress cannot be resumed after quitting or disconnecting. The regular single-course report records the play independently, so the Endless clear message never increments course totals a second time.

The saved-run and notification reply shapes are inferred. Method 152 treats its payload as opaque and uses the server clock. Endless selection uses the stored difficulty, which defaults to Easy on uploads without a measured difficulty. An empty pool cannot start a playable run.

## Inferred, not console-measured

* `PreparePostCourseParam` is mostly "Unknown" in the wiki. The name and description are
  taken from its first two strings, style and theme from the two bytes after the bool, clear
  condition and magnitude from the later integers, following the order of `CourseInfo`.
  The whole parameter is stored in `smm2.courses.raw`, so the first capture can correct the
  mapping and existing rows can be re-read.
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
all with header `X-Internal-Key`. Same contract as the Super Mario Maker (Wii U) title; see
the `mario-maker` repo's `docs/api-contract.md`.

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

FollowUser and UnfollowUser accept a single target PID. The authenticated session supplies the follower. Repeating either update has the same effect. PostgreSQL stores the directed relationship in `smm2.follows` and removes it when either maker is erased. Without a database the relationship lasts only for the process lifetime. Follow list browsing is not yet implemented.
