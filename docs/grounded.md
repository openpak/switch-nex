# Grounded

Grounded (`01006F301AE9C000`, UE4 project `Maine`) is registered in
`cmd/switch-nexd` as `grounded` (port base `23240`).

## Online architecture

Grounded on Nintendo Switch always runs `OnlineSubsystemSwitch` NEX login
(`GameServerId = 0x46D0AE00`) first in both Switch-only and Cross-Platform Play
modes, alongside PlayFab (`DB8C6`) and PlayFab Party (`Party.nro` 1.8.5):

- **Crossplay OFF (Switch-only):** NEX `MatchmakeExtension` (`CreateMatchmakeSession`,
  `JoinMatchmakeSession`, `FindMatchmakeSessionByParticipant`) holds the platform
  session handle (`SearchHandleId`), while PlayFab CloudScript (`CreateGameRoom`,
  `UpdateGameRoom`, `GetUserGameRooms`, `DestroyGameRoom`) and PlayFab Party carry
  the room directory and all gameplay transport.
- **Crossplay ON:** `OnlineSubsystemSwitch` NEX still logs in first; platform
  sessions move to Xbox Live MPSD (`openpak/xbl`, TitleId `2105342780`, SCID
  `00000000-0000-0000-0000-00007D7CFB3C`), linked via PlayFab `/Client/LinkXboxAccount`,
  with gameplay transport still carried over PlayFab Party.

## Registration and deployment

| Field | Value |
| --- | --- |
| Title key | `grounded` |
| Application ID | `01006F301AE9C000` |
| Game server ID | `46D0AE00` |
| Auth SNI | `g46d0ae00-lp1.s.n.srv.nintendo.net` |
| Port base | `23240` (`23240` auth, `23241` secure, `23242` health) |
| Access key env | `NEX_ACCESS_KEY_GROUNDED` (injected at runtime; never stored in source) |
| Protocols | `LegacyPia()` + `MatchmakeExtension` (`FinalizeCreateSession`, `JoinEchoSession`, `JoinRecapParticipate`, `FindByParticipant`) |

Traefik TCP route snippet: [`deploy/nex-grounded.yml`](../deploy/nex-grounded.yml).
