# Risk of Rain Returns (`risk-of-rain-returns`)

| Field | Value |
| --- | --- |
| Title ID | `0100D1801A0F4000` (Update v1.0.3 / `0100D1801A0F4800` v196608) |
| Game Server ID | `0x45559E00` (`g45559e00-lp1.s.n.srv.nintendo.net`) |
| Port block | `23000` (auth) / `23001` (secure) / `23002` (healthz) |
| Stack | GameMaker YYC (`options.ini`: `UseNEX=True`, `UseNPLN=False`), NEX 4.6, Pia 5.19+ |
| Companion NRO | `romfs:/nro/RORRNXExt.nro` (`nx_matchmaking_session_set_description`, inline `nn::swkbd`) |

## Binary-verified network surface (v1.0.3 `main.nso`)

The YYC GML runtime table references only the NEX account, game server, matchmaking, and Pia socket APIs:

- `switch_gameserver_login_user` / `switch_gameserver_logout_user` (`0x45559E00` = `1163238912.0`)
- `switch_matchmaking_start` / `switch_matchmaking_stop`
- `switch_matchmaking_session_create` -> `MatchmakeExtension` `0x6D/0x26` (`CreateMatchmakeSessionWithParam`), created with `OpenParticipation = false`
- `switch_matchmaking_session_open_participation` -> `0x6D/0x02` (`OpenParticipation`)
- `switch_matchmaking_session_close_participation` -> `0x6D/0x01` (`CloseParticipation`)
- `switch_matchmaking_session_update_description` -> `0x6D/0x2C` (`UpdateMatchmakeSessionPart`, flags `0x0400` Description)
- `switch_matchmaking_session_find` -> `0x6D/0x34` (`BrowseMatchmakeSessionNoHolderNoResultRange`), populating `MatchmakeSessionSearchCriteria` with `GameMode`, `MatchmakeSystemType`, `VacantOnly = true`, `VacantParticipants = 1`, `ExcludeLocked = true`
- `switch_matchmaking_session_join` -> `0x6D/0x27` (`JoinMatchmakeSessionWithParam`), expecting the full `Session` echo (`JoinEchoSession`), 32-byte `SessionKey` (`FinalizeCreateSession`), and participant recap (`JoinRecapParticipate`)
- `switch_matchmaking_session_autojoin` -> `0x6D/0x28` (`AutoMatchmakeWithParamPostpone`, Quickplay), with `MatchmakeSessionSearchCriteria` (`GameMode`, `MatchmakeSystemType`, `VacantOnly = true`, `ExcludeLocked = true`)
- `switch_matchmaking_session_leave` -> `MatchMakingExt` `0x32/0x01` (`EndParticipation`) / `MatchMaking` `0x15/0x02`
- `nn::friends::GetProfileList` (resolved via `nx-baas`)

### System types & lobby policies

`SetMatchmakeSystemType` (`main.nso` `0x1824b08`) maps the GameMaker matchmaking visibility argument to NEX fields:

| Visibility | `MatchmakeSystemType` | `ParticipationPolicy` | Server handling |
| --- | --- | --- | --- |
| Public / Global (Custom & Quickplay) | `1` | `95` (`0x5F`) | Browsable on `0x6D/0x34` with matching `GameMode` & `MatchmakeSystemType=1`; Quickplay (`g.auto`) surfaced in `PublicLobbies()` |
| Friends Only | `2` | `98` (`0x62`) | Visible on `0x6D/0x34` (`MatchmakeSystemType=2`) and joinable on `0x6D/0x27` only by owner and recorded friends (`Env.IsFriend`); excluded from Quickplay auto-match and `PublicLobbies()` |
| Private | other | `96` (`0x60`) | Restricted to owner; excluded from Quickplay auto-match and `PublicLobbies()` |

Password-protected lobbies use `RORRNXExt.nro` inline keyboard input and lobby description updates (`0x6D/0x2C`, flags `0x0400`) with in-game P2P password verification.

### Online leaderboards

`switch_leaderboard_{get_scores,post_score,post_common_data}` are compiled into the stock GameMaker Switch runner binary but have **zero GML references** in Risk of Rain Returns. Providence Trials scores are stored strictly in local save data (`TrialsGameBoardSaveData`). `Ranking`/`Ranking2`/`MatchmakeReferee`/`DataStore` remain registered as no-op/stub handlers for safety.

## Server configuration & Rewards

In `cmd/switch-nexd/main.go`:

- `MatchModeAttribute = true` isolates Quickplay (`0x6D/0x28`) from Custom Lobbies (`0x6D/0x26`)
- `HoldForOpening = 4 * time.Second` converges simultaneous Quickplay searchers while the host finishes NAT setup and calls `OpenParticipation`
- `FindByParticipant = true` enables friend gathering lookup on `0x6D/0x33`
- `FinalizeCreateSession`, `JoinEchoSession`, `JoinRecapParticipate` enable full 2–4 player Pia 5.19 P2P mesh setup
- `WatchRoRRModeSessions` emits OpenPak Rewards metrics (`rorr_quickplay_sessions`, `rorr_friends_sessions`, `rorr_squad_sessions`) alongside `game_sessions.risk-of-rain-returns`
