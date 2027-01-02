// Command switch-nexd serves every Switch-era NEX title on the switch-nex
// lineage: one process, one TLS listener per endpoint (auth on the title's
// port base, secure on base+1) and an HTTP GET /healthz on base+2 (which also
// answers the internal voice-chat gathering lookup, see voice.go).
//
// Auth endpoint: TicketGranting 0x0A — LoginEx (0x02) and
// ValidateAndRequestTicketWithParam (0x06, the NEX 4.4+ path) both answered
// with the wire-verified ValidateAndRequestTicketResult (result.go, SPEC.md).
//
// Secure endpoint: the protocol set each title was measured using against the
// measured servers, implemented in ./protocols with response
// behaviour matched title for title (docs/parity.md). Unimplemented
// methods answer Core::NotImplemented and are logged — the game tells us the
// backlog.
//
// MHGU (22120) is deliberately absent: it is the one Switch-era NEX title
// speaking raw PRUDP over UDP with kerberos v0 tickets (3DS lineage under an
// AArch64 shim) — a different transport this lineage does not provide, so it
// stays on its nex-go container (MIGRATION.md).
package main

import (
	"crypto/sha512"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/openpak/switch-nex/internal/connectivity"
	"github.com/openpak/switch-nex/internal/mk8dstore"
	"github.com/openpak/switch-nex/internal/smm2store"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	accountv1 "github.com/openpak/account-api/openpak/account/v1"
	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// title is one served game: its port block and the protocol behaviour matched
// to the measured server (provenance per field in docs/parity.md).
type title struct {
	name string
	base int
	// accessKey is the title's PRUDP access key (a public constant baked
	// into each game binary). Empty = CONNECT signatures are not verified.
	accessKey string

	env func(e *protocols.Env) // per-title behaviour overrides
}

var titles = []title{
	{"castle-crashers-remastered", 23060, "", func(e *protocols.Env) {
		// NEX 4.6.3 MM/R2/VS; ID/key from the client's login call.
		// The initial matchmaking profile still needs a retail-game trace.
		// Static provenance and deployment: docs/nex-first-batch.md.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia() // bare NEX virtual sockets; no Pia SDK
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		e.Ranking2 = true
	}},
	{"nobody-saves-the-world", 23070, "", func(e *protocols.Env) {
		// NEX 4.6.6 MM/VS; same-call ID/key pair, docs/nex-first-batch.md.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"pico-park", 23080, "", func(e *protocols.Env) {
		// NEX 4.6.2 MM/VS; ID/key share the client's login config.
		// docs/nex-first-batch.md records the instruction addresses.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		// The console joins with 0x1E JoinMatchmakeSessionEx, whose IDL
		// reply is the session key as a Buffer: every previous shape (bare
		// bool, full session, either notification pairing, silence) was
		// rejected game-side in under two seconds with no follow-up, which
		// is exactly what a strict client does with an unparseable reply.
		// 0x27 WithParam joins genuinely take the session (Golf's private
		// rooms), so the echo stays for that path.
		e.JoinEchoSession = true
		// Muted join pushes while the reply shape is under test: the pushes
		// are seated silently until a clean two-console run decides.
		e.JoinMutePushes = true
	}},
	{"monopoly", 23090, "", func(e *protocols.Env) {
		// Monopoly for Nintendo Switch (01007430037F6000, update 1.0.5 /
		// content 327680, game server 2E041D00). NEX 4.3.1 with Pia 5.9.0;
		// the ID/key pair is a same-call pairing in the updated client
		// (key load at 0x560370, call at 0x560394). Static provenance and
		// deployment: docs/monopoly.md.
		//
		// The binary links MatchmakeExtension, Ranking, Ranking2,
		// MatchmakeReferee, DataStore, NATTraversal and SecureConnection,
		// so all of them are registered; which calls the game actually
		// makes is the first boot's NotImplemented log. Ubisoft's own
		// HTTPS (public-ubiservices.ubi.com: profiles, challenges,
		// leaderboards, events) is a separate backend and stays out of
		// scope for this NEX profile.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Ranking2 = true
		e.MatchmakeReferee = true
		e.DataStore = protocols.DSEmptyList
		// The session-lifecycle trio measured on every P2P title that
		// plays (create-time normalisation, full-session join echo,
		// participant recap). FinalizeParams stays off: nothing measured
		// says this title wants @SR/@GIR, and ACNH breaks with them.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"duck-game", 23100, "", func(e *protocols.Env) {
		// Duck Game (0100750001C70000, update 1.0.4 / content 262144).
		// NEX 4.6.2 with Pia 5.12.1, MM-only module set. Scaffold: the
		// game server ID and access key are still unknown. The 117 MB
		// main carries no ASCII key literal, no adrp-x3/movz-w2 login
		// pair and no key-like UTF-16 string; the auth hostname is
		// formatted at runtime from g%08x (g%08x-%%.s.n.srv.nintendo.net),
		// so the ID only exists as an integer constant. Static
		// provenance: docs/duck-game.md. The game server ID is
		// console-measured (`25E42700`, traced 2026-10-12) and routed;
		// the access key is still unknown, so CONNECT signatures go
		// unverified until a logged handshake verifies it.
		//
		// The binary links MatchmakeExtension, NATTraversal and
		// SecureConnection only (no Ranking, Ranking2, Referee or
		// DataStore), so only the matchmaking set is registered; which
		// calls the game actually makes is the first boot's
		// NotImplemented log.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		// The session-lifecycle trio measured on every P2P title that
		// plays (create-time normalisation, full-session join echo,
		// participant recap). The echo shape is provisional: a strict
		// reader rejects the bare boolean with 2306-0116, as
		// risk-of-rain-returns showed. FinalizeParams stays off:
		// nothing measured says this title wants @SR/@GIR, and ACNH
		// breaks with them.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"heroes-of-hammerwatch", 23110, "", func(e *protocols.Env) {
		// Heroes of Hammerwatch — Ultimate Edition (0100D2B00BC54000,
		// content 524288 current, game server 2075E100). NEX 4.6.3 with
		// Pia 5.24.0; the ID/key pair is adjacent-config evidence in the
		// updated client (ID built at 0x7c7d44/0x7c7d48 and stored at
		// [sp+0x60], key "" at 0xa615b3 loaded by adrp x1 at
		// 0x7c7d5c) — weaker than a same-call login pair. The SNI is
		// DNS-confirmed by the 2026-10-12 retail trace (g2075e100-lp1
		// dialled with a websocket upgrade) and the key is
		// CONNECT-verified by external probes; a real game's login
		// method, station shape and first RPCs still need the first
		// routed boot. Static provenance:
		// docs/heroes-of-hammerwatch.md.
		//
		// The binary links MatchmakeExtension with NATTraversal and
		// SecureConnection protocol strings; the Ranking hits are a
		// LAN/mesh job name and NEX DDL boilerplate, with no Ranking2,
		// Referee or DataStore — so only the matchmaking set is
		// registered; which calls the game actually makes is the first
		// boot's NotImplemented log. The auth hostname formats g%08x
		// at runtime, so the ID travels as an integer constant.
		e.StationScheme = "prudps"
		// Pia 5.24.0 is past the 5.19 cutover, so the modern type=0x0B
		// shape with Pa is the measured-era choice (Golf measured this
		// the same way on Pia 5.33.0).
		e.Pia = protocols.Pia519()
		e.Match = protocols.NewMatchmakingStore()
		// The session-lifecycle trio measured on every P2P title that
		// plays (create-time normalisation, full-session join echo,
		// participant recap). The echo shape is provisional: a strict
		// reader rejects the bare boolean with 2306-0116, as
		// risk-of-rain-returns showed. FinalizeParams stays off:
		// nothing measured says this title wants @SR/@GIR, and ACNH
		// breaks with them.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"full-metal-furies", 23120, "", func(e *protocols.Env) {
		// Full Metal Furies (010079300AD54000, game server 2C82EE00).
		// NEX 4.5.0 with Pia 5.11.3; the ID/key pair is adjacent-config
		// evidence in the available (outdated, content 131072) client:
		// the ID is built into w8 at 0x2d95c (movz #0xee00) / 0x2d960
		// (movk #0x2c82, lsl #16) and stored to the stack config slot
		// at 0x2d964, while the key "" (rodata 0x40a9f47) is
		// loaded by adrp x1 at 0x2d968 / add at 0x2d96c — the same
		// weaker class as heroes-of-hammerwatch, not a same-call login
		// pair. Console-measured 2026-10-13: Harbor and Switch logged
		// in proved (title 010079300AD54000, version 00050000) on the
		// derived SNI with no CONNECT failure, created/joined gid
		// 914033 and punched through (rtt=102ms). Static
		// provenance: docs/full-metal-furies.md.
		//
		// The binary links MatchmakeExtension with NATTraversal and
		// SecureConnection protocol strings only. The Ranking hits are
		// the LanMakeHostCandidateRanking LAN/mesh job name, with no
		// Ranking/Ranking2 client, Referee, DataStore, Utility or
		// MessageDelivery — so only the matchmaking set is registered;
		// which calls the game actually makes is the first boot's
		// NotImplemented log. The auth hostname formats g%08x at
		// runtime, so the ID travels as an integer constant.
		e.StationScheme = "prudps"
		// Pia 5.11.3 predates the 5.19 cutover, so the pre-5.19 legacy
		// shape (type=3, no Pa) is the measured-era choice.
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		// The session-lifecycle trio measured on every P2P title that
		// plays (create-time normalisation, full-session join echo,
		// participant recap). The echo shape is provisional: a strict
		// reader rejects the bare boolean with 2306-0116, as
		// risk-of-rain-returns showed. FinalizeParams stays off:
		// nothing measured says this title wants @SR/@GIR, and ACNH
		// breaks with them.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"tmnt-shredders-revenge", 23130, "", func(e *protocols.Env) {
		// TMNT: Shredder's Revenge (0100FE701475A000, update v589824,
		// game server 20A95200). NEX 4.6.6, no Pia; the ID/key pair is a
		// same-call login pairing (ID built in w1, key "" in x2,
		// 60 s timeout in w3). The SNI is console-confirmed: a retail
		// Switch dialled g20a95200-lp1 with a websocket upgrade on
		// 2026-10-24 and got 2306-0502 while it was unrouted.
		//
		// NEX carries the leaderboards only: the binary links Ranking2,
		// TicketGranting and SecureConnection clients and nothing else.
		// Online co-op runs on Epic Online Services (servers/eos).
		// Static provenance: docs/tmnt-shredders-revenge.md.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia() // no Pia SDK in this title
		e.Ranking2 = true
	}},
	{"pac-man-99", 23140, "", func(e *protocols.Env) {
		// PAC-MAN 99 (0100AD9012510000, update v131072, game server
		// 2E471600; both single literals in the main). NEX 4.6.5 with
		// MM/R2/UT and libeagle 2.0.5, no Pia: the SMB35 SDK generation,
		// so it starts from SMB35's profile. Nintendo closed the official
		// service on 2023-10-08; nothing here is retail-measured yet.
		// Matches run through the Eagle relay (PACMAN99_EAGLE_URL,
		// listener :23143). Feasibility: research nso-99-games.md.
		// Linked protocol clients (RTTI): TicketGranting, SecureConnection,
		// MatchMaking, MatchmakeExtension, Messaging, MessageDelivery,
		// Ranking2, Utility. Unlike SMB35 there is no MatchmakeReferee.
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking2 = true
		e.MessageDelivery = true
		e.Eagle = true
		unmeasuredEagleTitle(e, "PACMAN99")
		if e.IntegerSettings == nil {
			e.IntegerSettings = dynamicIntegerSettings(e, protocols.PacMan99IntegerSettingsForPopulation, protocols.PacMan99IntegerSettings)
		}
	}},
	{"tetris-99", 23150, "", func(e *protocols.Env) {
		// Tetris 99 (010040600C5CE000, update 2.6.0, game server
		// 23BDA200; both single literals in the main). NEX 4.6.9 with
		// MM/UT (no Ranking2), Pia 5.47 for local play, and libeagle
		// 2.6.1 over WebSocket on :23153. Its NEX 4.6.9
		// MessageDeliveryProtocolClient::DeliverMessage (0x1B/0x01)
		// registers a CallContext and waits for an empty RMC reply
		// (ProcessResponse dispatches method 0x8001), timing out with
		// Transport::Disconnected (2306-0332) if unanswered.
		// Linked protocol clients (RTTI): SMB35's set minus Ranking2.
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.MatchmakeReferee = true
		e.MessageDelivery = true
		e.MessageDeliveryAck = true
		e.Eagle = true
		unmeasuredEagleTitle(e, "TETRIS99")
		if e.IntegerSettings == nil {
			e.IntegerSettings = dynamicIntegerSettings(e, protocols.Tetris99IntegerSettingsForPopulation, protocols.Tetris99IntegerSettings)
		}
	}},
	{"rivals-of-aether", 23160, "", func(e *protocols.Env) {
		// Rivals of Aether (0100D2700DE7C000, update v655360, game server
		// 0x2A28FB00 = 707328768). GameMaker Studio 2 YYC runner (7.7.1.438),
		// NEX 4.6.4 with MM/R2/VS modules (no Pia banner). Direct same-call
		// provenance: gml_Script_switch_attempt_nex_login (0x225f7e0) passes
		// 707328768.0 (0x2A28FB00, f64 bytes 000000807d14c541 at 0x417cde8)
		// and the access key string (0x417cd95) to switch_gameserver_login_user
		// (0x39bea50) -> NgsFacade::Login (0x3a9b2f0, timeout 60000 ms).
		// Static provenance: docs/rivals-of-aether.md.
		// Runtime/DNS confirmation still needs the first routed boot
		// (derived SNI g2a28fb00-lp1.s.n.srv.nintendo.net).
		//
		// Verified active protocols: NATTraversal (0x03),
		// Matchmaking/MatchmakeProtocol2 (0x15/0x32), MatchmakeExtension
		// (0x6D: 0x26/0x27/0x28/0x34), Ranking2 (0x7A: 0x01/0x03/0x05).
		// MatchmakeReferee and Ranking v1 are not instantiated or called.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking2 = true
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"lethal-league-blaze", 23170, "", func(e *protocols.Env) {
		// Lethal League Blaze (01003AB00983C000, update v196608
		// 01003AB00983C800, game server 0x21117E00). Unity 2017.4.17f1
		// IL2CPP (metadata v24.1), NEX 4.6.3 (NEX_MM-4_6_3) + Pia 5.20.0
		// (PiaNex-5_20_0-forNEX-4_6_3) on current v196608; obsolete base v0
		// (1.14) shipped NEX 4.6.2 + Pia 5.14.0. Same-struct construction in
		// PiaSettings::GetInternetInitSettings (0x10cfb80): ID materialized
		// into w21 at 0x10cfc28/0x10cfc2c and stored at [x19+0x1c] (0x10cfc50),
		// access key string from literal slot 0x33461f0 (-> 0x35afb70) stored
		// at [x19+0x20]. Supply access key at runtime via env/config.
		// Static provenance: docs/lethal-league-blaze.md.
		//
		// Verified active protocols: NATTraversal (0x03), TicketGranting
		// (0x0A: 0x03, 0x06; LoginEx 0x02 not linked), SecureConnection
		// (0x0B), Notification (0x0E), MatchMaking (0x15), MatchMakingExt
		// (0x32), NintendoNotification (0x64), MatchmakeExtension (0x6D).
		// No DataStore, Ranking, Ranking2, or MatchmakeReferee (verified
		// absent from ProtocolClient RTTI).
		// Update v196608 ships Pia 5.20.0 (past the 5.19 cutover); verify
		// on first routed boot if any console runs unpatched v0.
		// KFindFriendHosts / MME 0x33 FindMatchmakeSessionByParticipant is
		// compiled in; enable FindByParticipant once confirmed on a
		// two-console friend join.
		e.StationScheme = "prudps"
		e.Pia = protocols.Pia519()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"astroneer", 23180, "", func(e *protocols.Env) {
		// Astroneer (0100E63013E60000, game server 2EE4D000 =
		// 787480576). UE4 project Astro; NEX statically linked
		// (~4.6.5, UNCONFIRMED, no version banner in the
		// binary). The pair is cooked config, read from
		// [/Script/SwitchRuntimeSettings.SwitchRuntimeSettings]
		// (GameServerId at code ref 0xfe3d20,
		// GameServerAccessKey at REDACTED_ADDR in the update main,
		// build 35DD08..): GameServerId=2EE4D000 and
		// GameServerAccessKey="", identical in the
		// base v0 and update v2293760 BaseSwitchEngine.ini.
		// The paks were first thought AES-encrypted; they are
		// fully plaintext (0 encrypted entries, index-SHA1
		// verified) — zlib had been mistaken for ciphertext.
		// This entry replaces the openpak_astro_key
		// patched-client profile (empty key, fixed SNI ga57):
		// unpatched consoles now work, and the patch set is
		// superseded (switch-patcher removes it; the ga57
		// router is retired for g2ee4d000-lp1).
		// Static provenance: docs/astroneer.md. Runtime
		// confirmation still needs the first routed boot
		// (derived SNI g2ee4d000-lp1).
		//
		// The binary links Authentication, SecureConnection,
		// MatchMaking (+Ext), MatchmakeExtension, NATTraversal
		// (+Relay), Ranking2, TicketGranting, Notification,
		// Dns, Http, NATCheck, Health and Monitoring (no
		// DataStore, Utility, Messaging or Subscriber); only
		// the matchmaking set is registered until the first
		// boot's NotImplemented log shows what the game
		// actually calls. No Pia version measured, so the
		// pre-5.19 legacy shape is the measured-era choice.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		// Console-measured 2026-10-27 (two Switches, hosting works both
		// ways): the friend lookup is 0x6D/0x33
		// FindMatchmakeSessionByParticipant, and with the flag off we
		// answered an empty list, so the joiner never received a
		// gathering id and sent no join at all. Same shape as the
		// risk-of-rain-2 friend-join fix.
		e.FindByParticipant = true
	}},
	{"grounded", 23240, "", func(e *protocols.Env) {
		// Grounded (01006F301AE9C000, game server 46D0AE00 =
		// 1188081152). UE4 project Maine; OnlineSubsystemSwitch
		// connects to NEX (g46d0ae00-lp1.s.n.srv.nintendo.net)
		// on boot and uses NEX MatchmakeExtension gatherings
		// when Crossplay is disabled, while gameplay traffic
		// runs over PlayFab Party (DB8C6). Access key is loaded
		// at runtime via NEX_ACCESS_KEY_GROUNDED /
		// NEX_ACCESS_KEYS_FILE.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		e.FindByParticipant = true
	}},
	{"minecraft-legends", 23250, "", func(e *protocols.Env) {
		// Minecraft Legends (01007C6012CC8000, update v720896 /
		// 1.18.19068.0, game server 21222200 = 555885056). Bedrock
		// engine (Badger) connects to NEX
		// (g21222200-lp1.s.n.srv.nintendo.net) on boot alongside
		// PlayFab (1401D), Xbox Live (1639060910 / MPSD), and
		// minecraft-services.net (NetherNet WebRTC). Access key is
		// loaded at runtime via NEX_ACCESS_KEY_MINECRAFT_LEGENDS /
		// NEX_ACCESS_KEYS_FILE.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		e.FindByParticipant = true
		e.MessageDelivery = true
		e.MessageDeliveryAck = true
	}},
	{"nidhogg-2", 23230, "", func(e *protocols.Env) {
		// Nidhogg 2 (0100C8700B0B6000, game server 28DDB000
		// = 685617152). GameMaker Studio 2 runner, NEX
		// 4.5.0 with MM/VS modules. The pair shares the
		// GameMaker login literal pool, duplicated across
		// two data segments: "" at fileoff
		// 0xebf093 and 0xecaa9d beside the SWITCH NET login
		// strings, with the double 685617152.0 at 0xebf148
		// and 0xecab20 respectively — the only two
		// occurrences of each, pairing the same values
		// twice. Same-pool evidence, one step below
		// same-call construction. Static provenance:
		// docs/nidhogg-2.md. Runtime/DNS confirmation
		// still needs the first routed boot (derived SNI
		// g28ddb000-lp1).
		//
		// The binary links MatchmakeReferee DDL and secure
		// PRUDP (prudp:/ and prudps:/ schemes); the
		// matchmaking set plus the referee flag is
		// registered until the first boot's NotImplemented
		// log shows what the game actually calls. NEX 4.5.0
		// predates the 5.19 cutover by a distance, so the
		// pre-5.19 legacy shape is the measured-era choice.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.MatchmakeReferee = true
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"mario-party-superstars", 22110, "", func(e *protocols.Env) {
		// Simultaneous searches must wait for the first host to publish its NAT station.
		e.HoldForOpening = 8 * time.Second
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.SanitizeDetailFind = true // FindByGatheringIDDetail strips SessionKey/UserPassword
		// Binary-verified on v0 main.nso (01006FE013472000):
		// - CreateMatchmakeSessionWithParam (0x6D/0x26, 0xc22118 -> 0xc26750) and
		//   JoinMatchmakeSessionWithParam (0x6D/0x27, 0xc22300 -> 0xc26858) use the
		//   exact same MatchmakeSession response deserializer as AutoMatchmake
		//   (0x6D/0x28, 0xc21f30 -> 0xc26960). Answering 0x6D/0x27 with a bare
		//   Bool(true) fails NEX deserialization with Core::InvalidArgument
		//   (2306-0116) on friend-room, Room ID, and invite joins (openpak/prds#780).
		// - NexMatchJoinSessionJob::WaitNotification (0xc01ae0) waits up to 10 s
		//   for NotifyParticipate (3001) on the joiner after 0x6D/0x27 succeeds;
		//   JoinRecapParticipate pushes 3001 to the joiner and recaps existing
		//   participants (matching AutoMatchmake).
		// - FinalizeCreateSession mints the 32-byte SessionKey and stamps
		//   StartedTime on 0x6D/0x26 while leaving Attributes/MatchmakeParam
		//   untouched (FinalizeParams stays false).
		// - MatchModeAttribute keeps Worldwide random searches (GameMode=1) from
		//   matching into open Friend/Private rooms (GameMode=0x6xxx).
		// - FindByParticipant serves 0x6D/0x33 friend-room discovery.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		e.MatchModeAttribute = true
		e.FindByParticipant = true
		// The game's own six built-in values unless the deploy overrides them.
		e.IntegerSettings = protocols.MPSIntegerSettings
		if os.Getenv("MPS_INTEGER_SETTINGS") != "" {
			e.IntegerSettings = envIntegerSettings("MPS_INTEGER_SETTINGS")
		}
		e.Ranking = true
		e.DataStore = protocols.DSEmptyList
	}},
	{"mario-golf-super-rush", 22130, "", func(e *protocols.Env) {
		e.StationScheme = "prudps"
		// The measured server's Golf profile is the MODERN shape — its own
		// GOLF_LEGACY_PIA defaults to 0, and the legacy type=0x03 is the
		// opt-in. We had the two the wrong way round, so Golf's public
		// station went back type=3 with no Pa while a Pia 5.19+ title
		// expects type=0x0B and a Pa to punch toward. The era-guess the
		// measured server made is now measured: Ryujinx reports Golf linking
		// Pia 5.33.0, well past the 5.19 cutover.
		e.Pia = protocols.Pia519()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		// Ranked Speed and Standard queues share every server field except
		// the search criteria's primary option: without this both modes seat
		// one lobby (2026-09-21, console).
		e.MatchModeAttribute = true
		// The explicit-join family answers the full session, as MK8D and
		// Clubhouse need. Golf's ranked path joins through auto-match, which
		// already echoes the session — this changes nothing there; it covers
		// explicit joins (friend/private rooms) only.
		e.JoinEchoSession = true
		// The measured server normalises EVERY session it creates, for every title.
		// Without it Golf's lobby went back keyless, with a participation count
		// of one while two players stood in it: both sides punched through to
		// each other, neither ever started, and each gave up after ~60 s
		// (2026-09-20).
		e.FinalizeCreateSession = true
		// FinalizeParams stays ON for Golf, unlike the bring-up default: Golf's
		// ranked lobbies were console-measured working with @SR/@GIR stamped
		// (2026-10-09 sweep, a full 3-hole round), and its private-room joiner
		// parsed the joined session cleanly. Only ACNH is known to reject them.
		e.FinalizeParams = true
		// Private rooms join explicitly (room code -> 0x6D.0x27), which without
		// this pushes only 3001 to the host and 122000 to the joiner. The joiner
		// never hears the host is there, sits exactly 10 s, sends
		// EndParticipation and shows "Unable to enter the room." (sweep
		// 2026-10-10, gid 581211). Ranked already got the recap: auto-match
		// always sends it.
		e.JoinRecapParticipate = true
	}},
	{"arms", 22140, "", func(e *protocols.Env) {
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSStub
		// Binary-verified on ARMS v5.5.1 (arms.elf):
		// - Separate GameMode per queue: 1/101/1001/1101 Party Match, 2 Ranked Match,
		//   3 Friends, 11/111/1011/1111 Party Crash. MatchModeAttribute keeps queues
		//   isolated so Ranked/Party/Party Crash players never cross-match.
		// - FindByParticipant (0x6D/0x33) serves Friends lobby discovery; ARMS does
		//   not call it during boot.
		e.MatchModeAttribute = true
		e.FindByParticipant = true
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		if e.IntegerSettings == nil {
			e.IntegerSettings = e.ArmsIntegerSettings
		}
	}},
	{"mario-kart-8-deluxe", 22150, "", func(e *protocols.Env) {
		// SecureStream is selected by the station scheme. Advertising prudp
		// while requiring tickets made the retail client send empty CONNECT
		// (production canary, 2026-10-13), before endpoint registration.
		e.StationScheme = "prudps"
		e.Match = protocols.NewMatchmakingStore()
		// A created session goes back occupied by its host, keyed and
		// timestamped: a session with no key and nobody in it is not one a
		// console can start P2P on.
		e.FinalizeCreateSession = true
		e.FinalizeParams = true
		// The join family answers the full session, not a bool: the joiner
		// parses the answer as the MatchmakeSession it is joining and builds
		// its P2P mesh from the echoed pre-join count and session key. A bare
		// bool leaves it nothing to parse — observed as the joiner hanging up
		// two seconds after a room join (2026-09-17).
		// The private joiner waits for the existing roster before starting Pia.
		e.JoinRecapParticipate = true
		e.JoinEchoSession = true
		e.Ranking = true
		// Isolate GameMode (Race/Battle/Tournament) and Attribs[0] (tournament ID)
		// so tournament queues (gameMode=5) never land in Worldwide/Battle rooms
		// or other tournaments (openpak/prds#587).
		e.MatchModeAttribute = true
	}},
	{"super-mario-bros-35", 22160, "", func(e *protocols.Env) {
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.MatchModeAttribute = true // isolate 35-Player Battle (10000) and Special Battles (20000+id)
		e.Ranking2 = true
		e.MatchmakeReferee = true
		e.MessageDelivery = true
		e.Eagle = true
		e.SourceKeyBytes = 16 // 16-byte source key attested for this title
		e.IntegerSettings = dynamicIntegerSettings(e, protocols.SMB35IntegerSettingsForPopulation, protocols.SMB35IntegerSettings)
		if os.Getenv("SMB35_INTEGER_SETTINGS") != "" {
			e.IntegerSettings = envIntegerSettings("SMB35_INTEGER_SETTINGS")
		}
	}},
	{"mario-tennis-aces", 22170, "", func(e *protocols.Env) {
		// Mario Tennis Aces (0100BDE00862A000, update 3.1.1): NEX 4.3.5 with
		// Pia 5.9.6 (the SDK banners in its main NSO, not the 5.19 the parity
		// table guessed). The public station stays the 5.19 shape: it is what
		// the measured server served this title, and the punch is measured working.
		e.Match = protocols.NewMatchmakingStore()
		e.ForceOpenParticipation = true // sessions arrive closed; two searchers deadlock
		// The measured server this title was measured working against normalises
		// every session it creates: host counted, a 32-byte session key, the
		// start time, attributes padded to 6, @SR/@GIR stamped. Without it the
		// session kept whatever count and key the creating client sent, and a
		// join only added one to that count: matchmaking, the punch and the Pia
		// mesh all completed, then both consoles sat on the match loading screen
		// with no call and no error (2026-10-11, a real Switch and Harbor on
		// the ROG 3, gid 741123 and 741124, both roles). Every title that
		// plays peer-to-peer here has this; Tennis was one of five without.
		e.FinalizeCreateSession = true
		e.FinalizeParams = true
		// Friend joins ("join a friend's game") take the explicit-join path:
		// the full session echoed, and the recap so the joiner learns who is
		// already there.
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		e.Ranking = true
		e.DataStore = protocols.DSEmptyList
	}},
	{"animal-crossing-new-horizons", 22180, "", func(e *protocols.Env) {
		// prudps, not prudp: ACNH builds its secure station with the
		// secure scheme, and on prudp its CONNECT arrives empty and the
		// title dies when Pia needs the session (platforms/switch/games/switch-nex provenance).
		e.StationScheme = "prudps"
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSStub
		// The one title that uses find-by-participant for real: island visits
		// resolve through it, and it needs the session key in the answer.
		e.FindByParticipant = true
		// A created island goes back occupied by its host, keyed and
		// timestamped, and joins answer the full session: without a
		// session key the visitor has nothing to start P2P with, and the
		// Dodo-code browse result is unusable (2026-09-21, NMT18 visit).
		// FinalizeParams too: the measured server stamps @SR/@GIR on every ACNH
		// island and its Dodo-code visits work. v0.2.36 dropped them for
		// ACNH blaming a 2306-0116 on a Dodo-code browse result, but that
		// 0116 was the ResultRange prefix on the 0x34 answer (fixed in
		// v0.2.37): with a correctly parsed, code-matched, open island and
		// no params, the visitor still says "no island I can take you to"
		// (console-measured 2026-09-22, code 0JJJK).
		e.FinalizeCreateSession = true
		e.FinalizeParams = true
		e.JoinEchoSession = true
		// The visitor waits for the join recap (Participate per existing
		// participant) before it will build its mesh; see the flag.
		e.JoinRecapParticipate = true
	}},
	{"luigis-mansion-3", 22190, "", func(e *protocols.Env) {
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Presence = true // 0x79 station/presence stub
		// Not console-measured for this title: applied from the pattern that held
		// on every Switch NEX title actually tested on 2026-09-25 (Risk of Rain,
		// Risk of Rain Returns, Streets of Rage 4). Nothing here was ever measured
		// working WITHOUT them -- this title has simply never been on a console.
		// FinalizeParams stays off (it breaks ACNH).
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"mario-strikers-battle-league", 22300, "", func(e *protocols.Env) {
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSEmptyList
		// Its Pia interrogates five protocols at boot and each one needs the
		// right answer SHAPE (protocols/strikers.go).
		e.StrikersInit = true
	}},
	{"minecraft", 22310, "", func(e *protocols.Env) {
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		// Not console-measured for this title: applied from the pattern that held
		// on every Switch NEX title actually tested on 2026-09-25 (Risk of Rain,
		// Risk of Rain Returns, Streets of Rage 4). Nothing here was ever measured
		// working WITHOUT them -- this title has simply never been on a console.
		// FinalizeParams stays off (it breaks ACNH).
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"splatoon-2", 22320, "", func(e *protocols.Env) {
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSEmptySuccess
		e.FindByParticipant = true
		e.MatchModeAttribute = true
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"super-mario-maker-2", 22330, "", func(e *protocols.Env) {
		// prudps: on prudp the console completes the handshake and then sends
		// an EMPTY CONNECT, no ticket, and SMM2 dies at matchmaking (the
		// measured server's measured note, platforms/switch/games/switch-nex SMM2 provenance).
		e.StationScheme = "prudps"
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSSMM2
		// Course World reads index 0 (keys 0..37) at login to gate Endless
		// difficulties, Multiplayer Versus/Co-op/Friends, RTT thresholds, and
		// Super Worlds (verified against v3.0.3 exefs/main).
		e.IntegerSettings = dynamicIntegerSettings(e, protocols.SMM2IntegerSettingsForPopulation, protocols.SMM2IntegerSettings)
		if os.Getenv("SMM2_INTEGER_SETTINGS") != "" {
			e.IntegerSettings = envIntegerSettings("SMM2_INTEGER_SETTINGS")
		}
		// Verified against v3.0.3 exefs/main:
		// - Play with Friends (State::cFriendFindMatchReady -> cFindParticipantMatchReady)
		//   discovers friends' GameMode=3 rooms via 0x6D/0x33 FindMatchmakeSessionByParticipant.
		//   SMM2 never calls 0x6D/0x33 at boot.
		// - AutoMatchmake uses GameMode/Attribs[0] = 1 (Versus) and 11 (Co-op);
		//   MatchModeAttribute keeps those queues isolated and HoldForOpening lets
		//   simultaneous searchers converge while the first host opens participation.
		e.FindByParticipant = true
		e.MatchModeAttribute = true
		e.HoldForOpening = 4 * time.Second
		// Not console-measured for this title: applied from the pattern that held
		// on every Switch NEX title actually tested on 2026-09-25 (Risk of Rain,
		// Risk of Rain Returns, Streets of Rage 4). Nothing here was ever measured
		// working WITHOUT them -- this title has simply never been on a console.
		// FinalizeParams stays off (it breaks ACNH).
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"super-mario-odyssey", 22340, "", func(e *protocols.Env) {
		// No matchmaking: Odyssey has no lobby or P2P — Utility, Ranking and
		// DataStore only.
		e.StationScheme = "prudps"
		e.Ranking = true
		e.DataStore = protocols.DSBalloonErrors
	}},
	{"super-smash-bros-ultimate", 22350, "", func(e *protocols.Env) {
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSEmptyList
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		// Isolate Quickplay (0x6D/0x28, gameMode=1) from Battle Arenas (0x6D/0x26)
		// and serve Friends' Battle Arenas on 0x6D/0x33 (openpak/prds#720).
		e.MatchModeAttribute = true
		e.FindByParticipant = true
	}},
	{"speedrunners", 22360, "", func(e *protocols.Env) {
		// SpeedRunners (0100C8B00C4AE000, game server 0x2C186B00 =
		// 739797760). Unity 2018.3.10f1 IL2CPP (metadata v24.1),
		// NEX 4.6.3 with PiaNex 5.18.0; the ID/key pair is named
		// managed constants in Assets.Switch.SwitchOnline
		// (GAME_SERVER_ID = 739797760, GAME_SERVER_KEY), consumed in
		// InitFrameworkTask::Execute (ID built into w23 at
		// 0x34db7c/0x34db80, stored at [x21+0x1c]; key string object
		// at 0x3081E38 stored at [x21+0x20]) — same-call construction.
		// Static provenance: docs/speedrunners.md. Runtime/DNS
		// confirmation still needs the first routed boot (the game
		// gates online behind a linked Nintendo Account; Harbor
		// reaches that gate).
		//
		// Verified active protocols: NATTraversal (0x03),
		// Authentication (0x0A), SecureConnection (0x0B), Notification
		// (0x0E), MatchMaking (0x15), MatchMakingExt (0x32),
		// NintendoNotificationEvent (0x64), 6-attribute
		// MatchmakeExtension (0x6D), and Ranking v1 (0x70: 0x01
		// UploadScore, 0x04 UploadCommonData, 0x09 GetRanking).
		// Utility, DataStore, Subscriber and Ranking2 are linked in
		// NexPlugin with zero callers. Pia 5.18.0 predates the 5.19
		// cutover, so the pre-5.19 legacy shape is the measured-era
		// choice.
		e.StationScheme = "prudps"
		e.Pia = protocols.LegacyPia()
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"super-mario-3d-world-bowsers-fury", 22370, "", func(e *protocols.Env) {
		// Game server 2B306A00, key and NEX 4.6.4 read from our v1.2.2 dump
		// (Openpak/prds/switch-catalogue-prd.md). The delay and the pre-join
		// count are the measured server's measured matchmaking policy.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.JoinEchoSession = true
		e.ParticipateDelay = 100 * time.Millisecond
		// Listed-room joins (Online Play > Join Game, 0x6D.0x27) failed the
		// 2026-10-10 sweep with the bring-up notes' two signatures at once: the
		// join echo said count=0 (the created room counted nobody and carried no
		// session key) and the joiner, told only 122000 about itself, left
		// exactly 10 s later with "An error has occurred". FinalizeParams stays
		// off: nothing measured says this title wants @SR/@GIR.
		e.FinalizeCreateSession = true
		e.JoinRecapParticipate = true
	}},
	{"kirbys-dream-buffet", 22380, "", func(e *protocols.Env) {
		// Game server 25374500 and key read from our v0 dump; nothing measured
		// yet. Ranking2 and DataStore are the components the binary links —
		// the first boot's NotImplemented log is the real backlog.
		// prudps, not prudp: Kirby's NEX picks its secure transport by scheme,
		// and only SecureStream (prudps) sends the ticket in CONNECT. On prudp
		// it connects with an empty payload and the server has to guess the
		// PID (decompiled 2026-09-19: CanHandle 0x4f13dc vs 0x4bca70).
		e.StationScheme = "prudps"
		e.Match = protocols.NewMatchmakingStore()
		// No ForceOpenParticipation: the host opens its room itself once its NAT
		// check and station update are done (~2 s). Forced open, a joiner got in
		// first, fetched the host's pre-NAT station (port=1, CID=0) and probed
		// nothing until the host's 10 s lobby had closed (2618-0502, 2026-09-19).
		// Two players searching within those ~2 s each host their own room.
		// A joiner that got the host's room sat 10 s without asking for any
		// station, then left (EndParticipation): the room had no session key
		// for it to join with. Clubhouse's create-time normalisation mints one.
		// Two players searching in that window used to host a room each
		// (2026-10-11, 37 ms apart); the second search now waits for the first
		// room to open, up to 4 s, and joins it.
		e.HoldForOpening = 4 * time.Second
		e.FinalizeCreateSession = true
		e.FinalizeParams = true
		e.Ranking2 = true
		e.DataStore = protocols.DSEmptyList
	}},
	{"gang-beasts", 22390, "", func(e *protocols.Env) {
		// Gang Beasts (0100D58012E12000, update 0100D58012E12800,
		// game server 0x2F56A000 = 794206208).
		// Base v0: Unity 2020.3.5f1 IL2CPP (metadata v27), NEX 4.6.5
		// with PiaNex 5.36.0-forNEX-4_6_5; retains NintendoLobby (NEX)
		// plus Coatsink matchmaker (no UGS).
		// Update v1.28.1 (v786432): Unity 2021.3.33f1 IL2CPP (metadata
		// v29), NEX 4.6.7 with PiaNex 5.45.0; online lobbies/matchmaking
		// migrated to Unity Gaming Services (NintendoUnityLobby) and NEX
		// is dormant for online play (NintendoLobby used for ldn:u LAN
		// only). Both builds carry NEX_SERVER_ID = 794206208 and
		// NEX_ACCESS_KEY in NintendoLobby (consumed natively in
		// InitialisePiaSettings at v1.28.1 0x2c4f9c0 storing
		// 0x2F56A000_0000C800 at [x26+0x14]).
		// Static provenance: docs/gang-beasts.md. Runtime/DNS
		// confirmation still needs a routed base-v0 boot; the
		// key-to-login link is provisional until a CONNECT verifies
		// it. LDN: LOCAL_COMMUNICATION_ID 72292340087201792,
		// wireless cryptokey "Boneloaf_GangBeasts_WirelessCryptoKey".
		//
		// Linked NEX protocols: MatchMaking+Ext/MatchmakeExtension,
		// NATTraversal+Relay, Notification, SecureConnection,
		// TicketGranting, AccountManagement and HealthService (no
		// Ranking, DataStore, Subscriber, Utility, Shop or Messaging).
		// Pia 5.36.0+ is past the 5.19 cutover, so the modern type=0x0B
		// shape is the measured-era choice.
		e.StationScheme = "prudps"
		e.Pia = protocols.Pia519()
		e.Match = protocols.NewMatchmakingStore()
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
	}},
	{"clubhouse-games-51", 22870, "", func(e *protocols.Env) {
		// Clubhouse Games: 51 Worldwide Classics (010047700D540000, game
		// server 2035BB00). Account setup runs DataStore before matchmaking;
		// sessions arrive closed, so two searchers each host and never match —
		// the same open-participation fix as Mario Tennis Aces, plus the
		// create-time normalisation and full-session join answers.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.DataStore = protocols.DSClubhouse
		e.ForceOpenParticipation = true
		e.FinalizeCreateSession = true
		e.FinalizeParams = true
		e.JoinEchoSession = true
		// Friend lobbies use explicit join: recap the existing host to the
		// joiner. Without it the join succeeds but closes after ten seconds
		// before any peer-URL request (owner capture, 2026-10-13).
		e.JoinRecapParticipate = true
	}},
	{"risk-of-rain", 22890, "", func(e *protocols.Env) {
		// Risk of Rain (0100AAA00ACBE800, game server 29C91300, nnSdk 4.5.0).
		// Both values are read from the game's own RomFS config, not guessed:
		// nx/config.csv holds game_server_id 0x29C91300 and ngs_access_key
		// REDACTED_KEY (the binary's *game_server_id / *ngs_access_key defaults are
		// the NEX sample demo's 0x27851C01 / 12345678 and must not be used).
		// No Pia: this is bare NEX 4.5, ws/wss with prudp and prudps schemes.
		// It links MatchmakeExtension, Ranking, Ranking2, MatchmakeReferee,
		// DataStore, NATTraversal and SecureConnection; which of them it
		// actually calls is the first boot's NotImplemented log. Not
		// console-verified.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Ranking2 = true
		e.MatchmakeReferee = true
		e.DataStore = protocols.DSEmptyList
		// Console-measured 2026-09-25 (Eden hosting, Ryujinx joining): the
		// joiner takes the session, then 2 s later sends MatchMakingExt
		// EndParticipation without ever asking for participant URLs — the
		// ACNH shape. It only learns of itself from AddedToGathering (122000)
		// and never hears about the host, so the recap is what it waits on.
		e.JoinRecapParticipate = true
		// Console-measured 2026-09-25 (a real Switch and Ryujinx, same shape):
		// hosting creates the gathering and reports NAT, then the game dies
		// two seconds later -- its own log says `netgroup: OpenSocket` /
		// `Open failed` with NOT ONE socket call behind it, and it then calls
		// a method on the object Open never built. A failure decided before
		// any syscall is a parse of something already in hand, and the only
		// thing we hand it is its own registered station. This title has no
		// Pia at all, and we were advertising the 5.19 public shape
		// (type=0x0B plus Pa=) that its NEX 4.5 station parser predates.
		// Risk of Rain Returns is NEX 4.6 and takes that shape happily, which
		// is why it hosts on the same daemon. First user of LegacyPia.
		e.Pia = protocols.LegacyPia()
		// The legacy shape was correct and changed nothing: the host still dies
		// at the same instruction. Create is handled by identical code for both
		// Risk of Rain titles and Returns hosts fine from the same console, so
		// the only server-side lever left on this path is what the create
		// ANSWER contains. Clubhouse's normalisation is the one thing that
		// changes it: count the host as its own first participant, mint a
		// session key, stamp the start time. A host whose own session reports
		// zero participants is a candidate for the empty object the game then
		// calls a method on. Experiment, not a diagnosis -- if this does not
		// take, the next step is the title's own code at 0x184838.
		e.FinalizeCreateSession = true
		// That fixed the host: the Switch now creates a gathering and holds it,
		// and the guest log reads `netgroup: OpenSocket` with no `Open failed`
		// after it. The joiner then joined cleanly and sat 19 s doing nothing --
		// no GetParticipantsURLs, no probe request -- before giving up and
		// creating its own session. Same shape Risk of Rain Returns was measured
		// with on 0x6D.0x27: the bare Bool(true) is one byte where the client
		// reads a whole session.
		e.JoinEchoSession = true
	}},
	{"streets-of-rage-4", 22880, "", func(e *protocols.Env) {
		// Streets of Rage 4 (0100EC9010258000, game server 27C90000, NEX 4.6.3,
		// Pia 5.26.2). Key read from our v0 dump, next to the game's network
		// strings. The binary links NAT traversal and the notification
		// protocols only: no Ranking, no DataStore.
		e.Match = protocols.NewMatchmakingStore()
		// Console-measured 2026-09-25, and predicted before it was measured:
		// this title was the only served matchmaking title left reporting
		// `behaviour: none` in -dump, so it had to fail the way Risk of Rain
		// and Risk of Rain Returns did. It does -- 2306-0116 on join. Same
		// pair, same reasons: createSession otherwise leaves ParticipationCount
		// at 0 with an empty SessionKey, and the join family answers a bare
		// Bool(true) where the client parses a whole session.
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		// Console-measured 2026-09-25, after the two above: the join now
		// succeeds (gid=451565, count=1, no more 2306-0116) and the joiner then
		// sits exactly 10 s, sends EndParticipation and shows "Connection was
		// lost". It had been told only AddedToGathering (122000) about itself and
		// nothing about the host. That ten-seconds-then-EndParticipation signature
		// is the one ACNH was measured with.
		e.JoinRecapParticipate = true
	}},
	{"risk-of-rain-returns", 23000, "", func(e *protocols.Env) {
		// Risk of Rain Returns (0100D1801A0F4000, game server 45559E00). The
		// game server id is console-measured, not guessed: the title resolves
		// g45559e00-lp1.s.n.srv.nintendo.net and nothing else, on three
		// separate attempts in one Ryujinx run (2026-09-25). It is NEX despite
		// the GameMaker runner exporting the whole switch_npln_* API — the
		// runner links both stacks and this title picks NEX, and it never asks
		// for a t-*-lp1 NPLN tenant.
		//
		// Access key unknown, and empty on purpose. Unlike Risk of Rain it
		// ships no nx/config.csv (its RomFS has none), the key is not in
		// game.win, and no 8-hex string sits in main/subsdk0/subsdk1/sdk, so
		// it is built as an ARM64 immediate. Empty means CONNECT signatures go
		// unverified, which costs nothing here: the server never signs its own
		// CONNECT-Ack, so the client has nothing of ours to check. Recovering
		// it later is a brute force over one logged handshake — the signature
		// is HMAC-MD5(md5(key), md5(key) || connSig) over 32 bytes.
		//
		// Same protocol set as Risk of Rain, read from the binary:
		// MatchmakeExtension, Ranking, Ranking2, MatchmakeReferee, DataStore,
		// NATTraversal, SecureConnection. The game drives switch_matchmaking_*
		// and switch_leaderboard_{get_scores,post_score,post_common_data}.
		// It calls session_open_participation / session_close_participation
		// itself, so participation is left alone rather than forced open.
		// Console-verified playable 2026-09-25: Ryujinx hosted gid=450172 and a
		// real Switch joined it, count=1, session held. Zero NotImplemented
		// across every run -- Ranking, Ranking2, MatchmakeReferee and DataStore
		// stay registered but were never called.
		//
		// Binary-verified on v1.0.3 (0100D1801A0F4000, main.nso):
		// - GML calls switch_gameserver_login_user (0x45559E00) and
		//   switch_matchmaking_{start,stop,session_create (0x6D/0x26),
		//   session_find (0x6D/0x34), session_join (0x6D/0x27),
		//   session_autojoin (0x6D/0x28), session_leave,
		//   session_open_participation (0x6D/0x02),
		//   session_close_participation (0x6D/0x01),
		//   session_update_description (0x6D/0x2C flags=0x400)}.
		// - switch_leaderboard_* is linked into the stock GameMaker runner but
		//   has zero GML callers (Providence Trials scores are local save data).
		// - SetMatchmakeSystemType (0x1824b08) maps Global=1 -> policy 95 and
		//   Friends=2 -> policy 98. MatchModeAttribute + rorrBrowse isolate
		//   Quickplay vs Custom Lobbies and Public vs Friends' Lobbies, and
		//   HoldForOpening converges simultaneous Quickplay searchers while the
		//   host finishes NAT check and calls OpenParticipation.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Ranking2 = true
		e.MatchmakeReferee = true
		e.DataStore = protocols.DSEmptyList
		e.MatchModeAttribute = true
		e.FindByParticipant = true
		e.HoldForOpening = 4 * time.Second
		// Console-measured 2026-09-25 (Ryujinx hosting, Eden joining): the
		// host's lobby is browsable and the joiner finds it, then JoinMatchmakeSession
		// (0x6D.0x27) fails on screen with 2306-0116 -- Core::InvalidArgument,
		// a parse rejection, not a timeout. The bare Bool(true) we answered is
		// one byte where the client reads a whole session, the same shift ACNH
		// documents for the same code. Echo the session back instead.
		e.JoinEchoSession = true
		// Console-measured 2026-09-25 (Switch and Ryujinx, either side hosting):
		// with the join answer fixed, a quick lobby showed two players to the
		// host and counted down, while the joiner's screen stayed empty. The
		// Pia punch is not the problem -- tcpdump caught the probe and its
		// reply crossing the LAN in both directions, three attempts, each one
		// succeeding and then going quiet. What the joiner never received is
		// the game-level participant list: the default pairing tells everyone
		// already in the gathering about the joiner, and tells the joiner only
		// about itself (AddedToGathering). The recap is the same cure
		// risk-of-rain needed, for the same reason.
		e.JoinRecapParticipate = true
		// The recap alone was not enough: the joiner heard about the host and
		// still timed out, and the join echo logged count=0. ParticipationCount
		// is only ever set to 1 (the host) in finalizeCreatedSession, and
		// createSession never generates the 32-byte SessionKey either, so a
		// title that leaves this off hands its joiner a session reporting
		// nobody in it and carrying no key. ACNH's provenance records Pia
		// using that key to seed the P2P session before JOIN -- which matches
		// what the wire showed here: the probe and its reply cross the LAN
		// fine, three times, and nothing follows them.
		//
		// FinalizeParams stays false, so this returns before touching
		// attributes or the param map: foreign keys and padded attributes are
		// what broke ACNH with 2306-0116, and this title reads strictly.
		e.FinalizeCreateSession = true
	}},
	{"dont-starve-together", 23050, "", func(e *protocols.Env) {
		// Don't Starve Together (010090100E334000 v1.29.0, game server
		// 251BB200, NEX 4.6.7, Pia 5.45.0). Neither value is guessed: the
		// title's own nxInternetStartup passes the game server id in w2
		// (mov #0xb200 / movk #0x251b) right beside the literal access key
		// "" at main.nso 0x227dc4, in the call that logs
		// "nxInternetStartup: Performing NGS login...".
		//
		// This is half of a two-stack title. Klei's own HTTPS (platforms/switch/games/klei)
		// carries the account and the server browser; NEX carries the session
		// and NAT traversal. The game's order is Klei login -> TokenPurpose ->
		// NGS login -> start NAT session -> create the RakNet server, and the
		// failure the player sees when any of it is missing is the same one:
		// "Server failed to start".
		//
		// It links MatchmakeExtension, NATTraversal, SecureConnection, Ranking,
		// Ranking2, MatchmakeReferee, DataStore and Utility. Which of them it
		// actually calls is the first boot's NotImplemented log. Pia 5.45 is
		// well past 5.19, so the default station shape is the right one.
		// Not console-verified.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Ranking2 = true
		e.MatchmakeReferee = true
		e.DataStore = protocols.DSEmptyList
		// The pattern that held on every Switch NEX title actually measured on
		// 2026-09-25 (Risk of Rain, Risk of Rain Returns, Streets of Rage 4).
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		// Console-measured 2026-09-28. Everything above was already in place and
		// the host still never built a transport: it creates the gathering, is
		// told about its own Participate, starts both shards -- and then each
		// shard reports "no available shard [Master|Caves] connected" forever,
		// with NO socket call behind it. DST's RakNet on Switch is backed by
		// Pia (the binary links the whole nn::pia::transport stack), so a shard
		// link that never opens is a netgroup that never opened.
		//
		// That is the Risk of Rain failure with the crash filed off: "Pia will
		// not build a netgroup from" a session it does not accept -- and what
		// we hand DST is a session the measured server would never emit.
		//
		// The measured server normalises EVERY created session, for every title,
		// by padding attributes to 6 and stamping `@SR`=true and `@GIR`=3. Here
		// that half is behind FinalizeParams, off for titles with no measured
		// behaviour -- so DST's Pia was reading a session with short attributes
		// and neither param. A Pia that reads attribute[5] off the end, or looks
		// for a param that is not there, fails exactly the way this does: before
		// any syscall. ACNH is the one title known to break WITH `@GIR`, and it
		// is not a Pia 5.45 title.
		e.FinalizeParams = true
		// The other half of that normalisation. The measured server gates `State = 1`
		// (open/active) and defaults it off, for discoverability rather than for
		// Pia -- but DST already sets OpenParticipation itself, so the only thing
		// this changes for it is the state flag and the user password, and a
		// session its host never sees marked active is the remaining difference.
		e.ForceOpenParticipation = true
	}},
	{"risk-of-rain-2", 23040, "", func(e *protocols.Env) {
		// Risk of Rain 2 (010076D00E4BA000, update v1.4.1, NEX 4.6.7 + Pia
		// 5.45.0 — Unity IL2CPP, Mirror networking over Pia).
		//
		// Game server 2855FF00, CONSOLE-MEASURED 2026-09-25: the title resolves
		// g2855ff00-lp1.s.n.srv.nintendo.net and nothing else, on a real Switch
		// and on Ryujinx alike. This corrects a static guess of 23C34600 that
		// cost a boot — see the changelog. 2855FF00 is not in main.bin AT ALL:
		// not as a little-endian word, not as ASCII, not as a movz/movk pair at
		// any distance, and not in global-metadata.dat either. gsid.py could
		// not have found it, and every candidate it did offer was wrong. For a
		// Unity title, boot it and read the DNS line first; the static scan is
		// for titles that keep the id in the NSO.
		//
		// Access key REDACTED_KEY is a STATIC GUESS AND PROBABLY WRONG. It is the
		// only 8-char hex-shaped literal in global-metadata.dat, but it sits in
		// a long alphabetical run of 32-char Unity asset GUIDs, so "hex-shaped
		// literal" does not distinguish an access key from an asset id here —
		// and the game server id, found by the same kind of reasoning, did not
		// survive the console. A wrong key is cheap and self-announcing: the
		// CONNECT frame fails its signature check and prudplite logs
		// `CONNECT bad signature got=… want=…`. If that appears, empty the key
		// — signatures then go unverified, which is how risk-of-rain-returns
		// runs and plays — and the logged signature is enough to recover the
		// real key offline, since it is
		// HMAC-MD5(md5(key), md5(key) || connSig) over 32 bytes.
		//
		// Protocols from the SDK banners the binary carries: NEX_MM, NEX_RK,
		// NEX_R2, NEX_DS, NEX_UT, NEX_SS, NEX_CO. No NEX_MR, so no
		// MatchmakeReferee — unlike the two Risk of Rain titles. Pia 5.45 is
		// well past 5.19, so the default public station shape is right.
		// Nothing about the session lifecycle is measured yet, so no
		// JoinEchoSession / recap / finalize: those were each a response to a
		// specific console symptom in the other two titles, and guessing them
		// here would change what the first boot means.
		e.Match = protocols.NewMatchmakingStore()
		e.Ranking = true
		e.Ranking2 = true
		e.DataStore = protocols.DSEmptyList
		// Session-lifecycle flags requested by the title's author (openpak-55)
		// 2026-09-25, on the evidence from the other titles rather than from this
		// one: FinalizeCreateSession + JoinEchoSession are 4-for-4 tonight and the
		// recap 4-for-4 with them. Neither affects what the first boot is for here
		// -- gsid 23C34600 and key REDACTED_KEY are settled at DNS and handshake time,
		// nowhere near matchmaking. FinalizeParams stays off (it breaks ACNH).
		e.FinalizeCreateSession = true
		e.JoinEchoSession = true
		e.JoinRecapParticipate = true
		// Console-measured 2026-09-25 (a real Switch as Leia and Ryujinx as
		// tobagin, both directions): hosting works -- login, register, create,
		// NAT and OpenParticipation all succeed -- but "join your friend's
		// game" finds nothing. The friend lookup is MatchmakeExtension 0x33,
		// FindMatchmakeSessionByParticipant, and each client sends its friends'
		// real PIDs in it (Leia asked for tobagin's 0xAAAAAAAAAAAA0001 and
		// tobagin for Leia's 0xAAAAAAAAAAAA0002, each alongside a third
		// friend). With FindByParticipant off we answered an empty list to
		// both, so neither ever received a gathering id to join.
		e.FindByParticipant = true
		// NOT ForceOpenParticipation, and the two-rooms-on-quickplay report is
		// measured as a race rather than a server fault: this title creates its
		// session closed and opens it itself about two seconds later, once the
		// NAT check and station update are done (0x6D.0x02 OpenParticipation
		// arrived at 21:40:26 for a gid created at 21:40:24). autoMatchmake only
		// considers Match.open(), so two players who both press quickplay
		// inside that window each create their own room -- exactly what the log
		// shows (451906 at :24, 451907 at :26, neither open yet). Kirby's Dream
		// Buffet measured the cost of forcing it open anyway: a joiner gets in
		// before the host's station update and probes a port=1 placeholder
		// (2618-0502). The second search waits for the first room to open.
		e.HoldForOpening = 4 * time.Second
	}},
}

// dumpTitles prints each title's configuration as newService resolves it, so
// what every game needs can be checked against one list.
func dumpTitles() {
	for _, t := range titles {
		e := protocols.NewEnv(t.name, *stationAddress, t.base)
		if t.env != nil {
			t.env(e)
		}
		pia := "5.19 (type 0x0B, Pa)"
		if !e.Pia.SetPa {
			pia = "legacy (type 0x03, no Pa)"
		}
		var behaviour []string
		for _, f := range []struct {
			on   bool
			name string
		}{
			{e.IntegerSettings != nil, "IntegerSettings table"},
			{e.ForceOpenParticipation, "ForceOpenParticipation"},
			{e.FindByParticipant, "FindByParticipant"},
			{e.SanitizeDetailFind, "SanitizeDetailFind"},
			{e.FinalizeCreateSession, "FinalizeCreateSession"},
			{e.FinalizeParams, "FinalizeParams"},
			{e.MatchModeAttribute, "MatchModeAttribute"},
			{e.JoinEchoSession, "JoinEchoSession"},
			{e.JoinRecapParticipate, "JoinRecapParticipate"},
			{e.JoinMutePushes, "JoinMutePushes"},
			{e.StrikersInit, "StrikersInit"},
			{e.HoldForOpening > 0, "HoldForOpening " + e.HoldForOpening.String()},
			{e.ParticipateDelay > 0, "ParticipateDelay " + e.ParticipateDelay.String()},
		} {
			if f.on {
				behaviour = append(behaviour, f.name)
			}
		}
		if len(behaviour) == 0 {
			behaviour = []string{"none"}
		}
		fmt.Printf("## %s\n", t.name)
		fmt.Printf("- ports: auth %d, secure %d, healthz %d\n", t.base, t.base+1, t.base+2)
		fmt.Printf("- access key: %s\n", t.accessKey)
		fmt.Printf("- station URL: %s\n", e.SecureStationURL())
		fmt.Printf("- source key: %d bytes\n", e.SourceKeyBytes)
		fmt.Printf("- Pia: %s\n", pia)
		fmt.Printf("- DataStore: %s\n", e.DataStore)
		fmt.Printf("- behaviour: %s\n", strings.Join(behaviour, ", "))
		fmt.Printf("- protocols: %s\n\n", strings.Join(protocols.Served(e), ", "))
	}
}

// securePassword is every title's secure-account kerberos password. Both the
// auth endpoint (ticket encryption) and the secure endpoint (ticket
// decryption) derive their key from it, so any value works as long as it is
// the same on both sides.
const securePassword = "openpak-switch-nex-secure"

var (
	stationAddress  = flag.String("station-address", "145.241.199.19", "address carried in every station URL (raw IP; the console dials it without DNS)")
	certFile        = flag.String("cert", "/app/nex.pem", "TLS certificate (CN covers *.s.n.srv.nintendo.net)")
	keyFile         = flag.String("key", "/app/nex.key", "TLS key")
	only            = flag.String("only", "", "comma-separated title names to serve (default: all)")
	recallFile      = flag.String("recall-file", "", "file the address-to-PID reconnect table is persisted to (empty: memory only, lost on restart)")
	identityURL     = flag.String("identity-url", "", "nx-baas internal base URL; empty disables account resolution and every login is accepted on its unproven name")
	identityKey     = flag.String("identity-key", "", "shared key for the nx-baas internal API (X-Internal-Key)")
	requireIdentity = flag.Bool("require-identity", true, "refuse logins whose token cannot be proven, instead of falling back to the name (public mode; development-only probes pass -require-identity=false explicitly; NX_REQUIRE_IDENTITY env overrides)")
	allowTicketless = flag.Bool("allow-ticketless-recall", false, "legacy development only: allow ambiguous-by-address ticketless login recall; never enable with proven identities")
	dump            = flag.Bool("dump", false, "print every served title's resolved configuration and exit")
	loginExStruct   = flag.Bool("loginex-structured", false, "answer TicketGranting method 2 with the ValidateAndRequestTicketResult structure instead of the flat layout (see docs/login-shape-conflict.md)")
	honeypotBase    = flag.Int("honeypot-base", 0, "serve the NEX handshake honeypot on base/base+1/healthz base+2 (0: off; with no -only, serves only the honeypot; docs/honeypot.md)")
	honeypotLogPath = flag.String("honeypot-log", "", "append-only JSONL capture file for the honeypot (required with -honeypot-base)")
)

// orEnv prefers an explicitly given value, falling back to the environment.
func orEnv(given, envVar string) string {
	if given != "" {
		return given
	}
	return os.Getenv(envVar)
}

// applyRequireIdentityEnv lets the environment set the flag, the same shape
// as the identity URL/key (orEnv): a quadlet sets NX_REQUIRE_IDENTITY rather
// than editing an Exec line. Precedence matches orEnv — an explicit flag
// beats the environment, the environment beats the default — checked via
// flag.Visit because a bool flag cannot tell "set false" from "unset" by
// value alone. An unparseable value is fatal: silently running enforced (or
// not) on a typo is the failure this whole file exists to prevent.
func applyRequireIdentityEnv() {
	v := os.Getenv("NX_REQUIRE_IDENTITY")
	if v == "" {
		return
	}
	explicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "require-identity" {
			explicit = true
		}
	})
	if explicit {
		return
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		log.Fatalf("NX_REQUIRE_IDENTITY=%q does not parse as a bool", v)
	}
	*requireIdentity = b
}

// checkIdentityConfig is the fail-closed gate: enforcement with no resolver
// is a configuration error, not a mode. main refuses to start rather than
// serve a public listener that accepts every login on its unproven name.
func checkIdentityConfig(ids *identity, require bool) error {
	if require && !ids.enabled() {
		return fmt.Errorf("identity enforcement requested (-require-identity) with no resolver configured (-identity-url / NX_INTERNAL_URL): refusing to start")
	}
	return nil
}

// pidFor returns a stable NEX PID for a login username.
//
// ACNH (and potentially other titles with an out-of-band account id) logs in
// with its NUMERIC account id as the username — observed on the wire
// 2026-09-21 ("12297829382472990721", "12297829382472990722"). A numeric
// username IS the principal: hashing it (below) mints a second, unrelated
// identity, and anything that resolves by id — FindMatchmakeSessionBy-
// Participant island visits included — looks for the number the game knows
// and never finds the hash. So a username that parses as a nonzero uint64
// is used verbatim; only opaque names fall back to the hash.
func pidFor(username string) uint64 {
	if id, err := strconv.ParseUint(username, 10, 64); err == nil && id != 0 {
		return id
	}
	h := sha512.Sum512_256([]byte("openpak-switch-nex-pid:" + username))
	return 0x6C000000 | uint64(binary.BigEndian.Uint32(h[:4])&0x00FFFFFF)
}

func main() {
	flag.Parse()
	applyRequireIdentityEnv()
	applyAccessKeysEnv()
	if *dump {
		dumpTitles()
		return
	}
	log.SetFlags(log.LstdFlags | log.LUTC)
	exitOnSignal(os.Exit)
	connectivityClient, err := connectivity.FromEnvironment()
	if err != nil {
		log.Fatal("invalid shared connectivity configuration")
	}
	if connectivityClient != nil {
		log.Print("shared connectivity enabled for Switch NEX endpoint leases")
	}

	nxURL := orEnv(*identityURL, "NX_INTERNAL_URL")
	nxKey := orEnv(*identityKey, "NX_INTERNAL_KEY")
	if nxKey == "" {
		nxKey = strings.TrimSpace(os.Getenv("NX_BAAS_INTERNAL_KEY"))
	}
	cert, err := loadTLSCertWithCA(*certFile, *keyFile, nxURL, nxKey)
	if err != nil {
		log.Fatalf("cert: %v", err)
	}
	// Switch NEX clients negotiate legacy TLS (nn::ssl); the Go default
	// minimum of 1.2 rejects their ClientHello outright.
	tlsCfg := &tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS10,
	}

	want := map[string]bool{}
	if *only != "" {
		for _, n := range splitCSV(*only) {
			want[n] = true
		}
	}

	// A day covers a whole play session: a console re-CONNECTs to the secure
	// port repeatedly without replaying the full auth, so a short window
	// refuses legitimate players mid-session.
	recall := newRecall(24*time.Hour, *recallFile)
	// The reconnect table goes to Postgres when there is one; a title that needs the database
	// refuses to start in configureScores, so a failure here only keeps the file.
	if st, err := scoreStore(); err == nil {
		key := *only
		if key == "" {
			key = "_all"
		}
		recall.useStore(st, key)
	} else {
		log.Printf("recall: no database (%v); keeping %q", err, *recallFile)
	}

	// The key is a secret, so the environment is the better home for it: a
	// command-line flag shows up in ps for every user on the box. Flags still
	// win when given, which keeps a one-off run easy to drive.
	ids := newIdentity(
		orEnv(*identityURL, "NX_INTERNAL_URL"),
		orEnv(*identityKey, "NX_INTERNAL_KEY"),
	)
	// Fail closed: enforcement with no resolver is a misconfiguration, and
	// starting anyway would serve a public listener that proves nothing.
	if err := checkIdentityConfig(ids, *requireIdentity); err != nil {
		log.Fatal(err)
	}
	switch {
	case !ids.enabled():
		log.Printf("identity: DISABLED — every login is accepted on its unproven name, and nx-baas never sees the player")
	case *requireIdentity:
		log.Printf("identity: enforcing — a login whose token does not prove is refused")
	default:
		// The RESOLVED url, not the flag: the value usually arrives by
		// environment, and a startup line that reports where it is resolving
		// is worthless if it reports the wrong place.
		log.Printf("identity: resolving against %s, falling back to the login name when a token does not prove", ids.url)
	}

	voice := &voiceIndex{ids: ids}
	// Account erasure (card #120): DELETE /internal/accounts/{id}/data on each healthz listener.
	erase := &eraser{key: os.Getenv("ACCOUNT_ERASE_KEY"), ids: ids, voice: voice, recal: recall, score: scoreStore}
	var counts accountv1.SessionsClient
	if conn := newCoreConnFromEnv(); conn != nil {
		erase.core = coreLinks{accountv1.NewLinksClient(conn)}
		counts = accountv1.NewSessionsClient(conn)
	}
	if *honeypotBase > 0 {
		if *honeypotLogPath == "" {
			log.Fatal("honeypot: -honeypot-log is required with -honeypot-base")
		}
		if err := serveHoneypot(*honeypotBase, *honeypotLogPath, tlsCfg, *stationAddress, voice); err != nil {
			log.Fatal(err)
		}
	}
	// With no -only the honeypot runs alone: its unit shares the host
	// network with the title units, so serving every title here too would
	// collide on every port. Name titles explicitly to run both (local).
	honeypotOnly := *honeypotBase > 0 && *only == ""
	for _, t := range titles {
		if honeypotOnly {
			break
		}
		if len(want) > 0 && !want[t.name] {
			continue
		}
		svc := newService(t, *stationAddress, recall, ids)
		svc.env.Connectivity = connectivityClient
		if t.name == "minecraft" {
			if raw, ok := os.LookupEnv("MINECRAFT_BRIDGE_PAIR"); ok {
				if err := configureMinecraftPair(svc.env, raw, *requireIdentity && !*allowTicketless); err != nil {
					log.Fatal(err)
				}
			}
		}
		if err := configureNativeProbe(svc.env, os.Getenv("SWITCH_NEX_NATIVE_PROBE")); err != nil {
			log.Fatal(err)
		}
		if svc.env.NativeProbe.Mode != 0 && os.Getenv("SWITCH_NEX_NATIVE_LISTEN") == "1" {
			if err := svc.env.StartNativeLab(); err != nil {
				log.Fatal(err)
			}
		}
		if err := configureNativeRelay(svc.env, t.base, *stationAddress); err != nil {
			log.Fatal(err)
		}
		if ms := sessionMetrics(t.name, svc.env); len(ms) > 0 {
			if svc.env.Rewards == nil {
				svc.env.Rewards = emit.FromEnv("switch-nex-" + t.name)
			}
			for _, m := range ms {
				svc.env.WatchSessions(m, protocols.SessionMin(), 20*time.Second)
			}
			if t.name == "arms" {
				svc.env.WatchArmsModeSessions(protocols.SessionMin(), 20*time.Second)
			}
			if t.name == "risk-of-rain-returns" {
				svc.env.WatchRoRRModeSessions(protocols.SessionMin(), 20*time.Second)
			}
		}
		configureScores(svc.env, t.base)
		if _, err := configureCoreDataStore(svc.env); err != nil {
			log.Fatalf("[%s] SWITCH_NEX_CORE_STORAGE=datastore: %v", t.name, err)
		}
		for _, n := range strings.Split(os.Getenv("SWITCH_NEX_TRACE_DATASTORE"), ",") {
			if strings.TrimSpace(n) == t.name {
				svc.env.DataStoreTrace = true
			}
		}
		if t.name == "super-mario-maker-2" {
			if svc.env.Rewards == nil {
				svc.env.Rewards = emit.FromEnv("switch-nex-" + t.name)
			}
			configureSMM2(svc.env, ids, erase.core)
		}
		if t.name == "mario-kart-8-deluxe" {
			configureMK8D(svc.env)
			if err := svc.configurePlayGroups(t, os.Getenv("MK8D_PLAY_GROUPS_FILE")); err != nil {
				log.Fatalf("[%s] play groups: %v", t.name, err)
			}
		}
		if t.name == "super-smash-bros-ultimate" {
			configureSmash(svc.env)
		}
		if os.Getenv("SWITCH_NEX_HARBOR_LAB_TITLE") == t.name && t.name != "" {
			if !*requireIdentity || !ids.enabled() || !svc.env.UseRelay || svc.env.RelayProbeOnly || svc.env.Eagle || connectivityClient == nil {
				log.Fatal("Harbor lab requires proven identity and verified relay mode")
			}
			port, err := strconv.ParseUint(os.Getenv("SWITCH_NEX_HARBOR_LAB_PORT"), 10, 16)
			if err != nil || port < 1024 {
				log.Fatal("invalid Harbor lab port")
			}
			ln, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", port))
			if err != nil {
				log.Fatal(err)
			}
			svc.env.HarborLab = true
			mux := http.NewServeMux()
			mux.HandleFunc("POST /v1/harbor/routes", svc.env.HarborPoll)
			server := &http.Server{Handler: mux, ReadTimeout: 2 * time.Second, WriteTimeout: 2 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 4096}
			go func() {
				if err := server.Serve(ln); err != nil {
					log.Printf("Harbor lab stopped: %v", err)
				}
			}()
		}
		svc.env.WatchVerifiedRelays()
		if err := configureEagle(svc.env, tlsCfg); err != nil {
			log.Fatalf("[%s] eagle setup: %v", t.name, err)
		}
		voice.add(svc.env)
		// healthz is bound whatever happens to the game ports: a title whose
		// listener failed answers 503 there, which says more than a refused
		// connection does. Every one of them also answers the voice lookup
		// for the whole process (voice.go).
		if st, ok := svc.env.SMM2.(*smm2store.Store); ok {
			erase.sm2 = st
			erase.sm2b, _ = svc.env.SMM2Blobs.(*smm2store.Blobs)
		}
		if st, ok := svc.env.MK8D.(*mk8dstore.Store); ok {
			erase.mk = st
			erase.mkb, _ = svc.env.MK8DBlobs.(*mk8dstore.Blobs)
		}
		svc.erase = erase
		serveHealth(fmt.Sprintf(":%d", t.base+2), svc, voice)

		authLn, err := listenTitle(fmt.Sprintf(":%d", t.base), tlsCfg.Clone())
		if err != nil {
			log.Printf("[%s] auth listen :%d: %v", t.name, t.base, err)
			continue
		}
		secureLn, err := listenTitle(fmt.Sprintf(":%d", t.base+1), tlsCfg.Clone())
		if err != nil {
			log.Printf("[%s] secure listen :%d: %v", t.name, t.base+1, err)
			// Half a title is no title: a login would hand out a secure
			// station nobody answers. Release the auth port too.
			authLn.Close()
			continue
		}
		log.Printf("[%s] serving auth :%d secure :%d healthz :%d", t.name, t.base, t.base+1, t.base+2)
		svc.serve(authLn, secureLn)
		if counts != nil && ids.enabled() && *requireIdentity && svc.secure.RequireTicket {
			go svc.reportPlayers(counts)
		}
	}

	select {} // serve forever
}

// service is one title's pair of endpoints plus the state they share. Built
// away from main so a test can drive the whole stack in process: the harness
// exercises the same construction production does, which is the only way an
// end-to-end assertion means anything.
type service struct {
	env       *protocols.Env
	targetKey []byte
	auth      *prudplite.Endpoint
	secure    *prudplite.Endpoint
	ids       *identity // nil in tests that build a service without one
	erase     *eraser   // account erasure route on healthz; nil: not served

	// base is the title's port block; healthz reports base and base+1.
	base int
	// authUp and secureUp are set once each endpoint is serving on a bound
	// listener. healthz is 200 only while both are.
	authUp, secureUp atomic.Bool
}

// newService wires one title: the auth endpoint that mints tickets and the
// secure endpoint that spends them, sharing the derived secure-account key.
func newService(t title, stationAddress string, recall *recall, ids *identity) *service {
	env := protocols.NewEnv(t.name, stationAddress, t.base)
	if t.env != nil {
		t.env(env)
	}
	configurePairRelay(env)
	if *loginExStruct {
		env.LoginExStructured = true
	}
	// Requiring ticket proof also requires advertising SecureStream. Keep
	// this invariant for every title, including profiles defaulting to prudp.
	if !*allowTicketless {
		env.StationScheme = "prudps"
	}
	targetKey := switchnex.DeriveKey([]byte(securePassword), env.SecurePID)

	s := &service{env: env, targetKey: targetKey, base: t.base, ids: ids}
	s.auth = &prudplite.Endpoint{
		Name:      t.name + "/auth",
		StreamID:  1,
		AccessKey: t.accessKey,
		OnRMC: func(c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
			start := time.Now()
			out := handleAuthRMC(ids, recall, env, targetKey, c, msg)
			logRMC(env.Name, "auth", msg, out, start)
			return out
		},
	}
	s.secure = &prudplite.Endpoint{
		Name:          t.name + "/secure",
		FragmentData:  t.name == "super-mario-maker-2" || t.name == "mario-kart-8-deluxe" || t.name == "super-smash-bros-ultimate",
		StreamID:      1,
		IsSecure:      true,
		AccessKey:     t.accessKey,
		KerberosKey:   targetKey,
		RequireTicket: !*allowTicketless,
		RecallPID: func(host string) (uint64, bool) {
			// A ticketless CONNECT inherits the PID of the one login it can
			// belong to. That is leniency, not authentication: the Lite
			// signature proves knowledge of the title's PUBLIC access key,
			// never identity.
			//
			// Harmless while every player is an unproven name. The moment
			// identities are real it is an account-takeover path for anyone
			// sharing a public address — a CGNAT range, or one household — so
			// once logins are enforced the ticket is the only way in.
			if *requireIdentity {
				log.Printf("[%s] secure: ticketless CONNECT from %s refused (identity enforced)", env.Name, redact.Tag(host))
				return 0, false
			}
			// Bound to its own login or refused, never "the title's latest
			// login": two consoles logging in to one title in the same second
			// were both handed the second one's account (sweep 2026-10-10,
			// MK8D). recall.go has the rules; no ids or addresses in the log.
			pid, how := recall.bind(env.Name, host)
			switch how {
			case bindAmbiguous:
				log.Printf("[%s] secure: ticketless CONNECT refused: more than one player it could be (only a ticket tells them apart)", env.Name)
				return 0, false
			case bindNone:
				return 0, false
			}
			log.Printf("[%s] secure: ticketless CONNECT bound to %s", env.Name, how)
			return pid, true
		},
		OnConnect: func(c *prudplite.Connection) {
			env.MinecraftNativeConnected(c.PID)
			log.Printf("[%s] secure: connected pid=%s cid=%d host=%s ticket=%t", env.Name, redact.Tag(c.PID), c.CID, redact.Tag(c.Host), len(c.SessionKey) > 0)
		},
		OnRMC: func(c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
			start := time.Now()
			out := protocols.Dispatch(env.ForPlayer(c.PID), c, msg)
			logRMC(env.Name, "secure", msg, out, start)
			return out
		},
		OnDisconnect: func(c *prudplite.Connection) {
			group := env.ForPlayer(c.PID)
			// If a newer secure connection for this PID is already live, do not
			// tear down its gatherings or NAT state when an older socket finishes
			// winding down.
			if c.PID != 0 {
				if cur, ok := s.secure.ConnectionByPID(c.PID); ok && cur != c {
					group.ReleaseConnectivity(c)
					return
				}
			}
			group.Disconnected(c.PID)
			if group.DataStore == protocols.DSSMM2 {
				group.EndSMM2Run(c)
			}
			group.ReleaseConnectivity(c)
		},
	}
	// The secure endpoint is also the path the server originates on:
	// notification events and NAT probe relays go back out over it.
	env.BindPush(s.secure)
	return s
}

// serve starts both endpoints on already-open listeners. Listen returns at
// once (it starts its own accept loop), so it runs inline: started in a
// goroutine, a Close straight after serve could find the endpoint not yet
// initialised and close a nil channel (TestHealthzFollowsTheListeners in CI).
func (s *service) serve(authLn, secureLn net.Listener) {
	s.auth.Listen(authLn)
	s.secure.Listen(secureLn)
	go s.ids.watchBans(s.secure)
	go s.watchFairPlay()
	s.authUp.Store(true)
	s.secureUp.Store(true)
}

// healthz answers GET /healthz in the platforms/switch/games/switch-nex shape:
// "ok <title> auth=<port>/<transport> secure=<port>/<transport>", 200 when
// both of the title's listeners are serving, otherwise 503 with the same line
// headed "down" and the listeners that are not up named at the end.
func (s *service) healthz(w http.ResponseWriter, _ *http.Request) {
	line := fmt.Sprintf("%s auth=%d/tls secure=%d/tls", s.env.Name, s.base, s.base+1)
	var down []string
	if !s.authUp.Load() {
		down = append(down, "auth")
	}
	if !s.secureUp.Load() {
		down = append(down, "secure")
	}
	if len(down) > 0 {
		w.WriteHeader(http.StatusServiceUnavailable)
		fmt.Fprintf(w, "down %s not listening: %s\n", line, strings.Join(down, ","))
		return
	}
	fmt.Fprintf(w, "ok %s\n", line)
}

// serveHealth binds s's healthz on addr (all interfaces, like the game ports)
// and serves it for the life of the process. A failed bind is logged, not
// fatal: the title's game ports matter more than its probe.
func serveHealth(addr string, s *service, voice *voiceIndex) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Printf("[%s] healthz listen %s: %v", s.env.Name, addr, err)
		return
	}
	srv := &http.Server{Handler: s.healthMux(voice), ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = srv.Serve(ln) }()
}

func (s *service) healthMux(voice *voiceIndex) *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /internal/network", s.networkStats)
	if s.env.Name == "splatoon-2" {
		mux.HandleFunc("GET /api/v1/fests.json", s.splatoon2Fests)
		mux.HandleFunc("GET /api/v1/league.json", s.splatoon2League)
		mux.HandleFunc("GET /api/v1/xpower.json", s.splatoon2XPower)
		mux.HandleFunc("GET /internal/v1/fests/{id}/participants", s.splatoon2FestParticipants)
		mux.HandleFunc("GET /internal/v1/s2/anemo/{pid}", s.splatoon2AnemoGet)
		mux.HandleFunc("PUT /internal/v1/s2/anemo/{pid}", s.splatoon2AnemoPut)
		mux.HandleFunc("DELETE /internal/v1/s2/anemo/{pid}", s.splatoon2AnemoDelete)
		mux.HandleFunc("GET /internal/v1/s2/playlogs/{pid}", s.splatoon2PlayLogsGet)
	}
	if s.env.Name == "arms" {
		s.registerArmsFestaRoutes(mux)
	}
	if s.env.Name == "tetris-99" {
		s.registerT99EventRoutes(mux)
	}
	if s.env.Name == "super-mario-bros-35" {
		s.registerSMB35EventRoutes(mux)
	}
	if voice != nil {
		if s.env.Name == "minecraft" {
			mux.HandleFunc("GET /internal/minecraft/gatherings", s.minecraftGatherings(voice.ids))
			host := s.minecraftPeer(voice.ids, true)
			mux.HandleFunc("PUT /internal/minecraft/host", host)
			mux.HandleFunc("DELETE /internal/minecraft/host", host)
			peer := s.minecraftPeer(voice.ids, false)
			mux.HandleFunc("PUT /internal/minecraft/peer", peer)
			mux.HandleFunc("DELETE /internal/minecraft/peer", peer)
		}
		mux.HandleFunc("GET /internal/voice/gathering", voice.gathering)
		mux.HandleFunc("GET /internal/community/lobbies", voice.lobbies)
	}
	s.erase.register(mux)
	return mux
}

func (s *service) splatoon2Fests(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=30")
	_ = json.NewEncoder(w).Encode(map[string]any{"game": "s2", "fests": s.env.FestivalViews()})
}

func (s *service) splatoon2League(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=30")
	var resolve func(uint64) string
	if s.ids != nil {
		resolve = s.ids.displayName
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"game": "s2", "leagues": s.env.LeagueViews(resolve)})
}

func (s *service) splatoon2XPower(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "public, max-age=30")
	_ = json.NewEncoder(w).Encode(map[string]any{"game": "s2", "xpowers": s.env.XPowerViews()})
}

// handleAuthRMC answers the auth-connection RMCs: TicketGranting 0x0A methods
// 0x02 (LoginEx, the Switch staple) and 0x06 (WithParam, the NEX 4.4+ path —
// the measured server measured method 6 as the live login path on 4.4+ titles).
// Method 0x02 returns the flat result body; method 0x06 wraps the same fields
// in a version-1 structure header.
func handleAuthRMC(ids *identity, recall *recall, env *protocols.Env, targetKey []byte, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	if msg.Protocol == 0x0A && (msg.MethodID == 0x01 || msg.MethodID == 0x02) {
		// Login (1) and LoginEx (2) take the same answer.
		return handleLoginEx(ids, recall, env, targetKey, c, msg, false)
	}
	if msg.Protocol == 0x0A && msg.MethodID == 0x06 {
		return handleLoginEx(ids, recall, env, targetKey, c, msg, true)
	}
	log.Printf("[%s] auth unimplemented proto=0x%X method=0x%X (%dB)", env.Name, msg.Protocol, msg.MethodID, len(msg.Body))
	return rmc.EncodeError(msg.Protocol, msg.CallID, rmc.ResultNotImplemented)
}

// resolveLogin turns a login into a principal id.
//
// With identity configured the BAAS token in the login's extra data is proved
// by nx-baas and its account's PID is what goes into the ticket — so the
// secure stage, which already recovers the PID from that ticket, becomes
// authenticated end to end with no further work.
//
// Without a resolver, or when a token will not prove and enforcement is off,
// the PID is derived from the login NAME. That name is an unverified claim:
// anyone who reaches this port can send any name and be issued a ticket for
// it. The fallback survives only for the isolated development mode
// (-require-identity=false with no resolver); public operation enforces by
// default and startup refuses the enforcing-without-resolver combination, so
// the fallback below it is unreachable there — and still refuses, in case.
// Every fallback use is logged precisely because it should not be permanent.
// The refusal code travels back with the failure rather than in shared state:
// logins from different consoles run concurrently, and a package-level variable
// would hand one console the reason another was refused.
func resolveLogin(ids *identity, env *protocols.Env, username string, in *rmc.Reader) (pid uint64, refusal uint32, ok bool) {
	if !ids.enabled() {
		if *requireIdentity {
			// Unreachable from main (startup refuses this combination), but
			// resolveLogin must not depend on that: enforcement without a
			// resolver refuses here too, non-retryable, instead of minting
			// a ticket for an unproven name.
			log.Printf("[%s] login refused: identity enforced with no resolver configured", env.Name)
			return 0, rmc.ResultAuthValidationFail, false
		}
		return pidFor(username), 0, true
	}

	token, found := authenticationToken(in)
	if !found {
		if *requireIdentity {
			log.Printf("[%s] login refused: no authentication token in the login", env.Name)
			return 0, rmc.ResultAuthTokenParse, false
		}
		log.Printf("[%s] login UNPROVEN (no token): falling back to the name", env.Name)
		pid = pidFor(username)
		env.SetAppVersion(pid, "")
		return pid, 0, true
	}

	ai, av := appClaims(token)
	p, err := ids.resolve(token)
	if err != nil {
		if errors.Is(err, errBanned) {
			// Refused whether or not identity is enforced: the name fallback
			// below would let a banned account straight back in.
			log.Printf("[%s] login refused: %v", env.Name, err)
			return 0, loginResultCode(err), false
		}
		if *requireIdentity {
			log.Printf("[%s] login refused: %v", env.Name, err)
			return 0, loginResultCode(err), false
		}
		log.Printf("[%s] login UNPROVEN (%v): falling back to the name", env.Name, err)
		pid = pidFor(username)
		env.SetAppVersion(pid, av)
		return pid, 0, true
	}
	pid = p.nexPID()
	// Latest version only. aauth already turns an old version away with
	// 2124-3001; a login that still arrives with one (a token cached from
	// before an update was published) gets NEX's own refusal, which carries
	// the same update-required dialog on the console (2306-0819).
	old, latest := ids.outdated(ai, av)
	if refusal := loginPolicy(env.Name, p.AccountID, ai, av, latest, old); refusal != 0 {
		return 0, refusal, false
	}
	if old {
		log.Printf("[%s] login refused: pid=%s title %s version %s is older than %s (ApplicationVersionIsOld)", env.Name, redact.Tag(pid), ai, av, latest)
		return 0, rmc.ResultAppVersionOld, false
	}
	env = env.ForPlayer(pid)
	env.RegisterHarborLogin(pid, token)
	env.SetFriends(pid, p.friendPIDs())
	env.SetAppVersion(pid, av)
	log.Printf("[%s] login pid=%s friends=%d title=%s version=%s", env.Name, redact.Tag(pid), len(p.Friends), ai, av)
	return pid, 0, true
}

// handleLoginEx mints the two-layer Switch v1 ticket and returns the login
// result. The two methods do NOT share a body: 0x02 is the flat LoginEx layout
// (retval, PID, ticket, RVConnectionData, message, source key) and 0x06 is the
// ValidateAndRequestTicketResult structure, which has no retval and carries the
// secure endpoint as a plain URL string plus the server time. Answering 0x06
// with the LoginEx layout wrapped in a header is rejected as an invalid
// argument.
func handleLoginEx(ids *identity, recall *recall, env *protocols.Env, targetKey []byte, c *prudplite.Connection, msg *rmc.RMCMessage, withStructHeader bool) []byte {
	in := rmc.NewReader(msg.Body)
	if withStructHeader {
		if _, _, err := in.StructHeader(); err != nil { // u8 version, u32 content length
			return rmc.EncodeError(msg.Protocol, msg.CallID, rmc.ResultInvalidArgument)
		}
		if _, err := in.U32(); err != nil { // PlatformType
			return rmc.EncodeError(msg.Protocol, msg.CallID, rmc.ResultInvalidArgument)
		}
	}
	username, _ := in.String()

	pid, refusal, ok := resolveLogin(ids, env, username, in)
	if !ok {
		env.Network.LoginFailed.Add(1)
		// The code matters: a retryable one for an account we simply do not
		// know puts the console in a refresh loop.
		return rmc.EncodeError(0x0A, msg.CallID, refusal)
	}

	sourceKey := make([]byte, env.SourceKeyBytes)
	if _, err := randomRead(sourceKey); err != nil {
		log.Printf("[%s] login: rand: %v", env.Name, err)
		return rmc.EncodeError(0x0A, msg.CallID, rmc.ResultInvalidArgument)
	}
	ticket, _, err := switchnex.Mint(sourceKey, pid, env.SecurePID, targetKey)
	if err != nil {
		log.Printf("[%s] login: mint: %v", env.Name, err)
		return rmc.EncodeError(0x0A, msg.CallID, rmc.ResultInvalidArgument)
	}

	url := env.SecureStationURL()
	now := switchnex.NowDateTime()
	// Method 6 always answers the structure. Method 6's shape is settled; the
	// method-2 shape is the one two lineages disagree about, so it is a
	// per-title switch rather than a constant.
	var body []byte
	if withStructHeader || env.LoginExStructured {
		body = switchnexTicketResult(env.Name, url, ticket, now, pid, sourceKey)
	} else {
		body = switchnexResult(env.Name, url, ticket, now, pid, sourceKey)
	}

	env.Network.LoginOK.Add(1)
	recall.noteLogin(env.Name, c.Host, pid)
	recall.rememberName(username, pid)
	log.Printf("[%s] login pid=%s url=%q ticket=%dB", env.Name, redact.Tag(pid), url, len(ticket))
	return rmc.EncodeSuccess(0x0A, msg.CallID, msg.MethodID, body)
}

// unmeasuredEagleTitle applies the box-side overrides of an Eagle title whose
// login has never been measured: <prefix>_SOURCE_KEY_BYTES (16, SMB35's
// measured size, by default; or 32) and <prefix>_INTEGER_SETTINGS (empty maps
// until the first boot names the index and keys the game reads).
func unmeasuredEagleTitle(e *protocols.Env, prefix string) {
	e.SourceKeyBytes = 16
	if n, err := strconv.Atoi(os.Getenv(prefix + "_SOURCE_KEY_BYTES")); err == nil && (n == 16 || n == 32) {
		e.SourceKeyBytes = n
	}
	if os.Getenv(prefix+"_INTEGER_SETTINGS") != "" {
		e.IntegerSettings = envIntegerSettings(prefix + "_INTEGER_SETTINGS")
	}
}

// dynamicTimersEnabled controls whether population-aware matchmaking timer
// schedules are used for supported titles (SMB35, Tetris 99, PAC-MAN 99, SMM2).
// Set SWITCH_NEX_DYNAMIC_TIMERS=0|false|no|off to revert to static high-activity tables.
func dynamicTimersEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("SWITCH_NEX_DYNAMIC_TIMERS"))) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

func dynamicIntegerSettings(
	e *protocols.Env,
	byPop func(index uint32, online int) (map[uint16]uint32, uint32),
	static func(index uint32) (map[uint16]uint32, uint32),
) func(uint32) (map[uint16]uint32, uint32) {
	return func(index uint32) (map[uint16]uint32, uint32) {
		if !dynamicTimersEnabled() {
			return static(index)
		}
		return byPop(index, e.OnlinePlayers())
	}
}

// envIntegerSettings parses "index:key=value;index:key=value;…" (negative
// values as two's-complement u32), the MPS settings override shape the old
// lineage served.
func envIntegerSettings(varName string) func(uint32) (map[uint16]uint32, uint32) {
	spec := os.Getenv(varName)
	tables := map[uint32]map[uint16]uint32{}
	if spec != "" {
		for _, entry := range strings.Split(spec, ";") {
			parts := strings.Split(strings.TrimSpace(entry), ":")
			if len(parts) != 2 {
				log.Printf("warning: %s: bad entry %q (want index:key=value)", varName, entry)
				continue
			}
			index, err := strconv.ParseUint(parts[0], 10, 32)
			if err != nil {
				log.Printf("warning: %s: bad index %q", varName, parts[0])
				continue
			}
			kv := strings.SplitN(parts[1], "=", 2)
			if len(kv) != 2 {
				log.Printf("warning: %s: bad key=value %q", varName, parts[1])
				continue
			}
			key, err := strconv.ParseUint(kv[0], 10, 16)
			if err != nil {
				log.Printf("warning: %s: bad key %q", varName, kv[0])
				continue
			}
			sval, err := strconv.ParseInt(kv[1], 10, 32)
			if err != nil {
				log.Printf("warning: %s: bad value %q", varName, kv[1])
				continue
			}
			if tables[uint32(index)] == nil {
				tables[uint32(index)] = map[uint16]uint32{}
			}
			tables[uint32(index)][uint16(key)] = uint32(sval)
		}
	}
	return func(index uint32) (map[uint16]uint32, uint32) {
		t, ok := tables[index]
		if !ok {
			return map[uint16]uint32{}, 0
		}
		return t, 0
	}
}

func splitCSV(s string) []string {
	var out []string
	cur := ""
	for _, r := range s + "," {
		if r == ',' {
			if cur != "" {
				out = append(out, cur)
			}
			cur = ""
			continue
		}
		cur += string(r)
	}
	return out
}

func randomRead(b []byte) (int, error) {
	f, err := os.Open("/dev/urandom")
	if err != nil {
		return 0, err
	}
	defer f.Close()
	return f.Read(b)
}

// logRMC writes one line per RMC call: title, stage, protocol, method, reply size and
// duration. Never the body, which carries tickets and player data.
func logRMC(title, stage string, msg *rmc.RMCMessage, reply []byte, start time.Time) {
	log.Printf("[%s] rmc stage=%s proto=0x%X method=0x%X reply=%dB ms=%d", title, stage, msg.Protocol, msg.MethodID, len(reply), time.Since(start).Milliseconds())
}

func titleAccessKeyEnvName(slug string) string {
	return "NEX_ACCESS_KEY_" + strings.ToUpper(strings.ReplaceAll(slug, "-", "_"))
}

func applyAccessKeysEnv() {
	m := map[string]string{}
	path := strings.TrimSpace(os.Getenv("NEX_ACCESS_KEYS_FILE"))
	if path == "" {
		path = "/data/access-keys.json"
	}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	for i := range titles {
		if v := strings.TrimSpace(os.Getenv(titleAccessKeyEnvName(titles[i].name))); v != "" {
			titles[i].accessKey = v
		} else if v := strings.TrimSpace(m[titles[i].name]); v != "" {
			titles[i].accessKey = v
		}
	}
}
