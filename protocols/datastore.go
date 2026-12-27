// DataStore (0x73) at known-working behaviour level: correct response
// shapes, real data IDs where a title needs one, no object storage yet.
//
// The stub shape is PER TITLE, not one generic answer:
//
//   - DSEmptyList  — GetMeta answers DataStore::NotFound, every other method a
//     bare empty list. What most titles were measured against.
//   - DSEmptySuccess — every method, GetMeta included, answers an empty body.
//   - DSStub — the richer stub: real u64 data ids from PostMetaBinary (an empty
//     answer there kills the client silently), search ranges, empty lists.
//   - DSBalloonErrors — plus the balloon methods answering Core::NotImplemented
//     rather than guessing at a wire layout nothing has pinned.
//   - DSSMM2 — plus the Course World title methods (smm2.go).
//   - DSClubhouse — the account-setup answers, narrower again: no data ids,
//     because that title never posts.
//
// GetMeta answering NotFound is what makes a game create a fresh profile
// instead of waiting for one that does not exist.
package protocols

import (
	"log"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

func dataStoreHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	if env.Name == "arms" {
		if body, ok := armsDataStore(env, c, msg); ok {
			return body
		}
	}
	if env.Name == "super-smash-bros-ultimate" {
		if body, ok := smashDataStore(env, c, msg); ok {
			return body
		}
	}
	if env.Name == "splatoon-2" {
		if body, ok := splatoon2DataStore(env, c, msg); ok {
			return body
		}
	}
	if env.CoreDataStore != nil {
		if env.DataStore == DSSMM2 {
			if body, ok := smm2DataStore(env, c, msg); ok {
				return body
			}
		}
		if body, ok := coreDataStoreHandler(env, c, msg); ok {
			return body
		}
		if env.DataStore == DSEmptySuccess {
			return success(msg, nil)
		}
		return dataStoreTitleMethods(env, c, msg)
	}
	switch env.DataStore {
	case DSSMM2:
		if body, ok := smm2DataStore(env, c, msg); ok {
			return body
		}
	case DSMK8D:
		if body, ok := mk8dDataStore(env, c, msg); ok {
			return body
		}
	case DSClubhouse:
		return clubhouseDataStore(env, msg)
	case DSEmptySuccess:
		// Every method, GetMeta included, takes an empty body.
		return success(msg, nil)
	case DSEmptyList:
		switch msg.MethodID {
		case 0x08: // GetMeta
			return errorResp(msg, rmc.ResultDataStoreNotFound)
		case 0x15: // PostMetaBinary -> u64 data id
			// A write, not a list query: the client reads the id of the object
			// it just posted. Mario Tennis Aces posts its tournament entry here
			// right after login, and the bare u32 of an empty list is four bytes
			// short of the u64 it parses: 2306-0116 (sweep 2026-10-10).
			return postedDataID(env, msg)
		}
		return emptyList(msg)
	}
	switch msg.MethodID {
	case 0x04, 0x05, 0x1A, 0x25, 0x26, 0x27, 0x0F, 0x28, 0x1D, 0x1E, 0x16, 0x22, 0x23, 0x0D:
		// DeleteObject(s), CompletePostObject(s), ChangeMeta(s), RateObject(s),
		// persistence info, TouchObject, password infos, GetNotificationURL
		return success(msg, nil)

	case 0x08: // GetMeta -> DataStore::NotFound (the measured working-server answer)
		return errorResp(msg, rmc.ResultDataStoreNotFound)

	case 0x09, 0x24, 0x1C: // GetMetas / GetMetasMultipleParam / GetSpecificMeta -> empty lists
		return emptyList(msg)

	case 0x0C, 0x2E: // SearchObject / SearchObjectLight -> (ResultRange, list<results>)
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.StructOf(1, func(w *rmc.Writer) {
				w.U32(0)
				w.U32(0)
			})
			w.EmptyList()
			return w.Bytes()
		}())

	case 0x15, 0x29, 0x2A: // PostMetaBinary[WithDataID(s)] -> u64 data id
		return postedDataID(env, msg)

	case 0x18, 0x19, 0x21, 0x1B, 0x1F, 0x20, 0x0A, 0x0B, 0x2D:
		// Prepare post/get + transfer plumbing: the working server answered these
		// NotImplemented without S3; empty success keeps callers moving.
		return success(msg, nil)

	default:
		return dataStoreTitleMethods(env, c, msg)
	}
}

// smashDataStore serves Super Smash Bros. Ultimate's title-specific DataStore
// extension methods. Shared Content methods (0x3E, 0x42, 0x4A, 0x4B, 0x60)
// are implemented in smash_datastore.go when CoreDataStore is attached; login
// and Quickplay methods keep their measured stub replies here.
func smashDataStore(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	switch msg.MethodID {
	case 0x32:
		// 0x32 (50): post-match report observed at Quickplay finish (1290B in
		// 1v1, 1442B in 4-player). Log only outer NEX struct framing (no raw
		// payload bytes or strings) and keep NotImplemented until the response
		// extractor is confirmed (openpak/prds#789).
		logSmashPostMatchFraming(env, c, msg.Body)
		return nil, false
	case 0x3C, 0x3D, 0x50:
		// 0x3C (60): empty list; 0x3D (61): u32 0; 0x50 (80): Spectator/Shared
		// Content empty list. All encode as four zero bytes.
		return emptyList(msg), true
	case 0x3E, 0x42, 0x4A, 0x4B, 0x60:
		return smashSharedContent(env, c, msg)
	case 0x52:
		// 0x52 (82): Quickplay match-start / match-end rating report
		// (Struct{u8, u32, u32, u32, u64, u32} -> empty reply).
		logSmashRatingReport(env, c, msg.Body)
		return success(msg, nil), true
	case 0x53, 0x5E, 0x61:
		// 0x53 (83): console region/language report at login (empty reply).
		// 0x5E (94): Quickplay eligibility pre-check (Struct{bool, bool} -> empty reply).
		// 0x61 (97): login play statistics report (empty reply).
		return success(msg, nil), true
	case 0x54:
		// 0x54 (84): login query -> list + Struct{u32, u32, u32, u64}.
		w := rmc.NewWriter()
		w.EmptyList()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(0)
			w.U32(0)
			w.U32(0)
			w.U64(0)
		})
		return success(msg, w.Bytes()), true
	case 0x5F:
		// 0x5F (95): login query -> Struct{bool false}.
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.Bool(false)
		})
		return success(msg, w.Bytes()), true
	}
	return nil, false
}

// logSmashRatingReport logs the numeric fields of SSBU DataStore 0x73/0x52
// (Struct{u8, u32, u32, u32, u64, u32}, 30B) with redacted PID and no raw
// bytes or identifiers so live Quickplay rating deltas can be inspected.
func logSmashRatingReport(env *Env, c *prudplite.Connection, body []byte) {
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	r := rmc.NewReader(body)
	ver, sub, err := r.Struct()
	if err != nil {
		log.Printf("[%s] smash: 0x73/0x52 pid=%s len=%d unparsed", env.Name, redact.Tag(pid), len(body))
		return
	}
	f0, err0 := sub.U8()
	f1, err1 := sub.U32()
	f2, err2 := sub.U32()
	f3, err3 := sub.U32()
	f4, err4 := sub.U64()
	f5, err5 := sub.U32()
	if err0 != nil || err1 != nil || err2 != nil || err3 != nil || err4 != nil || err5 != nil {
		log.Printf("[%s] smash: 0x73/0x52 pid=%s len=%d v=%d sub_rem=%d unparsed", env.Name, redact.Tag(pid), len(body), ver, sub.Remaining())
		return
	}
	log.Printf("[%s] smash: 0x73/0x52 pid=%s v=%d f0=%d f1=%d f2=%d f3=%d f4_nz=%t f5=%d rem=%d",
		env.Name, redact.Tag(pid), ver, f0, f1, f2, f3, f4 != 0, f5, sub.Remaining()+r.Remaining())
}

// logSmashPostMatchFraming logs only outer NEX struct header dimensions for
// SSBU DataStore 0x73/0x32 without logging any payload bytes or strings.
func logSmashPostMatchFraming(env *Env, c *prudplite.Connection, body []byte) {
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	r := rmc.NewReader(body)
	ver, sub, err := r.Struct()
	if err != nil {
		log.Printf("[%s] smash: 0x73/0x32 pid=%s len=%d struct=none", env.Name, redact.Tag(pid), len(body))
		return
	}
	log.Printf("[%s] smash: 0x73/0x32 pid=%s len=%d struct_v=%d struct_len=%d trailing=%d",
		env.Name, redact.Tag(pid), len(body), ver, sub.Remaining(), r.Remaining())
}

// dataStoreTitleMethods serves the per-title DataStore extensions.
func dataStoreTitleMethods(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	switch {
	case env.DataStore == DSBalloonErrors && msg.MethodID >= 0x2F && msg.MethodID <= 0x35:
		// SMO balloon world: AddToBufferQueue(s), GetBufferQueue(s),
		// ClearBufferQueues, SearchBalloon, FetchMyInfos. NotImplemented until
		// a capture pins the wire layout (old repo stance, kept).
		return notImplemented(env, msg)
	}
	return notImplemented(env, msg)
}

// clubhouseDataStore serves Clubhouse Games' DataStore at the level the
// the working servers were measured at. The game calls DataStore during online
// account setup, before any matchmaking — with no handler it aborts with the
// generic communication error. First-time setup runs GetPersistenceInfos
// (0x73.0x1E): the measured "nothing saved yet" answer is an empty
// persistence-info list plus one NotFound result per requested slot, which
// tells the game to create a fresh profile. GetMeta answers NotFound like
// every other title; all remaining methods take a bare empty list — the
// measured working answers for this title (deliberately narrower than the
// generic stub: no data IDs, this game never posts).
func clubhouseDataStore(env *Env, msg *rmc.RMCMessage) []byte {
	switch msg.MethodID {
	case 0x1E: // GetPersistenceInfos(u64 ownerId, list<u16> slots)
		slots := uint32(0)
		r := rmc.NewReader(msg.Body)
		if _, err := r.U64(); err == nil {
			if n, err := r.ListHeader(); err == nil && n <= 64 {
				slots = n
			}
		}
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.EmptyList() // no saved profile data
			w.List(int(slots))
			for range slots {
				w.U32(rmc.ResultDataStoreNotFound)
			}
			return w.Bytes()
		}())

	case 0x08: // GetMeta -> DataStore::NotFound
		return errorResp(msg, rmc.ResultDataStoreNotFound)

	default:
		return success(msg, func() []byte {
			w := rmc.NewWriter()
			w.U32(0) // empty list / count = 0
			return w.Bytes()
		}())
	}
}

// postedDataID answers a post with a fresh u64 data id. Nothing is stored
// behind it yet; the id only has to be one the client has not been given.
func postedDataID(env *Env, msg *rmc.RMCMessage) []byte {
	w := rmc.NewWriter()
	w.U64(env.dataID.Add(1))
	return success(msg, w.Bytes())
}

func emptyList(msg *rmc.RMCMessage) []byte {
	return success(msg, func() []byte {
		w := rmc.NewWriter()
		w.EmptyList()
		return w.Bytes()
	}())
}
