# ARMS Party Crash

OpenPak implements ARMS (`01009B500007C000`, update v5.5.1) Party Crash configuration, DataStore rating submission/tallying, Rewards emissions, and internal administration endpoints in `switch-nex` (`arms` profile, health listener `:22142`).

## Binary-Verified Wire Facts (ARMS v5.5.1)

Measured directly from the decrypted ARMS v5.5.1 executable (`arms.elf`, offsets below):

- **No Switch BCAT or Ranking client**: Neither `exefs/main` nor `exefs/subsdk0` calls `nn::bcat` or links `RankingProtocolClient (0x70)`. Party Crash events use `Utility::GetIntegerSettings(2)` (`0x6E/0x07`) and NEX `DataStore (0x73)`.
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
- **DataStore Rating (`0x1ab9a4`, `0x1a7520..0x1a77a4`)**:
  - Score submissions invoke `RateObjectWithPosting` (`0x73/0x2B`) targeting `dataID = 900000 + FestaID`, slot `0..2`, and `PreparePostParam.name = "FestaScore"`.
  - Standings are read via `GetRating` (`0x73/0x10`) and `GetRatings` (`0x73/0x11`).

## Persistence, Rewards & HTTP Endpoints

- **Persistence**: Scheduled definitions (`arms_fests`), anonymous 3-slot tallies (`arms_fest_sum`), and per-player point records (`arms_fest_player`) live in `scores.blobs` (`SWITCH_NEX_DATABASE_URL`, with in-memory fallback in unit tests).
- **Rewards**: Accepted submissions emit `arms_party_crash_joined` (`Keys: ["arms:<festa_id>"]`, Switch subject hex PID) and `arms_party_crash_points` (`Delta` capped at `500` per submission).
- **Internal HTTP API (port `:22142`)**:
  - `GET /api/v1/fests.json` — read-only schedule and tally summary.
  - Behind `ARMS_FESTA_ADMIN_KEY` (`404` when unset, constant-time SHA-256 `X-Internal-Key`, `Cache-Control: no-store`):
    - `POST /internal/v1/fests/validate`
    - `PUT /internal/v1/fests`
    - `DELETE /internal/v1/fests/{id}`
    - `GET /internal/v1/fests/{id}/participants`

## Hardware / Emulator Status

- Server wire codecs, `Utility::GetIntegerSettings(2)`, `DataStore::RateObjectWithPosting` (`0x2B`), tallies, Rewards emissions, erasure, and internal HTTP endpoints are verified by automated unit tests and live endpoint checks.
- End-to-end in-game Party Crash flows on retail Switch hardware or Harbor remain unverified (normal matchmaking was previously verified on hardware; Party Crash client bonus-period UI/voting requires live capture during an active window).
