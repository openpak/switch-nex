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
- **Lobby fill schedule (`protocols.Tetris99IntegerSettings`)**: `GetIntegerSettings(0)` steps
  the public lobby threshold down to `2` at 60 s and `1` at 75 s (`key[9] = 1`), and private
  lobbies to `1` at 60 s (`key[61] = 1`), so a lone player launches a CPU-filled match when the
  countdown reaches 0 instead of stalling at 0 (the v2.6.0 gathering host never resets the
  countdown at 0).

## Maximus Cups & Referee Tracking

- **BCAT delivery**: Event metadata and assets (`event_info_02/event.dat`, `event_asset_02/event.dat`, `theme_data_03/*`) are served by `openpak/news` (`bcatserve`) + `openpak/nx-bcat`, not `switch-nex`.
- **MatchmakeReferee (`0x78`) round tracking**: When `StartRound` carries an Eagle `eventID > 0`, `switch-nex` persists per-player round counts in `scores.blobs` (`t99_event_player`), emits Rewards `tetris99_maximus_cups_joined` (`Keys: ["t99:<event_id>"]`), and exposes `GET /internal/v1/events/{id}/participants` on `:23152` gated by `NX_INTERNAL_KEY` (`Cache-Control: no-store`).
- **Verification status**: Automated unit tests cover `StartRound` parsing, persistence, Rewards emission, account erasure, and the HTTP participants endpoint. End-to-end Eagle 2.6.1 multiplayer and Maximus Cup console verification remain unmeasured on retail hardware / Harbor.
