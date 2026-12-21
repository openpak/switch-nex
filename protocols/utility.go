// Utility (0x6E) — identity-adjacent odds and ends the games call during
// online bring-up.
//
//	0x01 AcquireNexUniqueID              -> u64 (the caller's PID)
//	0x02 AcquireNexUniqueIDWithPassword  -> UniqueIDInfo{u64 id, u64 password}
//	0x03 AssociateNexUniqueIDWithMyPrincipalID -> empty success
//	0x04, 0x06 unique-id association     -> empty success
//	0x05 GetAssociatedNexUniqueIDWithMyPrincipalID -> UniqueIDInfo
//	0x07 GetIntegerSettings(u32 index)   -> map<u16,u32>, ascending key order
//	0x08 GetStringSettings(u32 index)    -> map<u16,string> (empty)
//	0x09 AcquireTagId(list<u64>)         -> u64 (PID-derived; 0 -> 1)
//	0x0A UpdateCurrentUser               -> empty success
//
// The unique id is DERIVED from the PID, never allocated. A title asks for one
// the first time an account goes online and then keeps it locally, so it has to
// survive a restart and be the same number on the next session — a counter
// hands a returning account somebody else's id. The PID is already a stable
// per-account number we own, so it is the id.
//
// Methods 2 and 5 answer a structure, not a bare u64. An empty answer to 2 is
// what a fresh account gets, which is why it looks like "it works for most
// people" right up until a new player joins.
//
// GetIntegerSettings runs right after SecureConnection::Register; an answer the
// client cannot parse drops the connection about a second later, so the shape
// (u32 count first) is load-bearing — and so is the ORDER, because the client
// reads positions rather than keys.
package protocols

import (
	"log"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// writeUniqueIDInfo renders the UniqueIDInfo structure both 0x02 and 0x05
// answer: the id and the password a title stores alongside it. Nothing checks
// the password against a store — the id IS the account's PID and the account is
// already authenticated by its kerberos ticket before any of this runs — so it
// only has to be stable and to match what we hand out.
func writeUniqueIDInfo(pid uint64) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U64(pid)
		w.U64(pid ^ uniqueIDPasswordSalt)
	})
	return w.Bytes()
}

// uniqueIDPasswordSalt turns a unique id into its password.
const uniqueIDPasswordSalt uint64 = 0x4E45585F50574421

func utilityHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	// Smash overloads the generic tag/user methods (Utility protocol 0x6E).
	// Method 9 returns pre-Quickplay eligibility data (three uint32 fields),
	// method 10 returns the pre-Quickplay eligibility check (bool false allows
	// online battles; true or an empty/unparseable reply triggers the in-game
	// unstable network connection error), and method 11 is GetGameEvents.
	if env.Name == "super-smash-bros-ultimate" {
		switch msg.MethodID {
		case 9:
			w := rmc.NewWriter()
			w.StructOf(1, func(w *rmc.Writer) {
				w.U32(0)
				w.U32(0)
				w.U32(0)
			})
			return success(msg, w.Bytes())
		case 10:
			w := rmc.NewWriter()
			w.StructOf(0, func(w *rmc.Writer) {
				w.Bool(false)
				w.U32(0)
			})
			return success(msg, w.Bytes())
		case 11: // GetGameEvents
			return emptyList(msg)
		}
	}
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x01: // AcquireNexUniqueID -> u64
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U64(c.PID)
			return w.Bytes()
		}())

	case 0x02, 0x05: // AcquireNexUniqueIDWithPassword / GetAssociated… -> UniqueIDInfo
		// The same answer for both: our ids are derived, never allocated, so a
		// lookup cannot find anything an acquisition would not have returned,
		// and an account that never acquired one is not a miss.
		return success(msg, writeUniqueIDInfo(c.PID))

	case 0x03, 0x04, 0x06:
		// The title associates an id with its account. Ours are derived from
		// the PID, so the association is already true by construction and
		// there is nothing to record — but it still has to be acknowledged.
		return success(msg, nil)

	case 0x07: // GetIntegerSettings(u32) -> map<u16,u32>
		index, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		settings, errCode := map[uint16]uint32{}, uint32(0)
		if env.IntegerSettings != nil {
			settings, errCode = env.IntegerSettings(index)
		}
		// The index and the size of the answer are what a new title's first
		// boot needs to show: which table it asked for, and whether we had one.
		log.Printf("[%s] GetIntegerSettings index=%d keys=%d err=%#x", env.Name, index, len(settings), errCode)
		if errCode != 0 {
			return errorResp(msg, errCode)
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U16U32Map(settings)
			return w.Bytes()
		}())

	case 0x08: // GetStringSettings(u32) -> map<u16,string>
		return success(msg, writeU16StringMap(nil))

	case 0x09: // AcquireTagId(list<u64>) -> u64
		tag := uint64(1)
		if c.PID != 0 {
			tag = c.PID&0xFFFFFFFFFFFFFFF | 1
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U64(tag)
			return w.Bytes()
		}())

	case 0x0A: // UpdateCurrentUser -> empty
		return success(msg, nil)

	default:
		return notImplemented(env, msg)
	}
}

// notificationHandler serves NotificationService (0x0E): the client-side
// ProcessNotificationEvent acknowledgment.
func notificationHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	if msg.MethodID == 0x01 {
		return success(msg, nil)
	}
	return notImplemented(env, msg)
}

func writeU16StringMap(m map[uint16]string) []byte {
	w := rmc.NewWriter()
	w.List(len(m))
	for k, v := range m {
		w.U16(k)
		w.String(v)
	}
	return w.Bytes()
}

// SMB35IntegerSettings is SMB35's measured tuning table:
//   - index 0: lobby fill schedule (0..9), gameplay timers/tuning (10..15),
//     random matchmaking bucket max (16).
//   - index 10: Coin Ranking schedule (verified against SMB35 v1.0.2
//     CSceneRanking at 0x87168..0x871f4): key 0 = weekly season epoch
//     (2020-07-13 00:00:00 UTC Monday), key 1 = end timestamp (0 = ongoing),
//     key 2 = first valid season index (0 = allow up to 9 past weeks),
//     key 3 = score display ceiling (999999).
//   - any other index answers Core::InvalidArgument.
func SMB35IntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index == 10 {
		return map[uint16]uint32{
			0: SMB35CoinRankingEpoch,
			1: 0,
			2: 0,
			3: SMB35MaxSingleMatchCoins,
		}, 0
	}
	if index != 0 {
		return nil, rmc.ResultInvalidArgument
	}
	return map[uint16]uint32{
		0: 60, 1: 30, 2: 90, 3: 1, 4: 0, 5: 0, 6: 0, 7: 0, 8: 0, 9: 0,
		10: 5, 11: 3, 12: 1, 13: 30, 14: 30, 15: 180, 16: 0,
	}, 0
}

// PacMan99IntegerSettings is PAC-MAN 99's index-0 table: its lobby fill
// schedule. Read out of the client (update v131072): after GetIntegerSettings(0)
// the game checks that keys 0-9, 20 and 21 all exist, else it disconnects and
// drops back to the mode menu with no message (measured on Harbor 2026-10-24
// with an empty map). The keys are (seconds, players) pairs: once the lobby has
// waited settings[t] seconds, it starts with settings[n] players (0 = skip; the
// smallest reached so far wins, from 99). Pairs (0,1)..(8,9) are the public
// lobby, (20,21) the private one; the countdown shown is the largest t whose n
// is non-zero. Nintendo's own values were never captured (the service closed
// in 2023): these suit a small population, ending at two players.
func PacMan99IntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index != 0 {
		return map[uint16]uint32{}, 0
	}
	return map[uint16]uint32{
		0: 20, 1: 99,
		2: 40, 3: 50,
		4: 60, 5: 20,
		6: 80, 7: 8,
		8: 100, 9: 2,
		20: 60, 21: 2,
	}, 0
}

// Tetris99IntegerSettings is Tetris 99's index-0 table (read out of update
// 2.6.0 main.bin): immediately after GetIntegerSettings(0) the client verifies
// every key in its 30-entry table at 0xa1eafc..0xa1eb74 (0..9, 20..22, 30..32,
// 40..42, 50, 70..79) and shows 2-ARZNA-0008 if any key is missing. Private
// password lobbies also read keys 60 and 61 (0xa1eac0).
//
// In the lobby state machine (0x1c610 / 0x1b6ec / 0x1b9b0), the countdown runs
// from the largest seconds key with a non-zero player threshold down to 0 and
// clamps at 0; the gathering host never resets the timer and only starts the
// match once current_players >= min_players. Ending the schedule at min_players
// = 1 (key 9 = 1 public, key 61 = 1 private) lets a lone player launch a
// 99-player match filled with CPU opponents when the countdown hits 0 instead
// of stalling at 0 indefinitely.
//
//	0..9    public lobby fill schedule (seconds, min_players) pairs
//	20..22  garbage delay seconds per phase (built-in offline defaults: 5, 3, 1)
//	30..31  phase-transition elapsed seconds (built-in offline defaults: 60, 180)
//	32      clamped [1, 10] attacker cap
//	40..42  skill/Invictus tuning (40 = enable flag, 0 = off)
//	50      table index [0, 7]
//	60..61  private/password lobby fill schedule (seconds, min_players)
//	70..79  attacker bonus lines for 1..10 attackers (built-in offline defaults: 0,1,3,5,7,9,9,9,9,9)
func Tetris99IntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index != 0 {
		return map[uint16]uint32{}, 0
	}
	return map[uint16]uint32{
		0: 15, 1: 99,
		2: 30, 3: 50,
		4: 45, 5: 10,
		6: 60, 7: 2,
		8: 75, 9: 1,
		20: 5, 21: 3, 22: 1,
		30: 60, 31: 180, 32: 6,
		40: 0, 41: 50, 42: 50,
		50: 0,
		60: 60, 61: 1,
		70: 0, 71: 1, 72: 3, 73: 5, 74: 7,
		75: 9, 76: 9, 77: 9, 78: 9, 79: 9,
	}, 0
}

// MPSIntegerSettings is Mario Party Superstars' index-0 table: the six keys
// its v1.1.0 main reads after GetIntegerSettings, at the values it carries
// built in (initialised data 0x14ab8b4..0x14ab8c8, and hs::Net::
// ResetRttParameter for keys 0-3). The game parses a real map and looks the
// keys up: an empty map makes it give up and return to its menu (sweep
// 2026-10-10), and a missing key aborts the game. Never captured from
// Nintendo's server, which may have tuned them.
//
//	0 RTT in ms above which a peer is dropped after 4 s (below 1: off)
//	1-3 RTT-icon thresholds for 1, 2 and 3 bars (keep 3 < 2 < 1)
//	4 seconds to wait for the host when rejoining
//	5 rejoin enabled (1)
func MPSIntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index != 0 {
		return map[uint16]uint32{}, 0
	}
	return map[uint16]uint32{0: 1000, 1: 1000, 2: 500, 3: 250, 4: 20, 5: 1}, 0
}

// SMM2IntegerSettings is Super Mario Maker 2's index-0 table, verified against
// v3.0.3 exefs/main (UtilityClient::GetIntegerSettings(0) copies keys 0..37
// into [0x2c115e0]+0x28..+0xbc). Returning only key 0 leaves Normal/Expert/
// Super Expert Endless, Multiplayer Versus/Co-op/Friends, and Super Worlds
// disabled ("This feature is not available yet"), sets the pre-match RTT gate
// (key 35) to 0 ms, and sets SearchWorldMapPickUp's request count (key 36) to 0.
//
//	0..3    Endless Challenge enabled per difficulty (Easy, Normal, Expert, Super Expert; > 0)
//	4       Multiplayer Versus enabled (!= 0)
//	5       Local / Friends multiplayer network check enabled (!= 0)
//	6       Multiplayer Co-op enabled (!= 0)
//	9       Matchmaking waiting-room countdown (seconds)
//	10      In-match RTT lag-spike threshold (ms; 0 marks every RTT > 0 ms as lag)
//	11      Max consecutive lag windows before disconnect (0 disconnects immediately)
//	12      RTT check window duration (ms)
//	13..14  Versus / Friends internet sync parameters (local hardcodes 3, 1)
//	15..16  Co-op internet sync parameters (local hardcodes 3, 1)
//	17..20  Connection quality bar RTT thresholds in ms (1, 2, 3, 4 bars; 20 < 19 < 18 < 17)
//	22      In-game multiplayer timer (seconds, multiplied by 60 frames)
//	33      Course / user cache refresh TTL (seconds)
//	34      Random course selection weight percentage (0..100)
//	35      Pre-match State::cCheckRTT max allowed RTT (ms; rtt >= key[35] rejects)
//	36      SearchWorldMapPickUp requested Super World count
//	37      Super Worlds enabled (client checks == 1)
func SMM2IntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index != 0 {
		return nil, 0
	}
	return map[uint16]uint32{
		0:  1,
		1:  1,
		2:  1,
		3:  1,
		4:  1,
		5:  1,
		6:  1,
		9:  60,
		10: 300,
		11: 3,
		12: 5000,
		13: 3,
		14: 1,
		15: 3,
		16: 1,
		17: 250,
		18: 180,
		19: 120,
		20: 60,
		22: 10,
		33: 60,
		34: 50,
		35: 1000,
		36: 20,
		37: 1,
	}, 0
}
