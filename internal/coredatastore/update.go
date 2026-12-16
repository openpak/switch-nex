package coredatastore

import (
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"sync"
	"time"

	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/rmc"
)

// Serialize prepare and completion for the same object. Unrelated objects
// share only a short map lock. A retry supersedes an earlier upload grant.
type updateSessions struct {
	locks   [32]sync.Mutex
	mu      sync.Mutex
	pending map[uint64]updateGrant
}
type updateGrant struct {
	pid     uint64
	version uint32
	expires time.Time
}

func (s *Store) PrepareUpdate(pid, id uint64, size uint32) (ReqPostInfo, uint32, *Error) {
	u := &s.updates
	lock := &u.locks[id%32]
	lock.Lock()
	defer lock.Unlock()
	ctx, cancel := s.ctx()
	defer cancel()
	owner, err := s.IDs.Account(ctx, pid)
	if err != nil {
		return ReqPostInfo{}, 0, nexErr(err)
	}
	o, m, de := s.object(ctx, owner, id)
	if de != nil {
		return ReqPostInfo{}, 0, de
	}
	if o.GetOwner() != owner || m.OwnerPID != pid || o.GetTitle() != s.Cfg.Title || o.GetName() == "" || !o.GetBlob() {
		return ReqPostInfo{}, 0, notFound("no owned blob")
	}
	var meta map[string]json.RawMessage
	if json.Unmarshal([]byte(o.MetaJson), &meta) != nil || meta == nil {
		return ReqPostInfo{}, 0, notFound("missing metadata")
	}
	meta["size"] = json.RawMessage(strconv.FormatUint(uint64(size), 10))
	raw, err := json.Marshal(meta)
	if err != nil {
		return ReqPostInfo{}, 0, nexErr(err)
	}
	var nonce [4]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ReqPostInfo{}, 0, nexErr(err)
	}
	version := binary.LittleEndian.Uint32(nonce[:]) | 1
	r, err := s.TS.PrepareUpload(ctx, &tspb.PrepareUploadRequest{
		Ref: s.ref(), Owner: owner, Writer: owner, Setter: strconv.FormatUint(pid, 10),
		Collection: o.Collection, Name: o.Name, Size: uint64(size), Info: o.Info, MetaJson: string(raw),
		Visibility: o.Visibility, Recipients: o.Recipients, RecipientsIncludeFriends: o.RecipientsIncludeFriends, PostForm: true,
	})
	if err != nil {
		return ReqPostInfo{}, 0, nexErr(err)
	}
	if r.GetId() != id {
		return ReqPostInfo{}, 0, notFound("object changed")
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.pending == nil {
		u.pending = map[uint64]updateGrant{}
	}
	now := time.Now()
	for k, g := range u.pending {
		if !now.Before(g.expires) {
			delete(u.pending, k)
		}
	}
	u.pending[id] = updateGrant{pid, version, now.Add(15 * time.Minute)}
	return uploadFormInfo(r), version, nil
}

func (s *Store) CompleteUpdate(pid, id uint64, version uint32, success bool) *Error {
	u := &s.updates
	lock := &u.locks[id%32]
	lock.Lock()
	defer lock.Unlock()
	u.mu.Lock()
	g, ok := u.pending[id]
	u.mu.Unlock()
	if !ok || g.pid != pid || g.version != version || !time.Now().Before(g.expires) {
		return &Error{Code: rmc.ResultDataStoreInvalidArg, Msg: "unknown update"}
	}
	if success {
		ctx, cancel := s.ctx()
		defer cancel()
		writer, err := s.IDs.Account(ctx, pid)
		if err != nil {
			return nexErr(err)
		}
		if _, err := s.TS.CompleteUpload(ctx, &tspb.CompleteUploadRequest{Id: id, Writer: writer}); err != nil {
			return nexErr(err)
		}
	}
	u.mu.Lock()
	delete(u.pending, id)
	u.mu.Unlock()
	return nil
}
