// Matchmaking (0x15), MatchMakingExt (0x32) and MatchmakeExtension (0x6D)
// over one in-memory gathering store.
//
// Behaviour is matched to known-working servers title for title:
// sessions are real (friends must be able to find each other — the MPS
// "friend could not see my lobby" bug was an empty answer here), searches
// filter on OpenParticipation, and find/detail responses carry the full
// session the way ACNH measured (bare-session answers desync the client).
// Request parsing reads only the leading fields each method needs and ignores
// trailing extension bytes (the ponytail block lists).
package protocols

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// gathering is a stored session plus its participants.
type gathering struct {
	pair         *minecraftPair
	wiiuStation  string
	minecraft    *minecraftSeat
	sess         *Session
	participants map[uint64]bool
	// systemPassword is the server-generated system password (0x6D/0x24), kept
	// out of the serialized Session while Session.SystemPasswordEnabled is true.
	systemPassword string
	// version is its creator's title version, "" when unknown (appversion.go).
	version string
	// created is when the store made it; auto marks a room an auto-match
	// search created (autoMatchmake), the only kind a later search may wait for.
	created time.Time
	auto    bool
}

// MatchmakingStore holds a title's live sessions. In memory on purpose:
// lobbies die with the console and rebuild on the next connect.
type MatchmakingStore struct {
	pair           *minecraftPair
	minecraftHosts map[uint32]*minecraftHost // guarded by Env.mu
	mu             sync.Mutex
	next           uint32
	byGID          map[uint32]*gathering
	// mm makes an auto-match search atomic: find a room or create one, never
	// both at once for two searchers (autoMatchmake).
	mm sync.Mutex
}

// NewMatchmakingStore returns an empty store.
func NewMatchmakingStore() *MatchmakingStore {
	// ponytail: gathering ids restart with the process, and ACNH derives its
	// Dodo Code from the id (gid 1 is always 0JJJK), so every deploy handed
	// out the same codes. A clock-seeded start keeps ids unique across
	// restarts; kept under 2^20 so a five-character code still encodes it.
	return &MatchmakingStore{byGID: map[uint32]*gathering{}, next: uint32(time.Now().Unix()) % (1 << 20)}
}

func (m *MatchmakingStore) allocGID() uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	return m.next
}

func (m *MatchmakingStore) create(sess *Session) uint32 {
	return m.createFor(sess, sess.HostPID)
}

func (m *MatchmakingStore) createFor(sess *Session, creator uint64) uint32 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	sess.GID = m.next
	var pair *minecraftPair
	if m.pair != nil && creator == m.pair.host {
		pair = m.pair
		sess.OwnerPID, sess.HostPID = creator, creator
	}
	m.byGID[sess.GID] = &gathering{pair: pair, sess: sess, participants: map[uint64]bool{}, created: time.Now()}
	return sess.GID
}

func (m *MatchmakingStore) get(gid uint32) (*gathering, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g, ok := m.byGID[gid]
	return g, ok
}

func (m *MatchmakingStore) delete(gid uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.byGID, gid)
}

func (m *MatchmakingStore) all() []*gathering {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]*gathering, 0, len(m.byGID))
	for _, g := range m.byGID {
		out = append(out, g)
	}
	return out
}

// open returns the sessions accepting participants.
func (m *MatchmakingStore) open() []*Session {
	var out []*Session
	for _, g := range m.all() {
		if m.isOpen(g) {
			out = append(out, g.sess)
		}
	}
	return out
}

// isOpen and setOpen read and write a room's participation flag under the
// store lock: an auto-match search polls it while the host's own
// OpenParticipation call lands on another connection.
func (m *MatchmakingStore) isOpen(g *gathering) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return g.sess.OpenParticipation
}

func (m *MatchmakingStore) setOpen(g *gathering, open bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g.sess.OpenParticipation = open
}

// byAge returns every room, oldest first, so searchers that meet the same set
// of rooms pick the same one.
func (m *MatchmakingStore) byAge() []*gathering {
	out := m.all()
	sort.Slice(out, func(i, j int) bool { return out[i].sess.GID < out[j].sess.GID })
	return out
}

func (m *MatchmakingStore) sessionsOf(pid uint64) []*Session {
	return m.sessionsFor(pid, pid)
}

func (m *MatchmakingStore) sessionsFor(pid, viewer uint64) []*Session {
	var out []*Session
	for _, g := range m.all() {
		if g.nativeVisible(viewer) && g.participants[pid] {
			out = append(out, g.sess)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// MatchmakeExtension 0x6D
// ---------------------------------------------------------------------------

func matchmakeExtHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x01, 0x02: // CloseParticipation / OpenParticipation(gid)
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				env.Match.setOpen(g, msg.MethodID == 0x02)
			}
		}
		return success(msg, nil)

	case 0x03: // AutoMatchmakePostpone
		return handleAutoMatchmake(env, c, msg, false)

	case 0x34: // BrowseMatchmakeSessionNoHolderNoResultRange(criteria) -> list<session>
		// ACNH's Dodo-code lookup (console-measured 2026-09-22, code
		// "0JJJK"): the criteria carry the code in their codeword field,
		// and the answer is a RAW list<MatchmakeSession> — u32 count and
		// bodies, no ResultRange, no holder. The ResultRange prefix the
		// other browse variants answer with was the 2306-0116 on this call.
		// A code names the island the visitor is allowed into, so the
		// session key stays (the visit needs it, as with find-by-participant).
		bc, valid := readBrowseCriteria(r)
		if env.Name == "pico-park" {
			if !valid && len(msg.Body) != 0 {
				log.Printf("[pico-park] matchmake: invalid browse criteria pid=%s", redact.Tag(c.PID))
				return success(msg, sessionList(nil))
			}
			return success(msg, env.picoBrowse(c, bc.CodeWord))
		}
		if env.Name == "risk-of-rain-returns" {
			return success(msg, env.rorrBrowse(c, bc, valid))
		}
		if env.Name == "super-smash-bros-ultimate" {
			return success(msg, env.smashBrowse(c, bc, valid))
		}
		var sessions []*Session
		for _, s := range env.sameVersionOpen(c.PID) {
			if bc.CodeWord == "" || s.CodeWord == bc.CodeWord {
				sessions = append(sessions, s)
			}
		}
		log.Printf("[%s] matchmake: browse code=%v -> %d session(s)", env.Name, bc.CodeWord != "", len(sessions))
		return success(msg, sessionList(sessions))

	case 0x04, 0x2A: // BrowseMatchmakeSession[NoHolder](criteria, resultRange)
		sessions := env.sameVersionOpen(c.PID)
		return browseResponse(msg, sessions)

	case 0x05, 0x2B, 0x35: // BrowseMatchmakeSessionWithHostURLs* -> (range, sessions, urls)
		sessions := env.sameVersionOpen(c.PID)
		return browseWithURLsResponse(msg, sessions)

	case 0x06: // CreateMatchmakeSession(GatheringHolder session, list<URL>)
		sess, err := readSessionFromHolder(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		return createSession(env, c, msg, sess)

	case 0x07: // JoinMatchmakeSession(gid, string, list<URL>)
		return joinByGID(env, c, msg, r)

	case 0x08, 0x0C: // ModifyCurrentGameAttribute / UpdateMatchmakeSessionAttribute(gid, u8, u32)
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				if idx, err := r.U8(); err == nil {
					if v, err := r.U32(); err == nil {
						for len(g.sess.Attributes) <= int(idx) {
							g.sess.Attributes = append(g.sess.Attributes, 0)
						}
						g.sess.Attributes[idx] = v
					}
				}
			}
		}
		return success(msg, nil)

	case 0x09: // UpdateNotificationData(u32 type, pid param1, pid param2, string)
		// "My gate is open": the host publishes, its online friends get the
		// same event pushed at type*1000, and friends who ask later (0x0A,
		// 0x0D) read it back. Server-measured shape for ACNH.
		return updateNotificationData(env, c, msg, r)

	case 0x0A, 0x0D: // GetFriendNotificationData(s32 type) / GetlstFriendNotificationData(list<u32>)
		return friendNotificationData(env, c, msg, r, msg.MethodID == 0x0D)

	case 0x0B: // UpdateApplicationBuffer(gid, buffer)
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				if buf, err := r.Buffer(); err == nil {
					g.sess.ApplicationBuffer = buf
				}
			}
		}
		return success(msg, nil)

	case 0x0E: // UpdateMatchmakeSession(GatheringHolder session)
		sess, err := readSessionFromHolder(r)
		if err != nil || sess.GID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if g, ok := env.Match.nativeRoom(sess.GID, c.PID); ok {
			keep := env.Match.isOpen(g)
			sess.GID = g.sess.GID
			g.sess = sess
			env.Match.setOpen(g, sess.OpenParticipation || keep)
		}
		return success(msg, nil)

	case 0x10: // GetPlayingSession(list<PID>) -> list<(PID, session)>
		pids, err := readPIDList(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		return success(msg, playingSessionList(env, c.PID, pids))

	case 0x11: // CreatePersistentGathering -> u32 gid
		w := rmc.NewWriter()
		w.U32(env.Match.allocGID())
		return success(msg, w.Bytes())

	case 0x12, 0x13: // UpdatePersistentGathering / DeletePersistentGathering -> empty
		return success(msg, nil)

	case 0x14, 0x15, 0x16: // BrowsePersistentGathering / FindPersistentGatheringById / ByOwner -> list<PersistentGathering>
		return emptyList(msg)

	case 0x1E: // JoinMatchmakeSessionEx(gid, string, bool, u16, list<URL>)
		return joinByGID(env, c, msg, r)

	case 0x1F: // GetSimplePlayingSession() -> list<(PID, gid, gameMode, attr0)>
		return success(msg, simplePlayingSessionList(env, c.PID, []uint64{c.PID}))

	case 0x42: // MK8D GetTeamParticipants (undocumented schema); others: TournamentCreate
		if env.mk8dReady() {
			logHex(env, c.PID, "GetTeamParticipants", msg.Body)
			return notImplemented(env, msg)
		}
		return createTournament(env, c, msg)

	case 0x43: // MK8D FindCommunityByOwner (undocumented schema); others: TournamentDelete
		if env.mk8dReady() {
			logHex(env, c.PID, "FindCommunityByOwner", msg.Body)
			return notImplemented(env, msg)
		}
		return deleteTournament(env, c, msg, r)

	case 0x22: // UpdateProgressScore(gid, u8)
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				if score, err := r.U8(); err == nil {
					g.sess.ProgressScore = score
				}
			}
		}
		return success(msg, nil)

	case 0x24: // GenerateMatchmakeSessionSystemPassword(gid) -> string
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.Match.nativeRoom(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if g.sess.OwnerPID != c.PID {
			return errorResp(msg, rmc.ResultPermissionDenied)
		}
		raw := make([]byte, 8)
		if _, err := rand.Read(raw); err != nil {
			return errorResp(msg, rmc.ResultSystemError)
		}
		pw := hex.EncodeToString(raw)
		env.Match.mu.Lock()
		g.systemPassword = pw
		g.sess.SystemPasswordEnabled = true
		env.Match.mu.Unlock()
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.String(pw)
			return w.Bytes()
		}())

	case 0x25: // ClearMatchmakeSessionSystemPassword(gid)
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.Match.nativeRoom(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if g.sess.OwnerPID != c.PID {
			return errorResp(msg, rmc.ResultPermissionDenied)
		}
		env.Match.mu.Lock()
		g.systemPassword = ""
		g.sess.SystemPasswordEnabled = false
		env.Match.mu.Unlock()
		return success(msg, nil)

	case 0x26: // CreateMatchmakeSessionWithParam(param, list<URL>)
		sess, err := readSessionInParam(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		return createSession(env, c, msg, sess)

	case 0x27: // JoinMatchmakeSessionWithParam(param, list<URL>)
		_, pr, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		gid, err := pr.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		userPw, sysPw := readJoinParamPasswords(pr)
		return joinSessionByGIDWithPasswords(env, c, msg, gid, true, userPw, sysPw)

	case 0x28: // AutoMatchmakeWithParamPostpone
		return handleAutoMatchmake(env, c, msg, false)

	case 0x29: // FindMatchmakeSessionByGatheringIDDetail(gid) -> session
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.Match.nativeRoom(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if env.SanitizeDetailFind {
			// MPS: anyone holding the gathering ID can ask; strip secrets.
			clone := *g.sess
			clone.SessionKey = nil
			clone.UserPassword = ""
			return success(msg, clone.bytes())
		}
		return success(msg, g.sess.bytes())

	case 0x2C: // UpdateMatchmakeSessionPart(gid, flags, partial fields)
		return updateSessionPart(env, c, msg, r)

	case 0x2D, 0x2E, 0x2F: // RequestMatchmaking / WithdrawMatchmaking / WithdrawMatchmakingAll
		return success(msg, nil)

	case 0x30: // FindMatchmakeSessionByGatheringID(list<gid>) -> list<session>
		n, err := r.ListHeader()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		var found []*Session
		for i := uint32(0); i < n; i++ {
			gid, err := r.U32()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument)
			}
			if g, ok := env.lookupGathering(gid, c.PID); ok {
				found = append(found, scrubbed(g.sess))
			}
		}
		return success(msg, sessionList(found))

	case 0x31: // FindMatchmakeSessionBySingleGatheringID(gid) -> session
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.lookupGathering(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		// A current participant needs the same key after a host handoff.
		// ARMS refreshes this session at match end. Merely holding the ID
		// still does not grant outsiders the key or password.
		if g.participants[c.PID] {
			return success(msg, g.sess.bytes())
		}
		return success(msg, scrubbed(g.sess).bytes())

	case 0x32: // FindMatchmakeSessionByOwner(pid, ResultRange) -> list<session>
		ownerPID, err := r.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		var owned []*Session
		for _, g := range env.Match.all() {
			if g.nativeVisible(c.PID) && g.sess.OwnerPID == ownerPID {
				if g.participants[c.PID] {
					owned = append(owned, g.sess)
				} else {
					owned = append(owned, scrubbed(g.sess))
				}
			}
		}
		return success(msg, sessionList(owned))

	case 0x33: // FindMatchmakeSessionByParticipant(param) -> list<(PID, session)>
		// The parameter is a STRUCTURE — header first, then the PID list, the
		// options and a block list. Reading the list straight off the body
		// consumes the version byte and half the length prefix as the count.
		if _, _, err := r.StructHeader(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		pids, err := readPIDList(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if !env.FindByParticipant {
			// Only the titles that use this method get real results. The
			// others start up against an empty list and a populated one
			// changes what they do at boot.
			return emptyList(msg)
		}
		return success(msg, participantResultList(env, c, pids))

	case 0x3B: // MK8D JoinMatchmakeSessionWithExtraParticipants
		if !env.mk8dReady() {
			return notImplemented(env, msg)
		}
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if _, err := r.String(); err != nil { // join_message
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if _, err := r.Bool(); err != nil { // ignore_blacklist
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if _, err := r.U16(); err != nil { // participation_count
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if _, err := r.U32(); err != nil { // extra_participants
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		return joinSessionByGID(env, c, msg, gid)

	case 0x3C: // CustomGetSimplePlayingSession(list<PID>, bool includeSelf)
		// This is how the friend list learns WHICH gathering to join. An empty
		// answer is why a friend-join fails: the joiner never gets a gathering
		// id to look up, so there is nothing for it to join.
		pids, err := readPIDList(r)
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		includeSelf, _ := r.Bool()
		if !includeSelf {
			kept := pids[:0]
			for _, pid := range pids {
				if pid != c.PID {
					kept = append(kept, pid)
				}
			}
			pids = kept
		}
		return success(msg, simplePlayingSessionList(env, c.PID, pids))

	case 0x41:
		if env.mk8dReady() {
			return getFavoriteTournaments(env, c, msg)
		}
		return emptyList(msg) // CustomFriendsQuery -> empty list

	case 0x36:
		if env.mk8dReady() {
			return createTournamentMK8D(env, c, msg)
		}
		if env.Name == "splatoon-2" || env.Name == "arms" {
			return emptyList(msg)
		}
		return notImplemented(env, msg)

	case 0x37:
		if env.mk8dReady() {
			return updateTournamentMK8D(env, c, msg)
		}
		return createRoomCode(env, c, msg) // Smash arena code create

	case 0x44: // private-room code create -> (String code, DateTime)
		return createRoomCode(env, c, msg)

	case 0x38:
		if env.mk8dReady() {
			return deleteTournament(env, c, msg, r)
		}
		return resolveRoomCode(env, c.PID, msg, r) // Smash arena code resolve

	case 0x45: // private-room code resolve -> u32 gid
		return resolveRoomCode(env, c.PID, msg, r)

	case 0x3A: // one number, two meanings — see probeOrTournaments
		return probeOrTournaments(env, msg)

	case 0x39: // TournamentSearch -> list of tournament descriptors
		return searchTournaments(env, msg)

	case 0x3D: // MK8D CreateCompetition -> SimpleSearchObject echoed
		if env.mk8dReady() {
			return createTournament(env, c, msg)
		}
		return notImplemented(env, msg)

	case 0x3E: // MK8D DeleteCompetition -> empty success (owner only)
		if env.mk8dReady() {
			return deleteTournament(env, c, msg, r)
		}
		return notImplemented(env, msg)

	case 0x3F: // MK8D RegisterFavoriteCompetition / TournamentJoin -> empty success
		if env.mk8dReady() {
			return registerFavoriteTournament(env, c, msg)
		}
		return success(msg, nil)

	case 0x40: // MK8D UnregisterFavoriteCompetition
		if env.mk8dReady() {
			return unregisterFavoriteTournament(env, c, msg)
		}
		return notImplemented(env, msg)

	default:
		return notImplemented(env, msg)
	}
}

// createSession assigns a GID, registers the creator and echoes the session.
func createSession(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, sess *Session) []byte {
	return createSessionAs(env, c, msg, sess, false)
}

// createSessionAs is createSession; auto marks a room an auto-match search made.
func createSessionAs(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, sess *Session, auto bool) []byte {
	sess.OwnerPID = c.PID
	sess.HostPID = c.PID
	// The server registers the creator below, regardless of the template count.
	sess.ParticipationCount = 1
	if env.ForceOpenParticipation {
		sess.OpenParticipation = true
	}
	if env.FinalizeCreateSession {
		finalizeCreatedSession(env, sess)
	}
	if sess.UserPassword != "" {
		sess.UserPasswordEnabled = true
	}
	if env.Eagle {
		// Eagle has no Pia session key to normalize, but its lobby must count
		// the creating participant before the next auto-match joins.
		sess.ParticipationCount = 1
		sess.StartedTime = switchnex.NowDateTime()
	}
	gid := env.Match.createFor(sess, c.PID)
	env.Network.Rooms.Add(1)
	if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
		g.participants[c.PID] = true
		g.version = env.AppVersion(c.PID)
		g.auto = auto
		env.registerNativeRelay(g)
	}
	leaveOtherGatherings(env, c.PID, gid)
	log.Printf("[%s] matchmake: created gid=%d pid=%s max=%d open=%v version=%q", env.Name, gid, redact.Tag(c.PID), sess.MaxParticipants, sess.OpenParticipation, env.AppVersion(c.PID))
	// The creator joins its own session, and a join is announced to the owner
	// — here the same player. MK8D 3.0.5 was observed (2026-09-17) to sit for
	// exactly 10 s after a successful create, send nothing, open no P2P
	// socket, then unregister the gathering and report a communication error:
	// it was waiting to hear this. Pretendo's common matchmaking announces the
	// creator's own join the same way.
	env.notify(c.PID, notificationEvent{
		SourcePID: c.PID,
		Type:      NotifyParticipate,
		Param1:    uint64(gid),
		Param2:    c.PID,
		Param3:    1, // participants joining with this call
	})
	env.eagleHandoff(gid, c.PID)
	return success(msg, sess.bytes())
}

// finalizeCreatedSession normalises a session at create time to the shape
// Clubhouse Games was measured working against on the working server: a lobby the
// matchmaker can immediately use — bounded, occupied by its host, keyed,
// timestamped, and (with the open-participation fix) open and active.
func finalizeCreatedSession(env *Env, s *Session) {
	if s.MaxParticipants == 0 {
		s.MaxParticipants = 12
	}
	s.ParticipationCount = 1 // the host
	if len(s.SessionKey) == 0 {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err == nil {
			s.SessionKey = key
		}
	}
	s.StartedTime = switchnex.NowDateTime()
	s.SystemPasswordEnabled = false
	if env.ForceOpenParticipation {
		if s.UserPassword == "" {
			s.UserPasswordEnabled = false
		}
		s.State = 1 // open / active
	}
	if !env.FinalizeParams {
		// Titles without measured param behaviour keep exactly what the
		// client sent: foreign keys (@GIR) and padded attributes break
		// strict readers (ACNH 2306-0116, 2026-09-21).
		return
	}
	for len(s.Attributes) < 6 {
		s.Attributes = append(s.Attributes, 0)
	}
	// The working server stamps these two on every session it creates. Left out, the
	// param map goes back exactly as the client sent it, which for a session the
	// client has not filled in is empty.
	if s.MatchmakeParam == nil {
		s.MatchmakeParam = map[string]rmc.Variant{}
	}
	s.MatchmakeParam["@SR"] = rmc.Variant{TypeID: 3, Bool: true}
	s.MatchmakeParam["@GIR"] = rmc.Variant{TypeID: 1, I64: 3}
}

// updateNotificationData stores the caller's published data for its type and
// pushes it to every online friend as type*1000 — the real-time presence
// event ACNH's visitor waits on (a working server, measured against the original
// service). Param2 is the gate: 1 open, 0 closed.
func updateNotificationData(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	typ, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	p1, err := r.U64()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	p2, err := r.U64()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	str, err := r.String()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	ev := notificationEvent{SourcePID: c.PID, Type: typ, Param1: p1, Param2: p2, StrParam: str}
	env.putNotifData(c.PID, ev)
	pushed := 0
	for _, friend := range env.FriendPIDs(c.PID) {
		if _, online := env.push.connection(friend); !online {
			continue
		}
		live := ev
		live.Type = typ * 1000
		env.notify(friend, live)
		pushed++
	}
	log.Printf("[%s] notifdata: pid=%s type=%d param1=%d param2=%d pushed to %d online friend(s)", env.Name, redact.Tag(c.PID), typ, p1, p2, pushed)
	return success(msg, nil)
}

// friendNotificationData answers the caller's friends' published data for the
// requested types, open gates only (Param2 != 0), then pushes each entry to
// the caller as type*1000 after the answer — the working server's measured order.
func friendNotificationData(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader, list bool) []byte {
	var types []uint32
	if list {
		n, err := r.ListHeader()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		for i := uint32(0); i < n && i < 16; i++ {
			t, err := r.U32()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument)
			}
			types = append(types, t)
		}
	} else {
		t, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		types = []uint32{t}
	}
	var events []notificationEvent
	for _, friend := range env.FriendPIDs(c.PID) {
		for _, typ := range types {
			if ev, ok := env.notifDataOf(friend, typ); ok && ev.Param2 != 0 {
				events = append(events, ev)
			}
		}
	}
	w := rmc.NewWriter()
	w.List(len(events))
	for _, ev := range events {
		w.Raw(ev.bytes())
	}
	log.Printf("[%s] notifdata: pid=%s types=%v -> %d friend entr(y/ies)", env.Name, redact.Tag(c.PID), types, len(events))
	resp := success(msg, w.Bytes())
	for _, ev := range events {
		live := ev
		live.Type = ev.Type * 1000
		env.notify(c.PID, live)
	}
	return resp
}

// autoMatchmake joins the first session the caller can actually reach, and
// opens its own when there is none.
//
// "Can reach" is the load-bearing part: two peers behind unfriendly NATs never
// punch through to each other, and dropping such a pair into one lobby gives
// EVERYONE in it a communication error, not just the two. A player nobody can
// reach ends up hosting alone, which is a worse experience for one person
// rather than a broken one for five.
//
// "Same game" is the other half, matched the way the working server matches it:
// against the searcher's search criteria, not its source session. Each
// criterion names a GameMode and attribute strings; a room qualifies when the
// GameMode agrees and every non-empty attribute string equals the room's
// attribute at the same index (or falls in its min,max range). Attribute
// index 1 is reserved for the selection method and never filters. Empty
// criteria (the pre-param 0x03 path) match any room.
//
// This is what separates Golf's ranked queues: the criteria carry the mode
// and settings as strings (2026-09-21, console: ["3","","259",""…""] vs
// ["1","","320",""…""]), while the source sessions alone do not tell them
// apart. v0.2.29 matched on the session attributes instead — which vary per
// search inside one mode — and separated everything; v0.2.30 reverted to
// password+NAT while the criteria were decoded.
// Dispatched searches release the title lock between steps so the host can
// register stations and open its room while another player waits for it.
func handleAutoMatchmake(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, dispatched bool) []byte {
	r := rmc.NewReader(msg.Body)
	var sess *Session
	var criteria []*searchCriteria
	var err error
	if msg.MethodID == 0x03 {
		sess, err = readSessionFromHolder(r)
	} else {
		if _, _, err = r.StructHeader(); err == nil {
			sess, err = readSession(r)
		}
		if err == nil {
			criteria, err = readSearchCriteriaList(r)
			if err != nil {
				log.Printf("[%s] matchmake: unreadable search criteria for pid=%s, matching without", env.Name, redact.Tag(c.PID))
				criteria, err = nil, nil
			}
		}
	}
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	return autoMatchmakeWithDispatchLock(env, c, msg, sess, criteria, dispatched)
}

func autoMatchmake(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, sess *Session, criteria []*searchCriteria) []byte {
	return autoMatchmakeWithDispatchLock(env, c, msg, sess, criteria, false)
}

func autoMatchmakeWithDispatchLock(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, sess *Session, criteria []*searchCriteria, dispatched bool) []byte {
	logSessionTemplate(env, c.PID, sess)
	deadline := time.Now().Add(env.HoldForOpening)
	proofDeadline := time.Now().Add(4 * time.Second)
	waited := uint32(0)
	loggedNATSkip := map[uint32]bool{}
	for {
		// Find-or-create is one step under the store's matchmaking lock: two
		// searches that arrive in the same millisecond used to both find
		// nothing and each create a room (Kirby's Dream Buffet, 2026-10-11,
		// 37 ms apart). The lock is dropped while a search waits.
		if dispatched {
			env.mu.Lock()
			if err := env.ensureStationLease(c); err != nil {
				env.mu.Unlock()
				return errorResp(msg, rmc.ResultServiceUnavailable)
			}
		}
		if waited == 0 {
			logSearchCriteria(env, c.PID, criteria)
		}
		env.Match.mm.Lock()
		resp, wait := autoMatchmakeStep(env, c, msg, sess, criteria, time.Now().Before(deadline), dispatched && env.HarborLab && time.Now().Before(proofDeadline), loggedNATSkip)
		env.Match.mm.Unlock()
		if dispatched {
			env.mu.Unlock()
		}
		if wait == 0 {
			return resp
		}
		if waited != wait {
			waited = wait
			log.Printf("[%s] matchmake: pid=%s waits for gid=%d to open", env.Name, redact.Tag(c.PID), wait)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// fitsRoom checks admission policy before examining NAT compatibility.
// Callers hold the matchmaking lock.
func (env *Env) fitsRoom(g *gathering, c *prudplite.Connection, sess *Session, criteria []*searchCriteria) bool {
	if !g.nativeVisible(c.PID) {
		return false
	}
	candidate := g.sess
	if candidate.MaxParticipants > 0 && candidate.ParticipationCount >= uint32(candidate.MaxParticipants) {
		return false
	}
	// A password room is only for searchers carrying the same password, and a
	// random search (no password) never lands in one.
	if candidate.UserPassword != sess.UserPassword {
		return false
	}
	// A CodeWord room (e.g. SMB35 Password Match) is only for searchers carrying
	// the exact same CodeWord, and public matchmaking never lands in one.
	if candidate.CodeWord != sess.CodeWord {
		return false
	}
	if !env.versionFits(g, c.PID) {
		log.Printf("[%s] matchmake: gid=%d skipped for pid=%s (version %s, theirs %s)", env.Name, candidate.GID, redact.Tag(c.PID), g.version, env.AppVersion(c.PID))
		return false
	}
	if env.MatchModeAttribute && !modeAttrMatch(g.sess, criteria) {
		log.Printf("[%s] matchmake: gid=%d skipped for pid=%s (mode)", env.Name, candidate.GID, redact.Tag(c.PID))
		return false
	}
	if env.Name == "speedrunners" && !allAttribsMatch(g.sess, criteria) {
		log.Printf("[%s] matchmake: gid=%d skipped for pid=%s (attributes)", env.Name, candidate.GID, redact.Tag(c.PID))
		return false
	}
	if env.Name == "risk-of-rain-returns" {
		if RoRRIsFriendsLobby(candidate) || RoRRIsPrivateLobby(candidate) {
			return false
		}
		if len(criteria) > 0 {
			matched := false
			for _, cr := range criteria {
				if cr.MatchmakeSystemType == "" || numberMatch(cr.MatchmakeSystemType, uint64(candidate.MatchmakeSystemType)) {
					matched = true
					break
				}
			}
			if !matched {
				log.Printf("[%s] matchmake: gid=%d skipped for pid=%s (system type)", env.Name, candidate.GID, redact.Tag(c.PID))
				return false
			}
		}
	}

	if env.Name == "super-smash-bros-ultimate" {
		// Battle Arenas are created via 0x6D/0x26 (auto=false) and assigned a
		// room code via 0x6D/0x37. Quickplay (0x6D/0x28) must never auto-join
		// an active Battle Arena (openpak/prds#720).
		if !g.auto || env.codes.hasGID(candidate.GID) {
			return false
		}
	}

	return true
}

// autoMatchmakeStep is one find-or-create pass, run under the matchmaking
// lock. It answers wait=gid, with no response, when the search should wait:
// a room an earlier search just created fits it but is not open yet (the
// title's host opens it itself once its NAT check and station update are
// done, ~2 s). Joining that room now would hand the joiner the host's
// placeholder station (Kirby, 2618-0502); creating a second room is the
// two-rooms bug. Waiting for the host's OpenParticipation, at most
// Env.HoldForOpening from the search's arrival, converges both.
func autoMatchmakeStep(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, sess *Session, criteria []*searchCriteria, mayWait, mayProve bool, loggedNATSkip map[uint32]bool) (resp []byte, wait uint32) {
	var pending *gathering
	rooms := env.Match.byAge()
	if (env.UseRelay && !env.RelayProbeOnly) || env.nativeRelay != nil {
		// Preserve age order within each class. Direct-compatible rooms go first.
		sort.SliceStable(rooms, func(i, j int) bool {
			return env.directCompatibleWith(rooms[i], c.PID) && !env.directCompatibleWith(rooms[j], c.PID)
		})
	}
	for _, g := range rooms {
		if g.participants[c.PID] {
			continue
		}
		candidate := g.sess
		if !env.Match.isOpen(g) {
			// Only a room an auto-match search made, that its host has had no
			// time to open yet, and that this searcher is not already in.
			if env.HoldForOpening <= 0 || !g.auto || g.participants[c.PID] ||
				time.Since(g.created) >= env.HoldForOpening {
				continue
			}
			if pending == nil && env.fitsRoom(g, c, sess, criteria) && env.canSeat(g, c) {
				pending = g
			}
			continue
		}
		if !env.fitsRoom(g, c, sess, criteria) {
			continue
		}
		if !env.canSeat(g, c) {
			if mayProve && pending == nil && env.prepareHarbor(g, c.PID) {
				return nil, candidate.GID
			}
			if !loggedNATSkip[candidate.GID] {
				if loggedNATSkip != nil {
					loggedNATSkip[candidate.GID] = true
				}
				log.Printf("[%s] matchmake: gid=%d skipped for pid=%s (incompatible NAT %s)", env.Name, candidate.GID, redact.Tag(c.PID), env.nat.get(c.PID))
			}
			continue
		}
		if !g.participants[c.PID] {
			leaveOtherGatherings(env, c.PID, candidate.GID)
			directOK := env.directCompatibleWith(g, c.PID)
			g.participants[c.PID] = true
			env.Network.Joins.Add(1)
			if !directOK {
				env.Network.RelayAdmitted.Add(1)
			}
			env.syncNativeRelayHosts(g)
			candidate.ParticipationCount++
			// The working server's shape: the joiner is announced to everyone, itself
			// included, then gets one Participate per member already there. Pia
			// waits on these to learn who it joined; without them Kirby's joiner
			// sat 10 s and ended its participation (2026-09-19).
			count := uint64(len(g.participants))
			for _, pid := range participantPIDs(g) {
				env.notify(pid, notificationEvent{
					SourcePID: c.PID, Type: NotifyParticipate,
					Param1: uint64(candidate.GID), Param2: c.PID, Param3: count,
				})
			}
			for _, pid := range participantPIDs(g) {
				if pid == c.PID {
					continue
				}
				env.notify(c.PID, notificationEvent{
					SourcePID: c.PID, Type: NotifyParticipate,
					Param1: uint64(candidate.GID), Param2: pid, Param3: count,
				})
			}
		}
		log.Printf("[%s] matchmake: auto-joined gid=%d pid=%s", env.Name, candidate.GID, redact.Tag(c.PID))
		env.ensurePairRelays(candidate.GID, c.PID)
		env.eagleHandoff(candidate.GID, c.PID)
		return success(msg, candidate.bytes()), 0
	}
	if pending != nil && mayWait {
		return nil, pending.sess.GID
	}
	return createSessionAs(env, c, msg, sess, true), 0
}

// searchCriteria is one MatchmakeSessionSearchCriteria as far as matching
// needs it: the GameMode string, attribute strings, and optional
// MatchmakeSystemType string.
type searchCriteria struct {
	Attribs             []string
	GameMode            string
	MatchmakeSystemType string
}

// readSearchCriteriaList parses the AutoMatchmakeParam tail past the source
// session: the participant block-list, the check gid, the option, the join
// message, the participant count, then the criteria list. Only the criteria
// are kept.
func readSearchCriteriaList(r *rmc.Reader) ([]*searchCriteria, error) {
	if _, err := readPIDList(r); err != nil { // additional participants
		return nil, err
	}
	if _, err := r.U32(); err != nil { // GID for participation check
		return nil, err
	}
	if _, err := r.U32(); err != nil { // auto-matchmake option
		return nil, err
	}
	if _, err := r.String(); err != nil { // join message
		return nil, err
	}
	if _, err := r.U16(); err != nil { // participation count
		return nil, err
	}
	n, err := r.ListHeader()
	if err != nil {
		return nil, err
	}
	out := make([]*searchCriteria, 0, min(int(n), 8))
	for i := uint32(0); i < n && len(out) < 8; i++ {
		_, cr, err := r.Struct()
		if err != nil {
			return nil, err
		}
		an, err := cr.ListHeader()
		if err != nil {
			return nil, err
		}
		c := &searchCriteria{}
		for k := uint32(0); k < an && len(c.Attribs) < 16; k++ {
			s, err := cr.String()
			if err != nil {
				return nil, err
			}
			c.Attribs = append(c.Attribs, s)
		}
		if c.GameMode, err = cr.String(); err != nil {
			return nil, err
		}
		// Optional trailing fields (MinParticipants, MaxParticipants, MatchmakeSystemType):
		// full NEX 4.0 clients always send them; minimal unit fixtures may omit them.
		if cr.Remaining() > 0 {
			if _, err := cr.String(); err == nil { // min
				if _, err := cr.String(); err == nil { // max
					if sys, err := cr.String(); err == nil {
						c.MatchmakeSystemType = sys
					}
				}
			}
		}
		out = append(out, c)
	}
	return out, nil
}

// modeAttrMatch reports whether a stored room takes the searcher: at least
// one criterion names the room's primary option. Only the first attribute is
// compared — it is the lobby's primary option (Golf: the ranked queue), while
// the later attributes are per-player settings that never agree between two
// different players (console-measured 2026-09-21: character slots 259 vs 320
// are constant per player across every mode and round). Matching those, as
// v0.2.32 did following the working server's exact-match rule, strands every pair
// in private rooms. No criteria (the pre-param path) matches everything.
func modeAttrMatch(room *Session, criteria []*searchCriteria) bool {
	if len(criteria) == 0 {
		return true
	}
	for _, c := range criteria {
		if c.GameMode != "" && !numberMatch(c.GameMode, uint64(room.GameMode)) {
			continue
		}
		if len(c.Attribs) == 0 || c.Attribs[0] == "" {
			return true
		}
		if len(room.Attributes) == 0 {
			continue
		}
		if numberMatch(c.Attribs[0], uint64(room.Attributes[0])) {
			return true
		}
	}
	return false
}

// allAttribsMatch reports whether a stored room satisfies at least one search
// criterion across GameMode and every non-empty attribute slot (exact values
// or "min,max" ranges). Used by titles like SpeedRunners whose 6-attribute
// matchmaking filters protocol version, rank window, local player count, and
// gameMode simultaneously.
func allAttribsMatch(room *Session, criteria []*searchCriteria) bool {
	if len(criteria) == 0 {
		return true
	}
	for _, c := range criteria {
		if c.GameMode != "" && !numberMatch(c.GameMode, uint64(room.GameMode)) {
			continue
		}
		ok := true
		for i, expr := range c.Attribs {
			if expr == "" {
				continue
			}
			if i >= len(room.Attributes) || !numberMatch(expr, uint64(room.Attributes[i])) {
				ok = false
				break
			}
		}
		if ok {
			return true
		}
	}
	return false
}

// numberMatch compares a criteria number string against a room value: either
// an exact number or a min,max range, as the working server accepts both.
func numberMatch(expr string, v uint64) bool {
	if lo, hi, ok := strings.Cut(expr, ","); ok {
		min, err := strconv.ParseUint(strings.TrimSpace(lo), 10, 32)
		if err != nil {
			return false
		}
		max, err := strconv.ParseUint(strings.TrimSpace(hi), 10, 32)
		if err != nil {
			return false
		}
		return min <= v && v <= max
	}
	n, err := strconv.ParseUint(strings.TrimSpace(expr), 10, 32)
	if err != nil {
		return false
	}
	return n == v
}

// logSessionTemplate dumps a searcher's full session template in one line:
// the GameMode, attributes, application buffer, matchmake-param map and
// description are all candidates for the field that names the lobby's mode.
// Diagnostic, for the Golf Speed/Standard split (2026-09-21) — searches are
// infrequent, so one line per search is cheap.
func logSessionTemplate(env *Env, pid uint64, sess *Session) {
	const maxAppBuf = 64
	app := sess.ApplicationBuffer
	if len(app) > maxAppBuf {
		app = app[:maxAppBuf]
	}
	params := make([]string, 0, len(sess.MatchmakeParam))
	for k, v := range sess.MatchmakeParam {
		params = append(params, variantString(k, v))
	}
	sort.Strings(params)
	// Free text a player typed (description, parameters) can be a name: only
	// its shape is logged.
	log.Printf("[%s] matchmake: template pid=%s gameMode=%d attrs=%v appBuf=%dB params=%d desc=%dB pw=%v",
		env.Name, redact.Tag(pid), sess.GameMode, sess.Attributes, len(app),
		len(params), len(sess.Description), sess.UserPassword != "")
}

// logSearchCriteria dumps the criteria a search is matched on, one line per
// search: GameMode and every attribute string as the console sent them. The
// template log shows the searcher's own session; this is what it asks of a
// room (MK8D's version marker is expected among these attributes).
func logSearchCriteria(env *Env, pid uint64, criteria []*searchCriteria) {
	if len(criteria) == 0 {
		log.Printf("[%s] matchmake: criteria pid=%s none version=%q", env.Name, redact.Tag(pid), env.AppVersion(pid))
		return
	}
	parts := make([]string, 0, len(criteria))
	for _, c := range criteria {
		parts = append(parts, fmt.Sprintf("{gameMode=%q attribs=%q}", c.GameMode, c.Attribs))
	}
	log.Printf("[%s] matchmake: criteria pid=%s %s version=%q", env.Name, redact.Tag(pid), strings.Join(parts, " "), env.AppVersion(pid))
}

// variantString renders one matchmake-param entry for the template log.
func variantString(k string, v rmc.Variant) string {
	switch v.TypeID {
	case 1:
		return fmt.Sprintf("%s=i64:%d", k, v.I64)
	case 2:
		return fmt.Sprintf("%s=f64:%v", k, v.F64)
	case 3:
		return fmt.Sprintf("%s=bool:%v", k, v.Bool)
	case 4:
		return fmt.Sprintf("%s=str:%q", k, v.Str)
	default:
		return fmt.Sprintf("%s=t%d:u64:%d", k, v.TypeID, v.U64)
	}
}

// Disconnected tells a title's sessions that a player's connection went away:
// drop them from every gathering, tell the rest, and hand on ownership if the
// one that left owned it. Without this a session keeps a participant that is
// no longer there and the count never comes back down.
func (e *Env) Disconnected(pid uint64) {
	if pid == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, stillOnline := e.push.connection(pid); !stillOnline {
		e.nat.delete(pid)
	}
	if e.Match == nil {
		return
	}
	for gid := range e.Match.minecraftHosts {
		e.leaveMinecraftHost(gid, pid)
	}
	for _, g := range e.Match.all() {
		if !g.participants[pid] {
			continue
		}
		e.detachMinecraft(g, pid)
		e.dropPairRelays(g.sess.GID, pid)
		delete(g.participants, pid)
		e.eagleDepart(g.sess.GID, pid)
		if g.sess.ParticipationCount > 0 {
			g.sess.ParticipationCount--
		}
		e.notifyGathering(g.sess.GID, pid, notificationEvent{
			SourcePID: pid,
			Type:      NotifyParticipantDisconnect,
			Param1:    uint64(g.sess.GID),
			Param2:    pid,
		})
		migrateIfHostLeft(e, g.sess.GID, g, pid)
		if len(g.participants) == 0 {
			if _, ok := e.Match.get(g.sess.GID); ok {
				e.codes.forget(g.sess.GID)
				e.deleteGathering(g.sess.GID)
				log.Printf("[%s] matchmake: gid=%d deleted (last participant disconnected)", e.Name, g.sess.GID)
			}
		} else {
			e.syncNativeRelayHosts(g)
		}
	}
}

// joinByGID handles 0x07/0x1E (gid leads the parameter list) and 0x27 (the
// gid has been uncovered by the caller). With JoinEchoSession the answer is
// the full session — the client builds its P2P mesh from the echoed
// participation count, which must be the PRE-join value for a new joiner
// (Clubhouse Games measured working this way on the working server).
func joinByGID(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	gid, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	return joinSessionByGID(env, c, msg, gid)
}

func joinSessionByGID(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, gid uint32) []byte {
	return joinSessionByGIDWithPasswords(env, c, msg, gid, false, "", "")
}

// readJoinParamPasswords reads optional trailing JoinMatchmakeSessionParam
// fields after GID (NEX 4.0 layout: AdditionalParticipants,
// GIDForParticipationCheck, JoinMatchmakeSessionOption,
// JoinMatchmakeSessionBehavior, StrUserPassword, StrSystemPassword).
// Minimal fixtures that only pack GID return empty strings cleanly.
func readJoinParamPasswords(pr *rmc.Reader) (userPw, sysPw string) {
	if pr.Remaining() == 0 {
		return "", ""
	}
	if _, err := readPIDList(pr); err != nil {
		return "", ""
	}
	if _, err := pr.U32(); err != nil { // GIDForParticipationCheck
		return "", ""
	}
	if _, err := pr.U32(); err != nil { // JoinMatchmakeSessionOption
		return "", ""
	}
	if _, err := pr.U8(); err != nil { // JoinMatchmakeSessionBehavior
		return "", ""
	}
	var err error
	if userPw, err = pr.String(); err != nil {
		return "", ""
	}
	if sysPw, err = pr.String(); err != nil {
		return userPw, ""
	}
	return userPw, sysPw
}

func joinSessionByGIDWithPasswords(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, gid uint32, checkPasswords bool, userPw, sysPw string) []byte {
	g, ok := env.lookupGathering(gid, c.PID)
	if !ok {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	// A room may have filled or lost its host since the browse. Do not evict
	// the caller from their existing room on a refused PICO PARK join.
	if env.Name == "pico-park" && !g.participants[c.PID] {
		if _, reason := env.picoRoom(g, c.PID); reason != "" {
			log.Printf("[pico-park] matchmake: join gid=%d refused pid=%s reason=%s", gid, redact.Tag(c.PID), reason)
			return errorResp(msg, rmc.ResultSessionVoid)
		}
	}
	if !g.participants[c.PID] {
		if env.Name == "risk-of-rain-returns" && !rorrCanAccess(env, g, c.PID) {
			log.Printf("[risk-of-rain-returns] matchmake: join gid=%d refused for pid=%s (friends/private restriction)", gid, redact.Tag(c.PID))
			return errorResp(msg, rmc.ResultPermissionDenied)
		}
		env.Match.mu.Lock()
		wantUserPw := g.sess.UserPassword
		wantSysPw := g.systemPassword
		maxP := g.sess.MaxParticipants
		curP := len(g.participants)
		env.Match.mu.Unlock()
		if checkPasswords && wantUserPw != "" && userPw != wantUserPw {
			log.Printf("[%s] matchmake: join gid=%d refused for pid=%s (user password mismatch)", env.Name, gid, redact.Tag(c.PID))
			return errorResp(msg, rmc.ResultUserPasswordUnmatch)
		}
		if checkPasswords && wantSysPw != "" && sysPw != wantSysPw {
			log.Printf("[%s] matchmake: join gid=%d refused for pid=%s (system password mismatch)", env.Name, gid, redact.Tag(c.PID))
			return errorResp(msg, rmc.ResultSystemPasswordUnmatch)
		}
		if maxP > 0 && curP >= int(maxP) {
			log.Printf("[%s] matchmake: join gid=%d refused for pid=%s (session full %d/%d)", env.Name, gid, redact.Tag(c.PID), curP, maxP)
			return errorResp(msg, rmc.ResultSessionFull)
		}
	}
	if !g.participants[c.PID] {
		if !env.versionFits(g, c.PID) {
			// Another version's session does not exist for this player: the same
			// answer as a gathering that is gone.
			log.Printf("[%s] matchmake: join gid=%d refused for pid=%s (version %s, theirs %s)", env.Name, gid, redact.Tag(c.PID), g.version, env.AppVersion(c.PID))
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if g.wiiuStation == "" && !env.canSeat(g, c) {
			log.Printf("[%s] matchmake: join gid=%d refused for pid=%s (incompatible NAT %s)", env.Name, gid, redact.Tag(c.PID), env.nat.get(c.PID))
			return errorResp(msg, rmc.ResultSessionVoid)
		}
	}
	leaveOtherGatherings(env, c.PID, gid)
	was := g.participants[c.PID]
	directOK := was || g.wiiuStation != "" || env.directCompatibleWith(g, c.PID)
	g.participants[c.PID] = true
	if !was {
		env.Network.Joins.Add(1)
		if !directOK {
			env.Network.RelayAdmitted.Add(1)
		}
		if g.wiiuStation != "" {
			g.sess.ApplicationBuffer[346] = 2
		} else {
			env.syncNativeRelayHosts(g)
			env.ensurePairRelays(gid, c.PID)
		}
	}
	if env.JoinMutePushes {
		// Muted: the seat is taken silently. Diagnostic only (see the
		// flag): whether the pushes themselves break this title's join.
	} else if env.JoinRecapParticipate {
		// The working server's measured pair: announce the joiner to everyone,
		// joiner included, then recap each existing participant to the
		// joiner. Pushed before the RMC answer, as measured. Also re-send on
		// explicit re-join (was == true) when a client retries after a failed
		// NAT punch without EndParticipation, so Pia does not stall 10 s.
		pids := participantPIDs(g)
		count := uint64(len(pids))
		for _, pid := range pids {
			env.notify(pid, notificationEvent{
				SourcePID: c.PID, Type: NotifyParticipate,
				Param1: uint64(gid), Param2: c.PID, Param3: count,
			})
		}
		for _, pid := range pids {
			if pid == c.PID {
				continue
			}
			env.notify(c.PID, notificationEvent{
				SourcePID: c.PID, Type: NotifyParticipate,
				Param1: uint64(gid), Param2: pid, Param3: count,
			})
		}
	} else if !was && !env.JoinMutePushes {
		// The pairing unblock: everyone already in the session is waiting on
		// this event, not on a poll.
		env.notifyGathering(gid, c.PID, notificationEvent{
			SourcePID: c.PID,
			Type:      NotifyParticipate,
			Param1:    uint64(gid),
			Param2:    c.PID,
		})
		env.notify(c.PID, notificationEvent{
			SourcePID: g.sess.OwnerPID,
			Type:      NotifyAddedToGathering,
			Param1:    uint64(gid),
			Param2:    c.PID,
		})
	}
	if msg.MethodID == 0x07 || msg.MethodID == 0x1E || (msg.MethodID == 0x3B && env.mk8dReady()) {
		// The plain, Ex and MK8D WithExtraParticipants joins answer with the
		// session key as a Buffer — not a bool and not a session. The NEX IDL
		// reads those replies as session_key (checked against NintendoClients'
		// IDL-generated matchmaking client), and PICO PARK joins with 0x1E and
		// rejects both of the other shapes game-side in under two seconds with
		// no follow-up. The 0x27 WithParam join below genuinely takes the
		// session, as Golf's private rooms show.
		if !was {
			g.sess.ParticipationCount++
		}
		log.Printf("[%s] matchmake: joined gid=%d pid=%s key=%dB", env.Name, gid, redact.Tag(c.PID), len(g.sess.SessionKey))
		env.eagleHandoff(gid, c.PID)
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.Buffer(g.sess.SessionKey)
			return w.Bytes()
		}())
	}
	if env.JoinEchoSession {
		if !was {
			g.sess.ParticipationCount++
		}
		echo := *g.sess
		if g.sess.ParticipationCount > 0 {
			echo.ParticipationCount = g.sess.ParticipationCount - 1
		}
		log.Printf("[%s] matchmake: joined gid=%d pid=%s count=%d", env.Name, gid, redact.Tag(c.PID), echo.ParticipationCount)
		env.eagleHandoff(gid, c.PID)
		return success(msg, echo.bytes())
	}
	if !was {
		g.sess.ParticipationCount++
	}
	log.Printf("[%s] matchmake: joined gid=%d pid=%s", env.Name, gid, redact.Tag(c.PID))
	env.eagleHandoff(gid, c.PID)
	return success(msg, func() []byte {
		w := rmc.NewWriter()
		w.Bool(true)
		return w.Bytes()
	}())
}

// leaveOtherGatherings drops pid from every gathering but keep: a console is
// in one lobby at a time game-side, so seating it here means it left the
// others there. Without this a console whose game moved on — a failed join it
// never backs out of server-side, a new room hosted while the old one still
// seats it — holds the old room open (and its ownership) indefinitely: the
// old room stays browsable although nobody is in it (PICO PARK 2026-10-12,
// gid 870838 surviving under a ghost owner while its players sat in 870839).
func leaveOtherGatherings(env *Env, pid uint64, keep uint32) {
	for gid := range env.Match.minecraftHosts {
		if gid != keep {
			env.leaveMinecraftHost(gid, pid)
		}
	}
	for _, other := range env.Match.all() {
		if other.sess.GID != keep && other.participants[pid] {
			leaveGathering(env, other.sess.GID, other, pid)
		}
	}
}

// migrateOwnership hands a gathering to another participant. The candidates the
// caller names are tried in order; a candidate who is not in the session is
// skipped rather than trusted. With nobody left the gathering goes, because an
// ownerless session is one nothing can ever tear down.
func migrateOwnership(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader, boolReply bool) []byte {
	gid, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	g, ok := env.Match.nativeRoom(gid, c.PID)
	if !ok {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	if g.sess.OwnerPID != c.PID {
		// Only the owner gives the gathering away.
		return errorResp(msg, rmc.ResultPermissionDenied)
	}
	candidates, _ := readPIDList(r)
	env.detachMinecraft(g, c.PID)
	next := firstOtherParticipant(g, c.PID, candidates)
	if next == 0 {
		env.codes.forget(gid)
		env.deleteGathering(gid)
		if boolReply {
			return boolTrue(msg)
		}
		return success(msg, nil)
	}
	g.sess.OwnerPID = next
	g.sess.HostPID = next
	env.notifyGathering(gid, 0, notificationEvent{
		SourcePID: c.PID,
		Type:      NotifyOwnershipChanged,
		Param1:    uint64(gid),
		Param2:    next,
	})
	log.Printf("[%s] matchmake: gid=%d owner %s -> %s", env.Name, gid, redact.Tag(c.PID), redact.Tag(next))
	if boolReply {
		return boolTrue(msg)
	}
	return success(msg, nil)
}

// migrateIfHostLeft moves ownership when the owner is the one leaving, so a
// session outlives its creator instead of stranding everyone still in it.
func migrateIfHostLeft(env *Env, gid uint32, g *gathering, leaving uint64) {
	if g.sess.OwnerPID != leaving {
		return
	}
	next := firstOtherParticipant(g, leaving, nil)
	if next == 0 {
		env.codes.forget(gid)
		env.deleteGathering(gid)
		return
	}
	g.sess.OwnerPID = next
	g.sess.HostPID = next
	env.notifyGathering(gid, 0, notificationEvent{
		SourcePID: leaving,
		Type:      NotifyOwnershipChanged,
		Param1:    uint64(gid),
		Param2:    next,
	})
}

// leaveGathering drops pid from a gathering with the same bookkeeping as an
// explicit leave: the participant is removed, the count follows, the rest are
// told, and ownership moves — or the gathering goes when nobody is left. It
// reports whether the gathering was deleted.
//
// Participate/CancelParticipation (0x15.0x0B/0x0C) used to skip all of this
// and only flip the map entry: a Cancel left the count up with nobody told
// and ownership never moving, while a Participate added an uncounted seat —
// so rooms stayed browsable after everyone had gone and counts drifted from
// the roster. EndParticipation and Disconnected share this helper so every
// leave path keeps the same contract.
func leaveGathering(env *Env, gid uint32, g *gathering, pid uint64) (deleted bool) {
	if !g.participants[pid] {
		return false
	}
	env.detachMinecraft(g, pid)
	env.dropPairRelays(gid, pid)
	delete(g.participants, pid)
	env.eagleDepart(gid, pid)
	if g.sess.ParticipationCount > 0 {
		g.sess.ParticipationCount--
	}
	env.notifyGathering(gid, pid, notificationEvent{
		SourcePID: pid,
		Type:      NotifyEndParticipation,
		Param1:    uint64(gid),
		Param2:    pid,
	})
	if len(g.participants) == 0 {
		env.codes.forget(gid)
		env.deleteGathering(gid)
		log.Printf("[%s] matchmake: gid=%d deleted (last participant left)", env.Name, gid)
		return true
	}
	env.syncNativeRelayHosts(g)
	migrateIfHostLeft(env, gid, g, pid)
	// A leave that skipped the old bookkeeping could leave the owner pointing
	// at someone no longer in the room; repair it while there is still
	// someone to hand to.
	if _, ok := g.participants[g.sess.OwnerPID]; !ok {
		if next := firstOtherParticipant(g, 0, nil); next != 0 {
			g.sess.OwnerPID = next
			g.sess.HostPID = next
			env.notifyGathering(gid, 0, notificationEvent{
				SourcePID: pid,
				Type:      NotifyOwnershipChanged,
				Param1:    uint64(gid),
				Param2:    next,
			})
		}
	}
	return false
}
func firstOtherParticipant(g *gathering, except uint64, candidates []uint64) uint64 {
	for _, pid := range candidates {
		if pid != except && g.participants[pid] {
			return pid
		}
	}
	for _, pid := range participantPIDs(g) {
		if pid != except {
			return pid
		}
	}
	return 0
}

// updateSessionPart applies 0x2C UpdateMatchmakeSessionPart. The wire body
// is an UpdateMatchmakeSessionParam: EVERY field is present, in order, and
// the modification flags say which ones to apply — they do not gate what is
// serialised. Measured on ACNH 3.0.3 (2026-09-22, gid=1, flags=0x4002, 93B):
// gid, flags, attributes[6], openParticipation, applicationBuffer,
// progressScore, matchmakeParam (struct-wrapped map), startedTime,
// userPassword, gameMode, description, min, max, matchmakeSystemType,
// participationPolicy, policyArgument, codeword. Reading only the flagged
// fields (the previous shape) took the attribute count as the bool and the
// zeroed attributes as the codeword, so the Dodo Code was six NULs and the
// island stayed closed — the "nobody can find my island" bug. Flag table:
// 0x1 attributes, 0x2 openParticipation, 0x4 applicationBuffer,
// 0x8 progressScore, 0x20/0x40 matchmakeParam, 0x80 startedTime,
// 0x100 userPassword, 0x200 gameMode, 0x400 description, 0x800 min,
// 0x1000 max, 0x2000 matchmakeSystemType, 0x4000 codeword.
func updateSessionPart(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	bad := func() []byte { return errorResp(msg, rmc.ResultInvalidArgument) }
	if _, _, err := r.StructHeader(); err != nil {
		return bad()
	}
	gid, err := r.U32()
	if err != nil {
		return bad()
	}
	flags, err := r.U32()
	if err != nil {
		return bad()
	}
	n, err := r.ListHeader()
	if err != nil {
		return bad()
	}
	attrs := make([]uint32, 0, n)
	for i := uint32(0); i < n; i++ {
		v, err := r.U32()
		if err != nil {
			return bad()
		}
		attrs = append(attrs, v)
	}
	open, err := r.Bool()
	if err != nil {
		return bad()
	}
	appBuf, err := r.Buffer()
	if err != nil {
		return bad()
	}
	progress, err := r.U8()
	if err != nil {
		return bad()
	}
	params, err := readStringVariantMap(r)
	if err != nil {
		return bad()
	}
	started, err := r.U64()
	if err != nil {
		return bad()
	}
	password, err := r.String()
	if err != nil {
		return bad()
	}
	gameMode, err := r.U32()
	if err != nil {
		return bad()
	}
	description, err := r.String()
	if err != nil {
		return bad()
	}
	minP, err := r.U16()
	if err != nil {
		return bad()
	}
	maxP, err := r.U16()
	if err != nil {
		return bad()
	}
	systemType, err := r.U32()
	if err != nil {
		return bad()
	}
	if _, err := r.U32(); err != nil { // participationPolicy
		return bad()
	}
	if _, err := r.U32(); err != nil { // policyArgument
		return bad()
	}
	codeword, err := r.String()
	if err != nil {
		return bad()
	}
	g, ok := env.Match.nativeRoom(gid, c.PID)
	if !ok {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	s := g.sess
	if flags&0x0001 != 0 {
		s.Attributes = attrs
	}
	if flags&0x0002 != 0 {
		env.Match.setOpen(g, open)
	}
	if flags&0x0004 != 0 {
		s.ApplicationBuffer = appBuf
	}
	if flags&0x0008 != 0 {
		s.ProgressScore = progress
	}
	if flags&0x0060 != 0 {
		s.MatchmakeParam = params
	}
	if flags&0x0080 != 0 {
		s.StartedTime = started
	}
	if flags&0x0100 != 0 {
		s.UserPassword = password
		s.UserPasswordEnabled = password != ""
	}
	if flags&0x0200 != 0 {
		s.GameMode = gameMode
	}
	if flags&0x0400 != 0 {
		s.Description = description
	}
	if flags&0x0800 != 0 {
		s.MinParticipants = minP
	}
	if flags&0x1000 != 0 {
		s.MaxParticipants = maxP
	}
	if flags&0x2000 != 0 {
		s.MatchmakeSystemType = systemType
	}
	if flags&0x4000 != 0 {
		s.CodeWord = codeword // ACNH's Dodo Code
	}
	log.Printf("[%s] matchmake: session part gid=%d flags=%#x open=%v codeword=%v", env.Name, gid, flags, s.OpenParticipation, s.CodeWord != "")
	return success(msg, nil)
}

// ---------------------------------------------------------------------------
// MatchMaking 0x15
// ---------------------------------------------------------------------------

func matchMakingHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x01: // RegisterGathering(Gathering) -> u32 gid
		// Bare Gathering (no matchmake fields): header + ten base fields.
		if _, _, err := r.StructHeader(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if _, _, err := r.StructHeader(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		sess := &Session{}
		var err error
		if _, err = r.U32(); err != nil { // client-proposed gid (ignored)
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.OwnerPID, err = r.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.HostPID, err = r.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.MinParticipants, err = r.U16(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.MaxParticipants, err = r.U16(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.ParticipationPolicy, err = r.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.PolicyArgument, err = r.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.Flags, err = r.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.State, err = r.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		if sess.Description, err = r.String(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		sess.OpenParticipation = true
		gid := env.Match.createFor(sess, c.PID)
		env.Network.Rooms.Add(1)
		if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
			g.participants[c.PID] = true
			g.version = env.AppVersion(c.PID)
			env.registerNativeRelay(g)
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U32(gid)
			return w.Bytes()
		}())

	case 0x02: // UnregisterGathering(gid) -> bool
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				if g.sess.OwnerPID != c.PID {
					log.Printf("[%s] matchmake: unregister gid=%d refused for non-owner pid=%s", env.Name, gid, redact.Tag(c.PID))
					return errorResp(msg, rmc.ResultPermissionDenied)
				}
				env.notifyGathering(gid, c.PID, notificationEvent{
					SourcePID: c.PID,
					Type:      NotifyGatheringUnregistered,
					Param1:    uint64(gid),
				})
				env.codes.forget(gid)
				env.deleteGathering(gid)
			}
		}
		return boolTrue(msg)

	case 0x03: // UnregisterGatherings(list<gid>) -> bool
		if n, err := r.ListHeader(); err == nil {
			for i := uint32(0); i < n; i++ {
				if gid, err := r.U32(); err == nil {
					if g, ok := env.Match.nativeRoom(gid, c.PID); ok && g.sess.OwnerPID == c.PID {
						env.notifyGathering(gid, c.PID, notificationEvent{
							SourcePID: c.PID,
							Type:      NotifyGatheringUnregistered,
							Param1:    uint64(gid),
						})
						env.codes.forget(gid)
						env.deleteGathering(gid)
					}
				}
			}
		}
		return boolTrue(msg)

	case 0x04: // UpdateGathering(gid, Gathering) -> bool
		return boolTrue(msg)

	case 0x0B, 0x0C: // Participate / CancelParticipation(gid, list<string>) -> bool
		if gid, err := r.U32(); err == nil {
			if msg.MethodID == 0x0C {
				env.leaveMinecraftHost(gid, c.PID)
			}
			if g, ok := env.Match.get(gid); ok {
				if !g.nativeVisible(c.PID) {
					return errorResp(msg, rmc.ResultSessionVoid)
				}
				if msg.MethodID == 0x0B {
					if !g.participants[c.PID] {
						if !env.canSeat(g, c) {
							log.Printf("[%s] matchmake: participate gid=%d refused for pid=%s (incompatible NAT %s)", env.Name, gid, redact.Tag(c.PID), env.nat.get(c.PID))
							return errorResp(msg, rmc.ResultSessionVoid)
						}
						directOK := env.directCompatibleWith(g, c.PID)
						g.participants[c.PID] = true
						g.sess.ParticipationCount++
						env.Network.Joins.Add(1)
						if !directOK {
							env.Network.RelayAdmitted.Add(1)
						}
						env.syncNativeRelayHosts(g)
						env.ensurePairRelays(gid, c.PID)
						env.eagleHandoff(gid, c.PID)
						env.notifyGathering(gid, c.PID, notificationEvent{
							SourcePID: c.PID,
							Type:      NotifyParticipate,
							Param1:    uint64(gid),
							Param2:    c.PID,
						})
					}
				} else {
					leaveGathering(env, gid, g, c.PID)
				}
			}
		}
		return boolTrue(msg)

	case 0x0D, 0x0F: // GetParticipants(gid) -> list<PID>; GetDetailedParticipants -> list<details>
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.lookupGathering(gid, c.PID)
		if !ok {
			return success(msg, func() []byte {
				w := rmc.NewWriter()
				w.EmptyList()
				return w.Bytes()
			}())
		}
		if msg.MethodID == 0x0D {
			return success(msg, func() []byte {
				w := rmc.NewWriter()
				writeParticipants(w, g)
				return w.Bytes()
			}())
		}
		// ParticipantDetails: (PID, string name, string message, u32 count)
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			pids := participantPIDs(g)
			w.List(len(pids))
			for _, pid := range pids {
				n := rmc.NewWriter()
				n.U64(pid)
				name := ""
				if env.Eagle {
					name = strconv.FormatUint(pid, 10)
				}
				n.String(name)
				n.String("")
				n.U32(1)
				w.Struct(1, n.Bytes())
			}
			return w.Bytes()
		}())

	case 0x10: // GetParticipantsURLs(gid) -> list<StationURL>
		return getParticipantsURLs(env, c, msg)

	case 0x15: // FindBySingleID(gid) -> (bool, GatheringHolder)
		// Minecraft resolves the world advertised in friend presence through
		// this method before joining. A permanent SessionVoid here rejected
		// every listed world, even while its host was still participating.
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.lookupGathering(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		sess := g.sess
		if g.wiiuStation != "" || env.SanitizeDetailFind {
			sess = scrubbed(sess)
		}
		body := sess.bytes()
		w := rmc.NewWriter()
		w.Bool(true)
		w.String("MatchmakeSession")
		w.U32(uint32(len(body) + 4))
		w.Buffer(body)
		return success(msg, w.Bytes())

	case 0x16: // FindByOwner -> list<holder>
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.EmptyList()
			return w.Bytes()
		}())

	case 0x1A: // LaunchSession(gid) -> bool
		return boolTrue(msg)

	case 0x1B, 0x1C: // UpdateSessionURL / GetSessionURL
		if msg.MethodID == 0x1C {
			return success(msg, func() []byte {
				w := rmc.NewWriter()
				w.String("")
				return w.Bytes()
			}())
		}
		return success(msg, nil)

	case 0x1D: // GetState(gid) -> u32
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U32(0)
			return w.Bytes()
		}())

	case 0x1E: // SetState(gid, u32)
		return success(msg, nil)

	case 0x21: // DeleteGathering(gid) -> bool
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				if g.sess.OwnerPID != c.PID {
					log.Printf("[%s] matchmake: delete gid=%d refused for non-owner pid=%s", env.Name, gid, redact.Tag(c.PID))
					return errorResp(msg, rmc.ResultPermissionDenied)
				}
				env.notifyGathering(gid, c.PID, notificationEvent{
					SourcePID: c.PID,
					Type:      NotifyGatheringUnregistered,
					Param1:    uint64(gid),
				})
				env.codes.forget(gid)
				env.deleteGathering(gid)
			}
		}
		return boolTrue(msg)

	case 0x24: // MigrateGatheringOwnershipV1(gid, list<PID> candidates)
		return migrateOwnership(env, c, msg, r, false)

	case 0x2C: // MigrateGatheringOwnership(gid, list<PID> candidates, bool)
		return migrateOwnership(env, c, msg, r, true)

	case 0x2B: // UpdateGatheringOwnership(gid, bool participantsOnly) -> bool
		return migrateOwnership(env, c, msg, r, true)

	case 0x28, 0x2A: // UpdateSessionHostV1 / UpdateSessionHost(gid, …)
		// The caller is claiming the host role for itself.
		if gid, err := r.U32(); err == nil {
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok && g.participants[c.PID] {
				if g.sess.HostPID != c.PID {
					env.detachMinecraft(g, g.sess.HostPID)
				}
				g.sess.HostPID = c.PID
				env.notifyGathering(gid, c.PID, notificationEvent{
					SourcePID: c.PID,
					Type:      NotifyHostChanged,
					Param1:    uint64(gid),
					Param2:    c.PID,
				})
			}
		}
		return success(msg, nil)

	case 0x29: // GetSessionURLs(gid) -> list<URL>
		// How a joiner learns where the host is: the HOST's station URLs.
		// Critical: wait for the host's ReplaceURL (which carries the post-NAT
		// UDP port and RVCID). Without it, the joiner gets the host's TCP port
		// and the P2P probe never lands. OpenPak waits up to 2.5s polling
		// every 100ms for the host to report ReplaceURL.
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.lookupGathering(gid, c.PID)
		if !ok {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if !g.participants[c.PID] {
			return errorResp(msg, rmc.ResultPermissionDenied)
		}
		if g.wiiuStation != "" {
			return minecraftStationResponse(msg, g.wiiuStation)
		}
		if g.sess.HostPID != c.PID && g.sess.OwnerPID != c.PID && !env.canSeat(g, c) {
			log.Printf("[%s] matchmake: evicting pid=%s from gid=%d before GetSessionURLs (incompatible NAT %s)", env.Name, redact.Tag(c.PID), gid, env.nat.get(c.PID))
			leaveGathering(env, gid, g, c.PID)
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		peer, connected := env.push.connection(g.sess.HostPID)
		if !connected {
			return emptyList(msg)
		}
		diagStations(env, c.PID, "session-urls", peer.Stations())
		if err := env.ensureStationLease(peer); err != nil {
			return errorResp(msg, rmc.ResultServiceUnavailable)
		}
		raw := stationURLListWithHostWait(env, peer)
		g, ok = env.Match.nativeRoom(gid, c.PID)
		if !ok || !g.participants[c.PID] {
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if g.sess.HostPID != c.PID && g.sess.OwnerPID != c.PID && !env.canSeat(g, c) {
			log.Printf("[%s] matchmake: evicting pid=%s from gid=%d after host wait (incompatible NAT %s)", env.Name, redact.Tag(c.PID), gid, env.nat.get(c.PID))
			leaveGathering(env, gid, g, c.PID)
			return errorResp(msg, rmc.ResultSessionVoid)
		}
		if relay := env.relayStationFor(gid, c.PID, g.sess.HostPID); relay != "" {
			raw = appendStationURL(raw, relay)
		}
		return success(msg, raw)

	default:
		return notImplemented(env, msg)
	}
}

// ---------------------------------------------------------------------------
// MatchMakingExt 0x32
// ---------------------------------------------------------------------------

func matchMakingExtHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	switch msg.MethodID {
	case 0x01: // EndParticipation(gid, string) -> bool
		if gid, err := r.U32(); err == nil {
			env.leaveMinecraftHost(gid, c.PID)
			if g, ok := env.Match.nativeRoom(gid, c.PID); ok {
				leaveGathering(env, gid, g, c.PID)
			}
		}
		return boolTrue(msg)

	case 0x02: // GetParticipants(gid, bool) -> list<PID>
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		g, ok := env.lookupGathering(gid, c.PID)
		if !ok {
			return success(msg, func() []byte {
				w := rmc.NewWriter()
				w.EmptyList()
				return w.Bytes()
			}())
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			writeParticipants(w, g)
			return w.Bytes()
		}())

	case 0x03: // GetDetailedParticipants -> list<details>
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.EmptyList()
			return w.Bytes()
		}())

	case 0x04: // GetParticipantsURLs(list<gid>) -> list<GatheringURLs>
		return getParticipantsURLsExt(env, c, msg)

	case 0x05: // GetGatheringRelations(gid, pid, option) -> map<u32, list<u32>>
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.EmptyList() // empty map
			return w.Bytes()
		}())

	case 0x06: // DeleteFromDeletions
		return success(msg, nil)

	default:
		return notImplemented(env, msg)
	}
}

// ---------------------------------------------------------------------------
// body helpers
// ---------------------------------------------------------------------------

func boolTrue(msg *rmc.RMCMessage) []byte {
	return success(msg, func() []byte {
		w := rmc.NewWriter()
		w.Bool(true)
		return w.Bytes()
	}())
}

func sessionList(sessions []*Session) []byte {
	w := rmc.NewWriter()
	w.List(len(sessions))
	for _, s := range sessions {
		s.write(w)
	}
	return w.Bytes()
}

type browseCriteria struct {
	Attribs               []string
	GameMode              string
	MinParticipants       string
	MaxParticipants       string
	MatchmakeSystemType   string
	VacantOnly            bool
	ExcludeLocked         bool
	ExcludeNonHostPID     bool
	SelectionMethod       uint32
	VacantParticipants    uint16
	ExcludeUserPassword   bool
	ExcludeSystemPassword bool
	ReferGID              uint32
	CodeWord              string
}

// readBrowseCriteria parses one MatchmakeSessionSearchCriteria (NEX 4.0.0
// layout: attribs, gameMode, min, max, system, three bools, selection
// method, vacant participants, param map, two bools, refer gid, codeword,
// result range). The bool distinguishes a parse failure from a public search.
func readBrowseCriteria(r *rmc.Reader) (browseCriteria, bool) {
	var out browseCriteria
	_, cr, err := r.Struct()
	if err != nil {
		return out, false
	}
	n, err := cr.ListHeader()
	if err != nil {
		return out, false
	}
	out.Attribs = make([]string, 0, min(int(n), 16))
	for i := uint32(0); i < n; i++ {
		s, err := cr.String()
		if err != nil {
			return out, false
		}
		if len(out.Attribs) < 16 {
			out.Attribs = append(out.Attribs, s)
		}
	}
	if out.GameMode, err = cr.String(); err != nil {
		return out, false
	}
	if out.MinParticipants, err = cr.String(); err != nil {
		return out, false
	}
	if out.MaxParticipants, err = cr.String(); err != nil {
		return out, false
	}
	if out.MatchmakeSystemType, err = cr.String(); err != nil {
		return out, false
	}
	if out.VacantOnly, err = cr.Bool(); err != nil {
		return out, false
	}
	if out.ExcludeLocked, err = cr.Bool(); err != nil {
		return out, false
	}
	if out.ExcludeNonHostPID, err = cr.Bool(); err != nil {
		return out, false
	}
	if out.SelectionMethod, err = cr.U32(); err != nil {
		return out, false
	}
	if out.VacantParticipants, err = cr.U16(); err != nil {
		return out, false
	}
	if _, err := readStringVariantMap(cr); err != nil {
		return out, false
	}
	if out.ExcludeUserPassword, err = cr.Bool(); err != nil {
		return out, false
	}
	if out.ExcludeSystemPassword, err = cr.Bool(); err != nil {
		return out, false
	}
	if out.ReferGID, err = cr.U32(); err != nil {
		return out, false
	}
	if out.CodeWord, err = cr.String(); err != nil {
		return out, false
	}
	return out, true
}

// criteriaCodeword reads only the codeword from one MatchmakeSessionSearchCriteria.
func criteriaCodeword(r *rmc.Reader) (string, bool) {
	bc, ok := readBrowseCriteria(r)
	return bc.CodeWord, ok
}

// browseResponse: BrowseMatchmakeSession*(criteria, resultRange) ->
// (ResultRange, list<session>).
func browseResponse(msg *rmc.RMCMessage, sessions []*Session) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(0)
		w.U32(uint32(len(sessions)))
	})
	w.List(len(sessions))
	for _, s := range sessions {
		s.write(w)
	}
	return success(msg, w.Bytes())
}

// browseWithURLsResponse: + list<list<URL>> after the sessions.
func browseWithURLsResponse(msg *rmc.RMCMessage, sessions []*Session) []byte {
	w := rmc.NewWriter()
	w.StructOf(1, func(w *rmc.Writer) {
		w.U32(0)
		w.U32(uint32(len(sessions)))
	})
	w.List(len(sessions))
	for _, s := range sessions {
		s.write(w)
	}
	w.List(len(sessions))
	for range sessions {
		w.EmptyList()
	}
	return success(msg, w.Bytes())
}

// scrubbed copies a session without the two fields that are secrets to anyone
// not already in it. The session KEY stays where the caller is a participant —
// island visits need it — and is stripped on the by-id reads.
func scrubbed(s *Session) *Session {
	c := *s
	c.SessionKey = nil
	c.UserPassword = ""
	return &c
}

// participantResultList: FindMatchmakeSessionByParticipant ->
// list<struct { PID u64, session }>. An empty PID list means "any session with
// room", which is how a console asks to be placed anywhere. The PID reported is
// the session's HOST — that is who the caller will be joining, and what the
// client uses to identify the game. The user password is stripped; the session
// key is not, because the joiner needs it.
func participantResultList(env *Env, c *prudplite.Connection, pids []uint64) []byte {
	type pair struct {
		pid uint64
		s   *Session
	}
	var pairs []pair
	seenGID := map[uint32]bool{}
	type pidGID struct {
		pid uint64
		gid uint32
	}
	seenPair := map[pidGID]bool{}

	if len(pids) == 0 {
		for _, g := range env.Match.all() {
			if len(g.participants) == 0 || g.participants[c.PID] {
				continue // never offer the caller the session it is already in
			}
			if !env.canSeat(g, c) {
				continue
			}
			if seenGID[g.sess.GID] {
				continue
			}
			seenGID[g.sess.GID] = true
			clone := *g.sess
			clone.UserPassword = ""
			pairs = append(pairs, pair{g.sess.OwnerPID, &clone})
		}
	} else {
		for _, pid := range pids {
			for _, g := range env.Match.byAge() {
				if !g.nativeVisible(c.PID) || !g.participants[pid] {
					continue
				}
				if env.Name == "super-smash-bros-ultimate" && g.auto {
					continue
				}
				s := g.sess
				key := pidGID{pid: pid, gid: s.GID}
				if seenPair[key] {
					continue
				}
				seenPair[key] = true
				clone := *s
				clone.UserPassword = ""
				pairs = append(pairs, pair{pid, &clone})
			}
		}
	}

	w := rmc.NewWriter()
	w.List(len(pairs))
	for _, p := range pairs {
		n := rmc.NewWriter()
		n.U64(p.pid)
		p.s.write(n)
		w.Struct(1, n.Bytes())
	}
	return w.Bytes()
}

// playingSessionList: GetPlayingSession -> list<struct { PID, session }>.
func playingSessionList(env *Env, viewer uint64, pids []uint64) []byte {
	if len(pids) == 0 {
		pids = []uint64{0}
	}
	var out []struct {
		pid uint64
		s   *Session
	}
	seen := map[uint32]bool{}
	for _, pid := range pids {
		for _, s := range env.Match.sessionsFor(pid, viewer) {
			if !seen[s.GID] {
				seen[s.GID] = true
				out = append(out, struct {
					pid uint64
					s   *Session
				}{pid, s})
			}
		}
	}
	w := rmc.NewWriter()
	w.List(len(out))
	for _, p := range out {
		n := rmc.NewWriter()
		n.U64(p.pid)
		p.s.write(n)
		w.Struct(1, n.Bytes())
	}
	return w.Bytes()
}

// simplePlayingSessionList: list<struct { PID, gid, gameMode, attribute0 }>.
func simplePlayingSessionList(env *Env, viewer uint64, pids []uint64) []byte {
	type sps struct {
		pid uint64
		s   *Session
	}
	var out []sps
	for _, pid := range pids {
		for _, s := range env.Match.sessionsFor(pid, viewer) {
			out = append(out, sps{pid, s})
		}
	}
	w := rmc.NewWriter()
	w.List(len(out))
	for _, e := range out {
		n := rmc.NewWriter()
		n.U64(e.pid)
		n.U32(e.s.GID)
		n.U32(e.s.GameMode)
		attr0 := uint32(0)
		if len(e.s.Attributes) > 0 {
			attr0 = e.s.Attributes[0]
		}
		n.U32(attr0)
		w.Struct(1, n.Bytes())
	}
	return w.Bytes()
}

func participantPIDs(g *gathering) []uint64 {
	out := make([]uint64, 0, len(g.participants))
	for pid := range g.participants {
		out = append(out, pid)
	}
	// Map order is random per call; every console must see the same roster.
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

func writeParticipants(w *rmc.Writer, g *gathering) {
	pids := participantPIDs(g)
	w.List(len(pids))
	for _, pid := range pids {
		w.U64(pid)
	}
}

func readPIDList(r *rmc.Reader) ([]uint64, error) {
	n, err := r.ListHeader()
	if err != nil {
		return nil, err
	}
	out := make([]uint64, 0, min(int(n), 1024))
	for i := uint32(0); i < n; i++ {
		pid, err := r.U64()
		if err != nil {
			return nil, err
		}
		out = append(out, pid)
	}
	return out, nil
}

// readSessionFromHolder parses a GatheringHolder: string class name, u32
// length, u32 buffer length, session structure.
func readSessionFromHolder(r *rmc.Reader) (*Session, error) {
	name, err := r.String()
	if err != nil {
		return nil, err
	}
	if _, err := r.U32(); err != nil {
		return nil, err
	}
	if _, err := r.U32(); err != nil {
		return nil, err
	}
	if name != "MatchmakeSession" && name != "Gathering" {
		// Communities arrive as other class names; parsed as sessions they
		// desync — refuse rather than guess.
		return nil, errUnknownHolder
	}
	return readSession(r)
}

type holderError string

func (e holderError) Error() string { return string(e) }

const errUnknownHolder = holderError("unknown gathering holder class")

// readSessionInParam parses CreateMatchmakeSessionWithParam: the param
// structure wraps the session as its first field.
func readSessionInParam(r *rmc.Reader) (*Session, error) {
	if _, _, err := r.StructHeader(); err != nil {
		return nil, err
	}
	return readSession(r)
}

// getParticipantsURLs implements MatchMaking 0x15 method 0x10:
// GetParticipantsURLs(gid) -> list<StationURL>. The list is flat: a nested
// per-participant list makes the client read its count as a string length and
// reject the endpoints before starting a peer connection.
func getParticipantsURLs(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	gid, err := r.U32()
	if err != nil || r.Remaining() != 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	g, ok := env.lookupGathering(gid, c.PID)
	if !ok {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	if !g.participants[c.PID] {
		return errorResp(msg, rmc.ResultPermissionDenied)
	}
	if g.wiiuStation != "" {
		return minecraftStationResponse(msg, g.wiiuStation)
	}
	if g.sess.HostPID != c.PID && g.sess.OwnerPID != c.PID && !env.canSeat(g, c) {
		log.Printf("[%s] matchmake: evicting pid=%s from gid=%d before GetParticipantsURLs (incompatible NAT %s)", env.Name, redact.Tag(c.PID), gid, env.nat.get(c.PID))
		leaveGathering(env, gid, g, c.PID)
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	stations, err := gatheringStationURLs(env, g, c.PID)
	if err != nil {
		return errorResp(msg, rmc.ResultServiceUnavailable)
	}
	diagStations(env, c.PID, "participants-urls", stations)
	w := rmc.NewWriter()
	w.List(len(stations))
	for _, station := range stations {
		w.String(station)
	}
	return success(msg, w.Bytes())
}

// gatheringStationURLs preserves all peer candidates as one flat list. A
// missing or disconnected participant contributes no candidates, not a nested
// empty list. When self is non-zero (MatchMaking 0x15/0x10), the caller's own
// stations are omitted: NEX NATTraversalClient::StartNATSession probes every
// RVCID returned by GetParticipantsURLs without filtering out self, so
// including the caller makes it try to hole-punch itself, time out after 10 s
// with detail=200, and abort the join (Rivals of Aether, openpak/prds#58).
// With relay use enabled, each other participant's bound pair-relay station is
// appended for self, so the caller probes the relay alongside direct paths.
func gatheringStationURLs(env *Env, g *gathering, self uint64) ([]string, error) {
	if g == nil {
		return nil, nil
	}
	var stations []string
	for _, pid := range participantPIDs(g) {
		if self != 0 && pid == self {
			continue
		}
		if seat := g.minecraft; seat != nil && seat.peer.Guest == pid {
			stations = append(stations, seat.station)
			continue
		}
		if peer, connected := env.push.connection(pid); connected {
			if err := env.ensureStationLease(peer); err != nil {
				return nil, err
			}
			stations = append(stations, peer.Stations()...)
			if self != 0 {
				if relay := env.relayStationFor(g.sess.GID, self, pid); relay != "" {
					stations = append(stations, relay)
				}
			}
		}
	}
	return stations, nil
}

// getParticipantsURLsExt implements MatchMakingExt 0x32 method 0x04:
// GetParticipantsURLs(list<u32 gid>) -> list<GatheringURLs>.
// GatheringURLs is a structure containing the gathering ID and a flat URL list.
func getParticipantsURLsExt(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	n, err := r.ListHeader()
	if err != nil || n > 4096 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	gids := make([]uint32, 0, n)
	for range n {
		gid, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		gids = append(gids, gid)
	}
	if r.Remaining() != 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	w := rmc.NewWriter()
	w.List(len(gids))
	for _, gid := range gids {
		g, _ := env.Match.nativeRoom(gid, c.PID)
		// Keep the existing extended direct list (including self). Only
		// seated callers receive their own pair-specific candidates.
		stations, err := gatheringStationURLs(env, g, 0)
		if err != nil {
			return errorResp(msg, rmc.ResultServiceUnavailable)
		}
		if env.UseRelay && g != nil && g.participants[c.PID] {
			for _, peer := range participantPIDs(g) {
				if url := env.relayStationFor(gid, c.PID, peer); url != "" {
					stations = append(stations, url)
				}
			}
		}
		entry := rmc.NewWriter()
		entry.U32(gid)
		entry.List(len(stations))
		for _, station := range stations {
			entry.String(station)
		}
		w.Struct(0, entry.Bytes())
	}
	return success(msg, w.Bytes())
}
