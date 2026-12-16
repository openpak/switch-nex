// Super Smash Bros. Ultimate Shared Content DataStore (0x73) handlers.
//
// Protocol facts (docs/smash-shared-content.md):
//   - 0x3E (62): complete & publish uploaded Shared Content -> String Content ID
//   - 0x42 (66): browse Hot! (0xFFFF) or category tabs (0..4) -> Struct{List<C2ShareMetaInfo>} + Struct{u16 total}
//   - 0x60 (96): batched actions (action_type 3=like, 4=unlike on slot 0)
//   - 0x4A (74), 0x4B (75): post-playback telemetry
package protocols

import (
	"log"
	"math"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

const (
	smashMaxShareAttrs = 128
	smashMaxBatchItems = 256
	smashMaxActionKV   = 64
	smashActionLike    = int64(3)
	smashActionUnlike  = int64(4)
)

func smashSharedContent(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	switch msg.MethodID {
	case 0x3E:
		return smashCompleteShare(env, pid, msg), true
	case 0x42:
		return smashBrowseShared(env, pid, msg), true
	case 0x4A, 0x4B:
		return smashPlaybackReport(msg), true
	case 0x60:
		return smashBatchActions(env, pid, msg), true
	}
	return nil, false
}

func smashCompleteShare(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	ds := env.CoreDataStore
	if ds == nil {
		return notImplemented(env, msg)
	}
	r := rmc.NewReader(msg.Body)
	post, err := readCorePreparePost(r)
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	_, comp, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	dataID, err := comp.U64()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	ok, err := comp.Bool()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	desc, err := readSmashShareMeta(r)
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}

	item, de := ds.CompleteSmashShare(pid, post, dataID, ok, desc)
	if de != nil {
		return dsErrResp(msg, de)
	}
	if env.OnSmashShare != nil {
		fn := env.OnSmashShare
		go fn(item)
	}
	w := rmc.NewWriter()
	w.String(item.ShareCode)
	return success(msg, w.Bytes())
}

func readSmashShareMeta(r *rmc.Reader) (coredatastore.SmashShareMeta, error) {
	var desc coredatastore.SmashShareMeta
	_, sd, err := r.Struct()
	if err != nil {
		return desc, err
	}
	if desc.Kind, err = sd.U8(); err != nil {
		return desc, err
	}
	if desc.B1, err = sd.U8(); err != nil {
		return desc, err
	}
	if desc.B2, err = sd.U8(); err != nil {
		return desc, err
	}
	if desc.PosterNickname, err = sd.String(); err != nil {
		return desc, err
	}
	if desc.Extra1, err = sd.String(); err != nil {
		return desc, err
	}
	if desc.Extra2, err = sd.String(); err != nil {
		return desc, err
	}
	if desc.Fighters, err = sd.Buffer(); err != nil {
		return desc, err
	}
	if desc.Flag, err = sd.U8(); err != nil {
		return desc, err
	}
	n, err := sd.ListHeader()
	if err != nil || n > smashMaxShareAttrs {
		return desc, errInvalid(err)
	}
	if n > 0 {
		desc.Attributes = make(map[string]any, n)
		for range n {
			k, err := sd.String()
			if err != nil {
				return desc, err
			}
			v, err := sd.ReadVariant()
			if err != nil {
				return desc, err
			}
			desc.Attributes[k] = variantJSONValue(v)
		}
	}
	if sd.Remaining() >= 4 {
		desc.U1, _ = sd.U32()
	}
	if sd.Remaining() >= 4 {
		desc.U2, _ = sd.U32()
	}
	return desc, nil
}

func errInvalid(err error) error {
	if err != nil {
		return err
	}
	return errTooManyElements
}

var errTooManyElements = &rmcLimitError{}

type rmcLimitError struct{}

func (*rmcLimitError) Error() string { return "rmc: element count exceeds limit" }

func variantJSONValue(v rmc.Variant) any {
	switch v.TypeID {
	case 0:
		return nil
	case 1:
		return v.I64
	case 2:
		if math.IsNaN(v.F64) || math.IsInf(v.F64, 0) {
			return nil
		}
		return v.F64
	case 3:
		return v.Bool
	case 4:
		return v.Str
	case 5, 6:
		return v.U64
	default:
		return nil
	}
}

func smashBrowseShared(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	ds := env.CoreDataStore
	if ds == nil {
		return emptySmashBrowse(msg)
	}
	r := rmc.NewReader(msg.Body)
	_, p, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	if _, err := p.String(); err != nil { // language
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	dataType, err := p.U16()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	if _, err := p.U8(); err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	if _, err := p.U8(); err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	_, rng, err := p.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	offset, err := rng.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	limit, err := rng.U32()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}

	items, total, de := ds.ListSmashShared(pid, dataType, dataType == coredatastore.SmashHotDataType, offset, limit)
	if de != nil {
		return dsErrResp(msg, de)
	}
	if total > 0xFFFF {
		total = 0xFFFF
	}

	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(len(items))
		for _, it := range items {
			writeSmashShareMetaInfo(w, it)
		}
	})
	w.StructOf(0, func(w *rmc.Writer) {
		w.U16(uint16(total))
	})
	return success(msg, w.Bytes())
}

func emptySmashBrowse(msg *rmc.RMCMessage) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList()
	})
	w.StructOf(0, func(w *rmc.Writer) {
		w.U16(0)
	})
	return success(msg, w.Bytes())
}

func writeSmashShareMetaInfo(w *rmc.Writer, it coredatastore.SmashSharedItem) {
	mi := it.Meta
	mi.Ratings = nil
	if it.Likes > 0 {
		mi.Ratings = []coredatastore.RatingInfoWithSlot{{
			Slot: 0,
			Rating: coredatastore.RatingInfo{
				TotalValue:   int64(it.Likes),
				Count:        it.Likes,
				InitialValue: 0,
			},
		}}
	}
	w.StructOf(0, func(w *rmc.Writer) {
		writeCoreMetaInfo(w, mi)
		w.U8(it.Share.Kind)
		w.U8(it.Share.B1)
		w.U8(it.Share.B2)
		w.Buffer(it.Share.Fighters)
		w.String(it.ShareCode)
		w.EmptyList()
		w.StructOf(0, func(w *rmc.Writer) {
			w.Bool(false)
			w.U8(it.Share.Flag)
			w.String(it.Share.PosterNickname)
			w.String(it.Share.Extra1)
			w.String(it.Share.Extra2)
		})
	})
}

func smashBatchActions(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	_, p, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	n, err := p.ListHeader()
	if err != nil || n > smashMaxBatchItems {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	type shareAction struct {
		dataID     uint64
		actionType int64
		hasAction  bool
	}
	actions := make([]shareAction, 0, n)
	for range n {
		_, props, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
		mCount, err := props.ListHeader()
		if err != nil || mCount > smashMaxActionKV {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
		var act shareAction
		for range mCount {
			k, err := props.String()
			if err != nil {
				return errorResp(msg, rmc.ResultDataStoreInvalidArg)
			}
			v, err := props.ReadVariant()
			if err != nil {
				return errorResp(msg, rmc.ResultDataStoreInvalidArg)
			}
			if k == "action_type" {
				switch v.TypeID {
				case 1:
					act.actionType = v.I64
					act.hasAction = true
				case 6:
					act.actionType = int64(v.U64)
					act.hasAction = true
				}
			}
		}
		_, target, err := p.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
		dataID, err := target.U64()
		if err != nil {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
		act.dataID = dataID
		actions = append(actions, act)
	}
	if ds := env.CoreDataStore; ds != nil {
		for _, act := range actions {
			if !act.hasAction || act.dataID == 0 {
				continue
			}
			if act.actionType == smashActionLike || act.actionType == smashActionUnlike {
				if de := ds.SetSmashLike(pid, act.dataID, act.actionType == smashActionLike); de != nil {
					log.Printf("[%s] smash action like id=%d err=%v", env.Name, act.dataID, de)
				}
			}
		}
	}
	return success(msg, nil)
}

func smashPlaybackReport(msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	readEntry := func(r *rmc.Reader) error {
		_, e, err := r.Struct()
		if err != nil {
			return err
		}
		if _, err := e.U64(); err != nil {
			return err
		}
		if _, err := e.U8(); err != nil {
			return err
		}
		if _, err := e.U32(); err != nil {
			return err
		}
		return nil
	}
	if msg.MethodID == 0x4A {
		if err := readEntry(r); err != nil {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
		return success(msg, nil)
	}
	n, err := r.ListHeader()
	if err != nil || n > smashMaxBatchItems {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	for range n {
		if err := readEntry(r); err != nil {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg)
		}
	}
	w := rmc.NewWriter()
	w.List(int(n))
	for range n {
		w.U32(resultSuccess)
	}
	return success(msg, w.Bytes())
}
