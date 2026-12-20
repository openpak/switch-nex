# Minecraft Legends

Minecraft Legends (`01007C6012CC8000`, update `v720896` / `1.18.19068.0`, codename `Badger`)
is registered in `cmd/switch-nexd` as `minecraft-legends` (port base `23250`).

## Online architecture

Minecraft Legends on Nintendo Switch connects to NEX (`GameServerId = 0x21222200`,
NintendoSDK 14.3.0) on boot before reaching the main menu, alongside:

- **PlayFab (`openpak/playfab`):** TitleId `1401D` (`1401d.playfabapi.com`) for Nintendo
  Service Account and Xbox Live authentication, entity tokens, and Marketplace/Catalog.
- **Xbox Live (`openpak/xbl`):** AppId `00000000445D26CC`, TitleId `1639060910`
  (`0x61B215AE`), SCID `00000000-0000-0000-0000-000061b215ae` for Microsoft account
  linking, presence, social graph, and MPSD co-op / PvP sessions.
- **Minecraft Services (`openpak/minecraft-bedrock`):** `client.discovery.minecraft-services.net`,
  `authorization.franchise.minecraft-services.net`, and NetherNet WebRTC signaling
  (`signaling-tm-northeurope.franchise.minecraft-services.net`).

## Registration and deployment

| Field | Value |
| --- | --- |
| Title key | `minecraft-legends` |
| Application ID | `01007C6012CC8000` |
| Game server ID | `21222200` |
| Auth SNI | `g21222200-lp1.s.n.srv.nintendo.net` |
| Port base | `23250` (`23250` auth, `23251` secure, `23252` health) |
| Access key env | `NEX_ACCESS_KEY_MINECRAFT_LEGENDS` (injected at runtime; never stored in source) |
| Protocols | `LegacyPia()` + `MatchmakeExtension` (`FinalizeCreateSession`, `JoinEchoSession`, `JoinRecapParticipate`, `FindByParticipant`) |

Traefik TCP route snippet: [`deploy/nex-minecraft-legends.yml`](../deploy/nex-minecraft-legends.yml).
