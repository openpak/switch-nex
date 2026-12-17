# Core-backed storage (card openpak/prds#131)

`switch-nex` serves Switch NEX DataStore (`0x73`) objects, bodies and ratings through OpenPak's
neutral **`title-storage`** core service (`v0.7.0`: blob tier, recipients, search/filters, ratings,
metadata-only updates) when opted in per title container.

Default is **off**: production titles keep their existing local/stub DataStore behaviour on
auto-update until `SWITCH_NEX_CORE_STORAGE=datastore` is explicitly set in the title's unit.

## Environment variables

Every value is passed through `os.ExpandEnv` so quadlets can reference secrets from the shared `.env`.

| Variable | Meaning |
| --- | --- |
| `SWITCH_NEX_CORE_STORAGE` | Comma-separated list of core-backed stores. Set `datastore` to route standard NEX DataStore (`0x73`) calls to `title-storage`. Default empty (off). |
| `SWITCH_NEX_TITLE_STORAGE_ADDR` | `title-storage` gRPC endpoint (e.g. `openpak-title-storage:20231`). Required when `datastore` is enabled. |
| `SWITCH_NEX_TITLE_STORAGE_KEY` | `title-storage` internal key (`x-internal-key`). Falls back to `TITLE_STORAGE_INTERNAL_KEY`. Required when `datastore` is enabled. |
| `SWITCH_NEX_CORE_ADDR` | Account core `Links` gRPC endpoint (64-bit Switch PID <-> account UUID, namespace `switch`, subject `%016x`). Falls back to `MK8D_CORE_ADDR`, then `ACCOUNT_GRPC_ADDR`. Required when `datastore` is enabled. |
| `SWITCH_NEX_CORE_KEY` | Account core internal key (`x-internal-key`). Falls back to `MK8D_CORE_KEY`, then `ACCOUNT_INTERNAL_KEY`. Required when `datastore` is enabled. |

**Fail fast:** when `SWITCH_NEX_CORE_STORAGE` names `datastore` on a title that serves DataStore,
any missing address or key refuses to start (`SWITCH_NEX_CORE_STORAGE=datastore: ...`). A title
never silently falls back to local Postgres/S3 or stub responses while the operator expects
core-backed storage.

## Mapping to `title-storage v0.7.0`

- **Title registration:** at startup each flipped title calls `MapTitle(title, name, "switch", title)`
  and `UpsertTitle(cross_network=false)` so Switch objects stay scoped per network.
- **Identity:** 64-bit Switch NEX PIDs resolve through the account core `Links` service (`internal/lb`,
  namespace `"switch"`, subject `"%016x"`, cached 10 minutes on positive lookups). Unlinked viewers
  read anonymously (public objects only); unlinked writes and ratings return `DataStore::PermissionDenied`.
- **Objects & blob tier:**
  - `PreparePostObject` (`0x18`) -> `PrepareUpload(post_form=true)` returning `DataStoreReqPostInfo`
  - `CompletePostObject` (`0x1A`) / `CompletePostObjects` (`0x25`) -> `CompleteUpload` + `InitRating`
  - `PostMetaBinary` (`0x15`) -> `PutObject` (no body, visible immediately) + `InitRating`
  - `PrepareGetObject` (`0x19`) / `GetObjectInfos` (`0x2D`) -> `GetObjectByID` / persistence lookup returning presigned `get_url`
  - `GetMeta` (`0x08`) / `GetMetas` (`0x09`) / `GetMetasMultipleParam` (`0x24`) / `GetSpecificMeta` (`0x1C`) -> `GetObjectByID` / persistence lookup with `ResultOption` filtering
  - `SearchObject` (`0x0C`) / `SearchObjectLight` (`0x2E`) -> `ListObjects` (scope, owners, friends, recipients/received, collections, tags, timestamps, sort including `rating:<slot>` / `rating_avg:<slot>`, `min_rating_count`)
  - `ChangeMeta` (`0x26`) / `ChangeMetas` (`0x27`) -> `UpdateObjectMeta` (metadata-only; preserves blob body and ratings)
  - `DeleteObject` (`0x04`) / `DeleteObjects` (`0x05`) -> `DelPermission` check + `DeleteObjects`
  - `RateObject` (`0x0F`) / `RateObjects` (`0x28`) / `GetRating` (`0x10`) / `GetRatings` (`0x11`) / `GetRatingWithLog` (`0x17`) / `ResetRating` (`0x12`) / `ResetRatings` (`0x13`) -> `title-storage` rating RPCs
  - `GetPersistenceInfo` (`0x1D`) / `GetPersistenceInfos` (`0x1E`) / `PerpetuateObject` (`0x1F`) / `UnperpetuateObject` (`0x20`) -> `meta_json.persistence_slot`
  - `TouchObject` (`0x16`) -> visibility check

## Titles covered

All 17 `switch-nex` titles that serve DataStore (`0x73`) are wired for env-only flips:

- `mario-kart-8-deluxe` — time-trial ghosts and OpenKart read API (`MK8D_API_ADDR`: `/api/v1/courses`, `/rankings`, `/ghosts`, `/objects/{id}`, `/objects/{id}/body`) move to `title-storage`; local `MK8D_S3_ENDPOINT` is no longer needed when flipped.
- `animal-crossing-new-horizons` — standard DataStore (`0x73`) methods route to `title-storage` with raised limits (`32 MiB` object / `256 MiB` quota) to accommodate ACNH 3.0+ Slumber Islands (3 slots, 20 MiB heap).
- `arms`, `clubhouse-games-51`, `dont-starve-together`,
  `kirbys-dream-buffet`, `mario-party-superstars`, `mario-strikers-battle-league`,
  `mario-tennis-aces`, `monopoly`, `risk-of-rain`, `risk-of-rain-2`, `risk-of-rain-returns`,
  `splatoon-2`, `super-mario-odyssey` — standard DataStore (`0x73`)
  methods route to `title-storage`. Super Mario Odyssey's unmapped balloon extension methods
  (`0x2F`-`0x35`) continue to answer `Core::NotImplemented`.
- `super-smash-bros-ultimate` — standard DataStore (`0x73`) methods route to `title-storage`,
  and Shared Content ([smash-shared-content.md](smash-shared-content.md)) serves publishing (`0x3E`),
  browsing (`0x42`), likes/actions (`0x60`), playback telemetry (`0x4A`/`0x4B`), raised limits
  (`32 MiB` object / `256 MiB` quota), and the internal `SMASH_API_ADDR` read API. Smash Ultimate
  keeps its measured replies for `0x3C`/`0x3D`/`0x50`/`0x52`/`0x53`/`0x54`/`0x5E`/`0x5F`/`0x61`,
  Utility `0x09` (`Struct{0, 0, 0}`), Utility `0x0A` (`Struct{bool false, u32 0}`), and Utility `0x0B`
  (empty events). Live console/Harbor testing of Shared Content upload/browse still remains to be run.
- `super-mario-maker-2` — standard generic DataStore methods route to `title-storage`, while SMM2's
  custom Course World / maker profile methods (`0x2F`-`0xA2`, `smm2store`) remain intact.

Titles without DataStore (`duck-game`, `mario-golf-super-rush`, `streets-of-rage-4`, etc.) ignore
`SWITCH_NEX_CORE_STORAGE=datastore`.

## Account erasure

Objects, blobs and ratings written to `title-storage` are owned by the core account UUID and are
erased directly by `title-storage` on account erasure. Existing local tables (`mk8d.objects`,
`smm2.*`, `scores.*`) continue to be scrubbed by `DELETE /internal/accounts/{id}/data` for unflipped
titles and any pre-flip rows.

### Replacing a blob

PrepareUpdateObject and CompleteUpdateObject replace a caller-owned blob in the same title. Metadata, visibility, recipients and the object ID are preserved. Each preparation issues a version for the caller. A retry supersedes the earlier version. Complete within 15 minutes on the same process, or prepare again after a restart. No password grants access to another player’s content.
