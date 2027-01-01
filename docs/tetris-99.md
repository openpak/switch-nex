# Tetris 99

Tetris 99 (`010040600C5CE000`, update 2.6.0) is registered in `cmd/switch-nexd` as
`tetris-99` on port block 23150 (auth 23150, secure 23151, healthz 23152), Eagle relay on
23153. **Measurement entry, not yet a verified profile.**

| Title | Application ID | Update | Game server ID | Public PRUDP access key | SDK |
| --- | --- | --- | --- | --- | --- |
| Tetris 99 | `010040600C5CE000` | 2.6.0 | `23BDA200` | `REDACTED_KEY` | NEX 4.6.9 (MM, UT), Pia 5.47.0, libeagle (other lineage) |

- The game server ID occurs once as a little-endian literal and the key once as a string in
  the decompressed `main`; both match Kinnay's public Game Server List.
- Its libeagle is a 2.x build, **2.6.1**: the library's version getter returns that string
  and its module table (Transport, Packer, Profiler, Emulator, NodeManager, Session,
  Authentication, ...) is the 2.x layout, though built from a different workspace with a
  wslay WebSocket driver. Kinnay's public *Eagle Protocol* page documents the original
  Tetris 99 release as libeagle 1.x (9-bit nodes, protocol 2); this update no longer is.
- The login request's header is three bytes for both node widths, so the relay's
  `Tetris99` profile can log the client's login fields (`TETRIS99_EAGLE_URL`,
  `TETRIS99_EAGLE_LISTEN`); readiness and routing still use the 2.x framing until the wire
  is measured. Overrides: `TETRIS99_SOURCE_KEY_BYTES`, `TETRIS99_INTEGER_SETTINGS`.
- **Eagle 2.6.1 readiness (`eagle.Tetris99.IncludeServerNode`)**: In Tetris 99 v2.6.0, the
  `NodeNotice` (`op 8`) type `4` active-node bitmap handler validates that bit 0 (server node
  `0`) is set before marking both node `0` and the local node ready; omitting bit 0 aborts
  match start with `2623-0001`. `eagle.Tetris99` sets `IncludeServerNode: true` (and
  `KeepAfterDeparture: true`) so `all[1] |= 0x80` is included without changing SMB35's 2.0.4
  bitmap.
- **NEX 4.6.9 `DeliverMessage` replies (`MessageDeliveryAck`)**: Tetris 99's
  `MessageDeliveryProtocolClient::DeliverMessage` (`0x1B/0x01`) registers a `CallContext` and
  expects an empty RMC success reply (`ProcessResponse` handles `0x8001`). Leaving
  `MessageDeliveryAck` false causes the host's countdown-0 gathering message to time out with
  `Transport::Disconnected` (`2306-0332`). `tetris-99` sets `MessageDeliveryAck = true`.
- **Lobby fill schedule (`protocols.Tetris99IntegerSettingsForPopulation`)**: `GetIntegerSettings(0)` scales public (`0..9`) and private (`60..61`) lobby timers to live online activity (`<= 4` online: `35 s` max public / `25 s` private; `5..15`: `55 s` / `40 s`; `> 15`: `75 s` / `60 s`) while always ending at `min_players = 1` (`key[9] = 1`, `key[61] = 1`) so a lone player launches a CPU-filled match when the countdown reaches 0 instead of stalling (the v2.6.0 gathering host never resets the countdown at 0). Overridable via `TETRIS99_INTEGER_SETTINGS` or reverted to the static high-activity table with `SWITCH_NEX_DYNAMIC_TIMERS=off`.

## Maximus Cups & Referee Tracking

- **BCAT delivery**: Event metadata and assets (`event_info_02/event.dat`, `event_asset_02/event.dat`, `theme_data_03/*`) are served by `openpak/news` (`bcatserve`) + `openpak/nx-bcat`, not `switch-nex`.
- **MatchmakeReferee (`0x78`) round tracking**: When `StartRound` carries an Eagle `eventID > 0`, `switch-nex` persists per-player round counts in `scores.blobs` (`t99_event_player`), emits Rewards `tetris99_maximus_cups_joined` (`Keys: ["t99:<event_id>"]`), and exposes `GET /internal/v1/events/{id}/participants` on `:23152` gated by `NX_INTERNAL_KEY` (`Cache-Control: no-store`).
- **Verification status**: Automated unit tests cover `StartRound` parsing, persistence, Rewards emission, account erasure, and the HTTP participants endpoint. End-to-end Eagle 2.6.1 multiplayer and Maximus Cup console verification remain unmeasured on retail hardware / Harbor.
