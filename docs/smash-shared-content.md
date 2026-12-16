# Super Smash Bros. Ultimate Shared Content

`switch-super-smash-bros-ultimate` stores, lists, downloads and likes Shared Content (replays, custom stages, Mii fighters, spirit teams and videos) through OpenPak's core `title-storage` (`v0.7.0`) service when `SWITCH_NEX_CORE_STORAGE=datastore` is enabled (`openpak/prds#143`).

## Provenance and wire protocol facts

- **Observed live on OpenPak production (`switch-super-smash-bros-ultimate`, 2026-12-16):**
  - Posting a replay (`req=1084B`) or custom stage (`req=515B`) calls DataStore (`0x73`) `PreparePostObject` (`0x18`), uploads the payload over HTTPS to the presigned `title-storage` upload URL, then sends DataStore `0x3E` (`req=1410B` for replay, `req=736B` for stage).
  - Browsing Shared Content sends `0x42` (tabs and `Hot!` `0xFFFF`).
  - Liking, opening, listing and playing items in Shared Content sends batched `0x60` calls (`76B`–`3158B`).
- **Public protocol documentation (clean-room facts from MIT-licensed `FeReuss/ssbu-oof` `docs/re/protocols.md` and `docs/requests.md`):**
  - Data types: `0` Mii fighters, `1` Spirit teams, `2` Replays, `3` Custom stages, `4` Videos, `0xFFFF` Hot! tab.
  - Content IDs format the uint64 `data_id` as 8 uppercase characters in base 34 over `"0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"` (omitting `I` and `O`).
  - `0x3E`: request `(DataStorePreparePostParam, DataStoreCompletePostParam, ShareDescription{u8 kind, u8, u8, String poster, String, String, Buffer fighters, u8, Map<String, Variant> attrs, u32, u32})` -> response `String contentID`.
  - `0x42`: request `Struct{String language, u16 dataType, u8, u8, Struct{u32 offset, u32 size}, List<Struct{u16, u32}>}` -> response `Struct{List<C2ShareMetaInfo>}` followed by derived `Struct{u16 total}`. Each `C2ShareMetaInfo` wraps `DataStoreMetaInfo`, `u8`, `u8`, `u8`, `Buffer fighters`, `String contentID`, `List<Struct{bool, u64, u32}>`, and `Struct{bool, u8, String posterNickname, String, String}`. Slot `0` ratings encode likes (`Yeah!`s).
  - `0x60`: batched `Struct{List<(Struct{Map<String, Variant>}, Struct{u64 dataID})>}` -> empty reply; `action_type` `3` adds a like and `4` removes it.
  - `0x4A` / `0x4B`: post-playback counters (`Struct{u64, u8, u32}` / list variant returning `List<Result>`).
  - Downloads use standard DataStore `0x2D` (`GetObjectInfos`) / `0x19` (`PrepareGetObject`) and HTTP `GET`.

## Storage and limits

- Shared Content objects live in `title-storage` under neutral title `super-smash-bros-ultimate` (network `switch`).
- Title registration sets `MaxObjectBytes` to `32 MiB` and `QuotaBytes` to `256 MiB` per account to accommodate converted videos and longer replays without hitting the `4 MiB` / `32 MiB` service defaults.
- `meta_json` adds `"shared": true`, `"share_code"`, and `"share"` so `ListObjects` cleanly separates published Shared Content from per-player Quickplay slot-0 records (`data_type` `16` / `17`).
- Likes use `title-storage` rating slot `0` with a modifiable `[0, 1]` policy (`RatingSort: "rating:0"` orders the Hot! tab).

## Configuration

Every value supports `$VAR` expansion (`os.ExpandEnv`):

| Variable | Purpose |
| --- | --- |
| `SWITCH_NEX_CORE_STORAGE=datastore` | Required to enable Shared Content persistence (`0x3E`, `0x42`, `0x60`, read API). Without it, `0x3E` answers `NotImplemented` and `0x42` answers empty lists. |
| `SMASH_API_ADDR` | Optional internal HTTP read API listen address (e.g. `:22353`) for OpenSmash (`GET /healthz`, `/v1/items`, `/v1/items/{code}`, `/v1/items/{code}/body`). |
| `SMASH_API_KEY` | Required `X-Internal-Key` header for `SMASH_API_ADDR` `/v1/*` routes (empty refuses every call with `401`). |
| `SMASH_ACTIVITY_URL` | Optional base URL of the OpenVerse / `miiverse-api` activity endpoint (`POST /internal/v1/activity`). |
| `SMASH_ACTIVITY_KEY` | `X-Internal-Key` paired with `SMASH_ACTIVITY_URL`. |
| `SMASH_PUBLIC_URL` | Optional public OpenSmash base URL (e.g. `https://smash.openpak.org`) used in posted OpenVerse activity links. |
