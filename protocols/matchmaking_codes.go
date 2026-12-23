// Room codes and the two methods that share a number.
//
// A room code is the short string a player reads out so a friend can join
// directly: Mario Kart's private room (0x44 create, 0x45 resolve) and Smash's
// arena (0x37, 0x38) are the same pair of structures under different numbers.
// Create answers (String code, DateTime); resolve answers a bare u32 gathering
// id, so a caller can go straight to FindMatchmakeSessionBySingleGatheringID.
package protocols

import (
	"crypto/rand"
	"log"
	"strings"
	"sync"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// Keep codes pronounceable and compatible with the Deluxe keyboard, which disables Z.
const codeAlphabet = "ABCDEFGHJKLMNPQRTUVWXY2346789"

// codeLength is five: the length a known-working server issues to
// Mario Kart and Smash, and the length its resolve path expects back
// (measured 2026-09-17). Six was our own
// choice and no console had ever been shown one. 29^5 is about 20 million.
const codeLength = 5

// codeStore maps room codes to gatherings.
type codeStore struct {
	mu     sync.Mutex
	byCode map[string]uint32
	byGID  map[uint32]string
}

// assign mints a code for a gathering, or returns the one it already has so a
// second call does not orphan the first code.
func (cs *codeStore) assign(gid uint32) string {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if cs.byCode == nil {
		cs.byCode, cs.byGID = map[string]uint32{}, map[uint32]string{}
	}
	if existing, ok := cs.byGID[gid]; ok {
		return existing
	}
	for range 16 { // collisions are rare; give up rather than loop forever
		code := randomCode()
		if _, taken := cs.byCode[code]; taken {
			continue
		}
		cs.byCode[code] = gid
		cs.byGID[gid] = code
		return code
	}
	return ""
}

func (cs *codeStore) resolve(code string) (uint32, bool) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	gid, ok := cs.byCode[strings.ToUpper(strings.TrimSpace(code))]
	return gid, ok
}

// hasGID reports whether gid currently has a room code assigned (e.g. a Smash
// Battle Arena ID created via 0x6D/0x37).
func (cs *codeStore) hasGID(gid uint32) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	_, ok := cs.byGID[gid]
	return ok
}

// forget drops a gathering's code when the gathering goes.
func (cs *codeStore) forget(gid uint32) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	if code, ok := cs.byGID[gid]; ok {
		delete(cs.byCode, code)
		delete(cs.byGID, gid)
	}
}

func randomCode() string {
	b := make([]byte, codeLength)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	out := make([]byte, codeLength)
	for i, v := range b {
		out[i] = codeAlphabet[int(v)%len(codeAlphabet)]
	}
	return string(out)
}

// createRoomCode mints a code for the caller's current session.
func createRoomCode(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	var gid uint32
	for _, s := range env.Match.sessionsOf(c.PID) {
		gid = s.GID
		break
	}
	if gid == 0 {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	code := env.codes.assign(gid)
	if code == "" {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	log.Printf("[%s] room code -> gid=%d pid=%s", env.Name, gid, redact.Tag(c.PID))
	// The answer is a STRUCTURE — header, then (String code, DateTime) — like
	// every other compound value on this wire. Sent bare, MK8D 3.0.5 left its
	// freshly created room 0.2 s after reading it (2026-09-17).
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(code)
		w.U64(nowDateTime())
	})
	return success(msg, w.Bytes())
}

// resolveRoomCode turns a code back into a gathering id.
func resolveRoomCode(env *Env, viewer uint64, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	// The code arrives as a bare string or inside a structure header, depending
	// on the title. A bare string of codeLength reads as u16 length = codeLength+1;
	// anything else is the header, skipped.
	body := msg.Body
	if len(body) >= 2 && int(body[0])|int(body[1])<<8 != codeLength+1 && len(body) > 5 {
		r = rmc.NewReader(body[5:])
	}
	code, err := r.String()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	gid, ok := env.codes.resolve(code)
	if !ok {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	g, live := env.Match.get(gid)
	if !live {
		env.codes.forget(gid)
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	if !g.nativeVisible(viewer) {
		return errorResp(msg, rmc.ResultSessionVoid)
	}
	w := rmc.NewWriter()
	w.U32(gid)
	return success(msg, w.Bytes())
}

// probeOrTournaments answers 0x6D/0x3A, which two titles use for two unrelated
// things. Smash sends a u32 queue mode just before AutoMatchmake and expects a
// u32 queue group back (falling back to 2 when absent or zero). Mario Kart
// sends it as "give me these tournaments": a u32 count followed by that many
// u32 ids, so the body is exactly 4+4n bytes, and it wants a LIST back —
// answering 2 there makes it read two entries that are not in the buffer.
func probeOrTournaments(env *Env, msg *rmc.RMCMessage) []byte {
	if env.Name == "super-smash-bros-ultimate" {
		group := uint32(2)
		if len(msg.Body) >= 4 {
			if mode, err := rmc.NewReader(msg.Body).U32(); err == nil && mode != 0 {
				group = mode
			}
		}
		w := rmc.NewWriter()
		w.U32(group)
		return success(msg, w.Bytes())
	}
	if isTournamentIDList(msg.Body) {
		if env.mk8dReady() {
			ids, err := readTournamentIDList(msg.Body)
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument)
			}
			if len(ids) > 0 {
				ctx, cancel := ctxDB()
				stored, err := env.MK8D.GetTournamentsByIDs(ctx, ids)
				cancel()
				if err == nil {
					w := rmc.NewWriter()
					w.List(len(stored))
					for _, t := range stored {
						w.Struct(t.Version, TournamentWithID(t.Blob, t.ID))
					}
					return success(msg, w.Bytes())
				}
			}
		}
		return emptyList(msg)
	}
	w := rmc.NewWriter()
	w.U32(2)
	return success(msg, w.Bytes())
}

// isTournamentIDList reports whether the body is exactly a u32 count followed
// by that many u32 ids.
func isTournamentIDList(body []byte) bool {
	if len(body) < 4 {
		return false
	}
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n > 256 {
		return false
	}
	return len(body) == 4+4*int(n)
}

func readTournamentIDList(body []byte) ([]uint32, error) {
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n > 256 {
		return nil, errBadList
	}
	out := make([]uint32, 0, n)
	for range n {
		id, err := r.U32()
		if err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Tournaments
// ---------------------------------------------------------------------------

// tournament is one stored tournament. The descriptor is OPAQUE: the console
// sends a structure we have no need to understand, and the only thing the
// server owes it is to hand back exactly what it was given. Parsing it would
// buy nothing and would be one more shape to get wrong.
type tournament struct {
	id      uint32
	owner   uint64
	version uint8
	blob    []byte
}

// tournamentStore holds a title's tournaments in memory; the Env writes them through to the
// score store's blob table (persist.go) and loads them back after a restart.
type tournamentStore struct {
	mu   sync.Mutex
	next uint32
	byID map[uint32]tournament
}

// maxTournaments bounds the store and the search answer. The list is a reply to
// an unauthenticated-ish query and a console will not page through thousands.
const maxTournaments = 100

func (ts *tournamentStore) create(owner uint64, version uint8, blob []byte) tournament {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.byID == nil {
		ts.byID = map[uint32]tournament{}
	}
	ts.next++
	t := tournament{id: ts.next, owner: owner, version: version, blob: append([]byte(nil), blob...)}
	ts.byID[t.id] = t
	return t
}

func (ts *tournamentStore) get(id uint32) (tournament, bool) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.byID[id]
	return t, ok
}

func (ts *tournamentStore) all() []tournament {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	out := make([]tournament, 0, len(ts.byID))
	for _, t := range ts.byID {
		out = append(out, t)
		if len(out) == maxTournaments {
			break
		}
	}
	return out
}

// remove deletes a tournament, but only for its owner. Ids are sequential
// integers, so without the check anyone could delete somebody else's tournament
// by guessing one.
func (ts *tournamentStore) remove(id uint32, pid uint64) bool {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	t, ok := ts.byID[id]
	if !ok || t.owner != pid {
		return false
	}
	delete(ts.byID, id)
	return true
}

// createTournament stores the descriptor and echoes it back framed the way it
// arrived: u8 version, u32 length, contents.
func createTournament(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	version, length, err := r.StructHeader()
	if err != nil || length == 0 || int(length) > r.Remaining() {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	blob := make([]byte, length)
	for i := range blob {
		b, err := r.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		blob[i] = b
	}
	logHex(env, c.PID, "TournamentCreate descriptor", blob)
	var t tournament
	if env.mk8dReady() {
		// Durable: the store hands out the id, which also lands in the
		// descriptor when the console left its object id at 0.
		ctx, cancel := ctxDB()
		id, err := env.MK8D.SaveTournament(ctx, c.PID, version, blob)
		cancel()
		if err != nil {
			log.Printf("[%s] mk8d: save tournament: %v", env.Name, err)
			return errorResp(msg, rmc.ResultInvalidArgument)
		}
		echo := TournamentWithID(blob, id)
		ctx, cancel = ctxDB()
		stored, err := env.MK8D.GetTournamentsByIDs(ctx, []uint32{id})
		cancel()
		if err != nil {
			log.Printf("[%s] mk8d: reload tournament %d: %v", env.Name, id, err)
		} else if len(stored) == 1 {
			version = stored[0].Version
			echo = TournamentWithID(stored[0].Blob, id)
		}
		t = tournament{id: id, owner: c.PID, version: version, blob: echo}
	} else {
		env.hydrate()
		t = env.tournaments.create(c.PID, version, blob)
		env.keepTournament(t)
	}
	log.Printf("[%s] tournament %d created by pid=%s (%d bytes)", env.Name, t.id, redact.Tag(c.PID), len(t.blob))

	w := rmc.NewWriter()
	w.Struct(t.version, t.blob)
	return success(msg, w.Bytes())
}

// createTournamentMK8D handles 0x6D/0x36 CreateSimpleSearchObject -> u32 id.
func createTournamentMK8D(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	version, blob, err := readTournamentBlob(r)
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	logHex(env, c.PID, "CreateSimpleSearchObject", blob)
	ctx, cancel := ctxDB()
	id, err := env.MK8D.SaveTournament(ctx, c.PID, version, blob)
	cancel()
	if err != nil {
		log.Printf("[%s] mk8d: create tournament: %v", env.Name, err)
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	w := rmc.NewWriter()
	w.U32(id)
	return success(msg, w.Bytes())
}

// updateTournamentMK8D handles 0x6D/0x37 UpdateSimpleSearchObject(id, obj) -> void.
func updateTournamentMK8D(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	id, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	version, blob, err := readTournamentBlob(r)
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	ctx, cancel := ctxDB()
	ok, err := env.MK8D.UpdateTournament(ctx, id, c.PID, version, blob)
	cancel()
	if err != nil {
		log.Printf("[%s] mk8d: update tournament %d: %v", env.Name, id, err)
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	if !ok {
		return errorResp(msg, rmc.ResultPermissionDenied)
	}
	return success(msg, nil)
}

func readTournamentBlob(r *rmc.Reader) (uint8, []byte, error) {
	version, length, err := r.StructHeader()
	if err != nil || length == 0 || int(length) > r.Remaining() {
		return 0, nil, errBadList
	}
	blob := make([]byte, length)
	for i := range blob {
		b, err := r.U8()
		if err != nil {
			return 0, nil, err
		}
		blob[i] = b
	}
	return version, blob, nil
}

// searchTournaments answers the list: u32 count, then each entry framed.
func searchTournaments(env *Env, msg *rmc.RMCMessage) []byte {
	env.hydrate()
	all := env.tournaments.all()
	if env.mk8dReady() {
		var stored []MK8DTournament
		var err error
		ctx, cancel := ctxDB()
		if len(msg.Body) > 0 {
			q, perr := readMK8DSearchParam(msg.Body)
			if perr != nil {
				cancel()
				return errorResp(msg, rmc.ResultInvalidArgument)
			}
			stored, err = env.MK8D.SearchTournaments(ctx, q)
			owner := "0"
			if q.Owner != 0 {
				owner = redact.Tag(q.Owner)
			}
			dt := "none"
			if !q.DateTime.IsZero() && q.DateTime.Year() < 9999 {
				dt = q.DateTime.UTC().Format(time.RFC3339)
			}
			log.Printf("[%s] mk8d: search id=%d owner=%s code=%q dt=%s conds=%d hits=%d",
				env.Name, q.ID, owner, q.Code, dt, len(q.Conditions), len(stored))
		} else {
			stored, err = env.MK8D.ListTournaments(ctx, maxTournaments)
		}
		cancel()
		if err == nil {
			all = all[:0]
			for _, t := range stored {
				all = append(all, tournament{id: t.ID, owner: t.Owner, version: t.Version, blob: TournamentWithID(t.Blob, t.ID)})
			}
		}
	}
	w := rmc.NewWriter()
	w.List(len(all))
	for _, t := range all {
		w.Struct(t.version, t.blob)
	}
	return success(msg, w.Bytes())
}

func readMK8DSearchParam(body []byte) (MK8DTournamentSearch, error) {
	var q MK8DTournamentSearch
	_, s, err := rmc.NewReader(body).Struct()
	if err != nil {
		return q, err
	}
	if q.ID, err = s.U32(); err != nil {
		return q, err
	}
	if q.Owner, err = s.U64(); err != nil {
		return q, err
	}
	n, err := s.ListHeader()
	if err != nil || n > 64 {
		return q, errBadList
	}
	for range n {
		_, c, err := s.Struct()
		if err != nil {
			return q, err
		}
		val, err := c.U32()
		if err != nil {
			return q, err
		}
		op, err := c.U32()
		if err != nil {
			return q, err
		}
		q.Conditions = append(q.Conditions, MK8DSearchCondition{Value: val, Operator: op})
	}
	if q.Code, err = s.String(); err != nil {
		return q, err
	}
	q.Code = strings.ReplaceAll(strings.TrimSpace(q.Code), "-", "")
	q.Offset, q.Limit, err = readResultRange(s)
	if err != nil {
		return q, err
	}
	if s.Remaining() >= 8 {
		if dt, err := s.U64(); err == nil && dt != 0 {
			if t := switchnex.ParseDateTime(dt); !t.IsZero() && t.Year() < 9999 {
				q.DateTime = t
			}
		}
	}
	return q, nil
}

func registerFavoriteTournament(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	logHex(env, c.PID, "RegisterFavoriteTournament", msg.Body)
	id, err := rmc.NewReader(msg.Body).U32()
	if err != nil || id == 0 {
		log.Printf("[%s] mk8d: register favorite invalid arg: id=%d err=%v", env.Name, id, err)
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	ctx, cancel := ctxDB()
	err = env.MK8D.RegisterFavoriteTournament(ctx, c.PID, id)
	cancel()
	if err != nil {
		log.Printf("[%s] mk8d: register favorite db error: id=%d err=%v", env.Name, id, err)
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	return success(msg, nil)
}

func unregisterFavoriteTournament(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	id, err := rmc.NewReader(msg.Body).U32()
	if err != nil || id == 0 {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	ctx, cancel := ctxDB()
	err = env.MK8D.UnregisterFavoriteTournament(ctx, c.PID, id)
	cancel()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	return success(msg, nil)
}

func getFavoriteTournaments(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	ctx, cancel := ctxDB()
	ids, err := env.MK8D.FavoriteTournaments(ctx, c.PID)
	cancel()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	if len(ids) == 0 {
		return emptyList(msg)
	}
	ctx, cancel = ctxDB()
	stored, err := env.MK8D.GetTournamentsByIDs(ctx, ids)
	cancel()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	byID := make(map[uint32]MK8DTournament, len(stored))
	for _, t := range stored {
		byID[t.ID] = t
	}
	ordered := make([]MK8DTournament, 0, len(stored))
	for _, id := range ids {
		if t, ok := byID[id]; ok {
			ordered = append(ordered, t)
		}
	}
	w := rmc.NewWriter()
	w.List(len(ordered))
	for _, t := range ordered {
		w.Struct(t.Version, TournamentWithID(t.Blob, t.ID))
	}
	return success(msg, w.Bytes())
}

// deleteTournament removes one, if the caller owns it.
func deleteTournament(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) []byte {
	id, err := r.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultInvalidArgument)
	}
	if env.mk8dReady() {
		ctx, cancel := ctxDB()
		ok, err := env.MK8D.DeleteTournament(ctx, id, c.PID)
		cancel()
		if err != nil || !ok {
			return errorResp(msg, rmc.ResultPermissionDenied)
		}
		return success(msg, nil)
	}
	env.hydrate()
	t, ok := env.tournaments.get(id)
	if !ok || !env.tournaments.remove(id, c.PID) {
		return errorResp(msg, rmc.ResultPermissionDenied)
	}
	env.dropTournament(t)
	return success(msg, nil)
}

// TournamentWithID returns the descriptor with its leading object id set to id
// when the console left it 0 (SimpleSearchObject starts with a Uint32 object
// id, matchmaking wiki). A descriptor that already has an id is untouched.
func TournamentWithID(blob []byte, id uint32) []byte {
	if len(blob) < 4 || blob[0]|blob[1]|blob[2]|blob[3] != 0 {
		return blob
	}
	out := append([]byte(nil), blob...)
	out[0], out[1], out[2], out[3] = byte(id), byte(id>>8), byte(id>>16), byte(id>>24)
	return out
}
