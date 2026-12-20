# ARMS (Online Protocols & Party Crash)

OpenPak implements the full ARMS (`01009B500007C000`, update v5.5.1, NEX 4.3.5, Pia 5.7.0) online protocol surface in `switch-nex` (`arms` profile, ports `22140`/`22141`, health listener `:22142`): Party Match, Ranked Match, Friends lobbies, Party Crash configuration and DataStore rating tallies, mode-scoped Rewards emissions, and internal administration endpoints.

## Binary-Verified Wire Facts (ARMS v5.5.1)

Measured directly from the decrypted ARMS v5.5.1 executable (`arms.elf`, offsets below):

- **No Switch BCAT, no Ranking client, and local-only Battle Replays**: Neither `exefs/main` nor `exefs/subsdk0` calls `nn::bcat` or links `RankingProtocolClient (0x70)`. Battle replays (`Arms::ReplayFileMgr`, `0x520000..0x526000`) are saved strictly to local console save data (`SaveReplay`, `rp%03d`, `%08x%02x.dat`) and never upload to NEX DataStore.
- **Matchmaking (`0x15`, `0x32`, `0x6D`, `0x1a3d54..0x1a3f90`)**:
  - Distinct `GameMode` values isolate queues: `1`/`101`/`1001`/`1101` (Party Match), `2` (Ranked Match), `3` (Friends), and `11`/`111`/`1011`/`1111` (Party Crash). `MatchModeAttribute = true` keeps these pools isolated.
  - Friends lobbies discover active rooms via `FindMatchmakeSessionByParticipant` (`0x6D/0x33`, `FindByParticipant = true`), `FindMatchmakeSessionByOwner` (`0x6D/0x34`), and password-protected `JoinMatchmakeSession` (`0x6D/0x27`). `0x6D/0x36` (`FindSimpleCommunityByOwner`, `0xaf36e0`) returns an empty list.
- **`Utility::GetIntegerSettings(0)` (`0x1ace48..0x1ad344`)**:
  - Optional tuning table (keys `0..11`). Returning an empty map cleanly selects the client's built-in defaults (`0x1bbf34`, `0x1ad284`) with all stages, fighters, and modes enabled.
- **`Utility::GetIntegerSettings(2)` (`0x1ab184`/`0x1ab29c`, parser `0x1aa044..0x1aa63c`)**:
  - Expects an ascending `map<u16, u32>` containing keys `0..9` (plus optional `1070`), or an empty map when no event is scheduled/live:
    - `0`: `FestaID` (`1..100`)
    - `1`: Start UTC timestamp encoded as decimal `YYMMDDHHMM` `uint32` (years `2000..2042`)
    - `2`: Duration in minutes (`1..4320`, max 72 hours)
    - `3`: Theme parameter
    - `4`: Bonus schedule PRNG seed
    - `5`: Fighter A index (`0..14`)
    - `6`: Fighter B index (`0..14`)
    - `7..9`: Event flags/parameters (defaults `1, 0, 0`)
    - `1070` (optional): Extra bonus schedule salt (`0x1aa63c`)
- **DataStore Rating (`NexDataStoreMgr`, `0x1a6800..0x1a8400`, `0x1a7520..0x1a77a4`)**:
  - The only two DataStore RPCs called in ARMS v5.5.1 are `RateObjectWithPosting` (`0x73/0x2B`) targeting `dataID = 900000 + FestaID`, slot `0..2`, and `PreparePostParam.name = "FestaScore"`, and `GetRatings` (`0x73/0x11`) (with `GetRating` `0x73/0x10` also served).

## Persistence, Rewards & HTTP Endpoints

- **Persistence**: Scheduled definitions (`arms_fests`), anonymous 3-slot tallies (`arms_fest_sum`), and per-player point records (`arms_fest_player`) live in `scores.blobs` (`SWITCH_NEX_DATABASE_URL`, with in-memory fallback in unit tests).
- **Rewards**:
  - Online matchmaking sessions (2+ players sharing a gathering for `REWARDS_SESSION_MIN`) emit `game_sessions.arms` plus mode-filtered metrics: `arms_party_sessions` (Party Match), `arms_ranked_sessions` (Ranked Match), and `arms_friend_sessions` (Friends lobbies).
  - Accepted Party Crash submissions emit `arms_party_crash_joined` (`Keys: ["arms:<festa_id>"]`, Switch subject hex PID) and `arms_party_crash_points` (`Delta` capped at `500` per submission).
- **Internal HTTP API (port `:22142`)**:
  - `GET /api/v1/fests.json` — read-only schedule and tally summary.
  - Behind `ARMS_FESTA_ADMIN_KEY` (`404` when unset, constant-time SHA-256 `X-Internal-Key`, `Cache-Control: no-store`):
    - `POST /internal/v1/fests/validate`
    - `PUT /internal/v1/fests`
    - `DELETE /internal/v1/fests/{id}`
    - `GET /internal/v1/fests/{id}/participants`

## Hardware / Emulator Status

- Party Match, same-IP / same-LAN P2P, server wire codecs, `MatchModeAttribute` mode isolation, `FindByParticipant` Friends discovery, `Utility::GetIntegerSettings(0)`/`(2)`, `DataStore::RateObjectWithPosting` (`0x2B`), `GetRatings` (`0x11`), tallies, mode & Party Crash Rewards emissions, erasure, and internal HTTP endpoints are verified by automated unit tests and live checks.
- End-to-end in-game Party Crash bonus-period UI/voting capture during an active event window remains to be observed on hardware/Harbor when an event is scheduled.
