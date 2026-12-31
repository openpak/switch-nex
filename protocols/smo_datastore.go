// Super Mario Odyssey DataStore (0x73) extension methods 0x2F-0x35 for Luigi's
// Balloon World (openpak/prds#115):
//   - 0x2F AddToBufferQueue
//   - 0x30 AddToBufferQueues
//   - 0x31 GetBufferQueue
//   - 0x32 GetBufferQueues
//   - 0x33 ClearBufferQueues
//   - 0x34 SearchBalloon
//   - 0x35 FetchMyInfos
//
// Wire layouts follow NEX 4.0 DataStore (Super Mario Odyssey):
//   - BufferQueueParam: Struct{u64 dataId, u32 slot}
//   - DataStoreSearchBalloonParam: Struct{u16 dataType, u8 userRank, u8 resultSetCount}
//   - DataStoreSearchBalloonResultSet: Struct{List<DataStoreSearchBalloonResult> balloons}
//   - DataStoreSearchBalloonResult: Struct{u64 dataId, u64 ownerId, u32 size, String name,
//     u16 dataType, qBuffer metaBinary, DateTime createdTime, DateTime updatedTime,
//     u64 ownerDataId, String ownerName, Bool isFriendBalloon,
//     Map<i8, DataStoreRatingInfo> ratings, Map<i8, DataStoreRatingInfo> ownerRatings}
//   - DataStoreFetchMyInfosParam: Struct{List<u16> balloonDataTypes, u16 additionalOperation}
//   - DataStoreFetchMyInfosResult: Struct{List<DataStoreFetchMyInfosBalloonResult> balloons,
//     DataStoreFetchMyInfosAchievementResult achievement}
//   - DataStoreFetchMyInfosBalloonResult: Struct{u64 dataId, u16 dataType, qBuffer metaBinary,
//     DateTime createdTime, DateTime updatedTime, Bool isCleared,
//     Map<i8, DataStoreRatingInfo> ratings, Map<i8, List<qBuffer>> buffers}
//   - DataStoreFetchMyInfosAchievementResult: Struct{u64 dataId, u16 dataType, qBuffer metaBinary,
//     DateTime createdTime, Map<i8, DataStoreRatingInfo> ratings, Map<i8, List<qBuffer>> buffers}
package protocols

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

const (
	smoMaxQueueEntries = 128
	smoMaxBufferBytes  = 16 << 10
	smoMaxBatchItems   = 64
	smoMaxResultSets   = 16
	smoBalloonsPerSet  = 20
	// Achievement / player-profile objects in SMO use persistence slot 0 (or dataType 0).
	smoAchievementSlot uint16 = 0
)

type smoBufKey struct {
	dataID uint64
	slot   uint32
}

type smoBufStore struct {
	mu     sync.Mutex
	queues map[smoBufKey][][]byte
}

func (s *smoBufStore) loadLocked(dataID uint64, slot uint32, bufs [][]byte) {
	if s.queues == nil {
		s.queues = map[smoBufKey][][]byte{}
	}
	cp := make([][]byte, 0, len(bufs))
	for _, b := range bufs {
		cp = append(cp, slices.Clone(b))
	}
	s.queues[smoBufKey{dataID: dataID, slot: slot}] = cp
}

func (s *smoBufStore) add(dataID uint64, slot uint32, buf []byte) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queues == nil {
		s.queues = map[smoBufKey][][]byte{}
	}
	k := smoBufKey{dataID: dataID, slot: slot}
	q := append(s.queues[k], slices.Clone(buf))
	if len(q) > smoMaxQueueEntries {
		q = q[len(q)-smoMaxQueueEntries:]
	}
	s.queues[k] = q
	return cloneBufList(q)
}

func (s *smoBufStore) get(dataID uint64, slot uint32) [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneBufList(s.queues[smoBufKey{dataID: dataID, slot: slot}])
}

func (s *smoBufStore) allSlots(dataID uint64) map[int8][][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := map[int8][][]byte{}
	for k, q := range s.queues {
		if k.dataID != dataID || len(q) == 0 || k.slot > 127 {
			continue
		}
		out[int8(k.slot)] = cloneBufList(q)
	}
	return out
}

func (s *smoBufStore) clear(dataID uint64, slot uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.queues == nil {
		return
	}
	delete(s.queues, smoBufKey{dataID: dataID, slot: slot})
}

func cloneBufList(in [][]byte) [][]byte {
	if len(in) == 0 {
		return nil
	}
	out := make([][]byte, len(in))
	for i, b := range in {
		out[i] = slices.Clone(b)
	}
	return out
}

func (e *Env) keepSMOBufQueue(dataID uint64, slot uint32, bufs [][]byte) {
	b, err := json.Marshal(bufs)
	if err != nil {
		return
	}
	e.putBlob(nsSMOBufQueue, fmt.Sprintf("%d/%d", dataID, slot), b)
}

func (e *Env) dropSMOBufQueue(dataID uint64, slot uint32) {
	e.deleteBlob(nsSMOBufQueue, fmt.Sprintf("%d/%d", dataID, slot))
}

func readBufferQueueParam(r *rmc.Reader) (dataID uint64, slot uint32, err error) {
	_, s, err := r.Struct()
	if err != nil {
		return 0, 0, err
	}
	if dataID, err = s.U64(); err != nil {
		return 0, 0, err
	}
	if slot, err = s.U32(); err != nil {
		return 0, 0, err
	}
	return dataID, slot, nil
}

func writeSMOBufList(w *rmc.Writer, bufs [][]byte) {
	w.List(len(bufs))
	for _, b := range bufs {
		w.QBuffer(b)
	}
}

func writeSMORatingMap(w *rmc.Writer, ratings []coredatastore.RatingInfoWithSlot) {
	w.List(len(ratings))
	for _, rt := range ratings {
		w.U8(uint8(rt.Slot))
		writeCoreRatingInfo(w, rt.Rating)
	}
}

func writeSMOBufMap(w *rmc.Writer, m map[int8][][]byte) {
	if len(m) == 0 {
		w.List(0)
		return
	}
	keys := make([]int8, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	w.List(len(keys))
	for _, k := range keys {
		w.U8(uint8(k))
		writeSMOBufList(w, m[k])
	}
}

func smoDateTime(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	return switchnex.MakeDateTime(t)
}

func smoFriendSet(env *Env, pid uint64) map[uint64]bool {
	env.friendsMu.Lock()
	defer env.friendsMu.Unlock()
	list := env.friends[pid]
	if len(list) == 0 {
		return nil
	}
	out := make(map[uint64]bool, len(list))
	for _, f := range list {
		out[f] = true
	}
	return out
}

func smoOwnerAchievement(ds *coredatastore.Store, caller, owner uint64, excludeDataTypes map[uint16]bool) (coredatastore.MetaInfo, bool) {
	if ds == nil {
		return coredatastore.MetaInfo{}, false
	}
	if pi, err := ds.GetPersistenceInfo(caller, owner, smoAchievementSlot); err == nil && pi.DataID != 0 {
		if mi, err := ds.GetMeta(caller, coredatastore.GetMetaParam{
			DataID:       pi.DataID,
			ResultOption: coredatastore.ResultFlagMetaBinary | coredatastore.ResultFlagRatings,
		}); err == nil {
			return mi, true
		}
	}
	// Fallback: look for the owner's profile/achievement object (dataType 0 or any non-balloon object).
	if metas, _, err := ds.Search(caller, coredatastore.SearchParam{
		SearchTarget: coredatastore.SearchTypePublic,
		OwnerIDs:     []uint64{owner},
		ResultOption: coredatastore.ResultFlagMetaBinary | coredatastore.ResultFlagRatings,
		Limit:        16,
	}); err == nil {
		for _, m := range metas {
			if m.DataType == 0 || (len(excludeDataTypes) > 0 && !excludeDataTypes[m.DataType]) {
				return m, true
			}
		}
	}
	return coredatastore.MetaInfo{}, false
}

// smoDataStore handles Super Mario Odyssey DataStore methods 0x2F-0x35.
func smoDataStore(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) []byte {
	env.hydrate()
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	r := rmc.NewReader(msg.Body)
	bad := func() []byte { return errorResp(msg, rmc.ResultDataStoreInvalidArg) }

	switch msg.MethodID {
	case 0x2F: // AddToBufferQueue(BufferQueueParam, qBuffer) -> void
		dataID, slot, err := readBufferQueueParam(r)
		if err != nil || dataID == 0 {
			return bad()
		}
		buf, err := r.QBuffer()
		if err != nil || len(buf) > smoMaxBufferBytes {
			return bad()
		}
		q := env.smoBufs.add(dataID, slot, buf)
		env.keepSMOBufQueue(dataID, slot, q)
		return success(msg, nil)

	case 0x30: // AddToBufferQueues(List<BufferQueueParam>, List<qBuffer>) -> List<Result>
		pn, err := r.ListHeader()
		if err != nil || pn > smoMaxBatchItems {
			return bad()
		}
		params := make([]smoBufKey, pn)
		for i := range pn {
			id, slot, err := readBufferQueueParam(r)
			if err != nil {
				return bad()
			}
			params[i] = smoBufKey{dataID: id, slot: slot}
		}
		bn, err := r.ListHeader()
		if err != nil || bn != pn {
			return bad()
		}
		w := rmc.NewWriter()
		w.List(int(pn))
		for i := range pn {
			buf, err := r.QBuffer()
			if err != nil {
				return bad()
			}
			if params[i].dataID == 0 || len(buf) > smoMaxBufferBytes {
				w.U32(rmc.ResultDataStoreInvalidArg | rmc.ErrorCodeBit)
				continue
			}
			q := env.smoBufs.add(params[i].dataID, params[i].slot, buf)
			env.keepSMOBufQueue(params[i].dataID, params[i].slot, q)
			w.U32(resultSuccess)
		}
		return success(msg, w.Bytes())

	case 0x31: // GetBufferQueue(BufferQueueParam) -> List<qBuffer>
		dataID, slot, err := readBufferQueueParam(r)
		if err != nil || dataID == 0 {
			return bad()
		}
		w := rmc.NewWriter()
		writeSMOBufList(w, env.smoBufs.get(dataID, slot))
		return success(msg, w.Bytes())

	case 0x32: // GetBufferQueues(List<BufferQueueParam>) -> (List<List<qBuffer>>, List<Result>)
		n, err := r.ListHeader()
		if err != nil || n > smoMaxBatchItems {
			return bad()
		}
		lists, results := rmc.NewWriter(), rmc.NewWriter()
		lists.List(int(n))
		results.List(int(n))
		for range n {
			id, slot, err := readBufferQueueParam(r)
			if err != nil {
				return bad()
			}
			if id == 0 {
				writeSMOBufList(lists, nil)
				results.U32(rmc.ResultDataStoreInvalidArg | rmc.ErrorCodeBit)
				continue
			}
			writeSMOBufList(lists, env.smoBufs.get(id, slot))
			results.U32(resultSuccess)
		}
		w := rmc.NewWriter()
		w.Raw(lists.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes())

	case 0x33: // ClearBufferQueues(List<BufferQueueParam>) -> List<Result>
		n, err := r.ListHeader()
		if err != nil || n > smoMaxBatchItems {
			return bad()
		}
		w := rmc.NewWriter()
		w.List(int(n))
		for range n {
			id, slot, err := readBufferQueueParam(r)
			if err != nil {
				return bad()
			}
			if id == 0 {
				w.U32(rmc.ResultDataStoreInvalidArg | rmc.ErrorCodeBit)
				continue
			}
			env.smoBufs.clear(id, slot)
			env.dropSMOBufQueue(id, slot)
			w.U32(resultSuccess)
		}
		return success(msg, w.Bytes())

	case 0x34: // SearchBalloon(DataStoreSearchBalloonParam) -> List<DataStoreSearchBalloonResultSet>
		_, p, err := r.Struct()
		if err != nil {
			return bad()
		}
		dataType, err := p.U16()
		if err != nil {
			return bad()
		}
		_, err = p.U8() // userRank
		if err != nil {
			return bad()
		}
		setCount, err := p.U8()
		if err != nil {
			return bad()
		}
		if setCount == 0 {
			setCount = 1
		}
		if setCount > smoMaxResultSets {
			setCount = smoMaxResultSets
		}
		var candidates []coredatastore.MetaInfo
		if env.CoreDataStore != nil {
			limit := uint32(setCount) * smoBalloonsPerSet
			if limit > 100 {
				limit = 100
			}
			metas, _, de := env.CoreDataStore.Search(pid, coredatastore.SearchParam{
				SearchTarget:      coredatastore.SearchTypePublic,
				DataType:          dataType,
				ResultOrderColumn: coredatastore.SortColUpdatedTime,
				ResultOrder:       coredatastore.SortOrderDesc,
				ResultOption:      coredatastore.ResultFlagMetaBinary | coredatastore.ResultFlagRatings,
				Limit:             limit,
			})
			if de != nil {
				return dsErrResp(msg, de)
			}
			for _, m := range metas {
				if m.OwnerID != pid {
					candidates = append(candidates, m)
				}
			}
		}
		friends := smoFriendSet(env, pid)
		// Prioritise friends' balloons ahead of general public balloons.
		sort.SliceStable(candidates, func(i, j int) bool {
			return friends[candidates[i].OwnerID] && !friends[candidates[j].OwnerID]
		})

		excludeDT := map[uint16]bool{dataType: true}
		ownerCache := map[uint64]coredatastore.MetaInfo{}
		ownerKnown := map[uint64]bool{}
		getOwner := func(owner uint64) (coredatastore.MetaInfo, bool) {
			if ok, cached := ownerKnown[owner]; cached {
				return ownerCache[owner], ok
			}
			m, ok := smoOwnerAchievement(env.CoreDataStore, pid, owner, excludeDT)
			ownerKnown[owner] = ok
			if ok {
				ownerCache[owner] = m
			}
			return m, ok
		}

		// Partition candidates across up to setCount result sets.
		var sets [][]coredatastore.MetaInfo
		if len(candidates) > 0 {
			for i := 0; i < len(candidates) && len(sets) < int(setCount); i += smoBalloonsPerSet {
				end := min(i+smoBalloonsPerSet, len(candidates))
				sets = append(sets, candidates[i:end])
			}
		}
		w := rmc.NewWriter()
		w.List(len(sets))
		for _, batch := range sets {
			w.StructOf(0, func(sw *rmc.Writer) {
				sw.List(len(batch))
				for _, b := range batch {
					ownerMeta, _ := getOwner(b.OwnerID)
					ownerName := ownerMeta.Name
					if env.AccountName != nil {
						if acctName := env.AccountName(b.OwnerID); acctName != "" {
							ownerName = acctName
						}
					}
					if ownerName == "" {
						ownerName = b.Name
					}
					sw.StructOf(0, func(bw *rmc.Writer) {
						bw.U64(b.DataID)
						bw.U64(b.OwnerID)
						bw.U32(b.Size)
						bw.String(b.Name)
						bw.U16(b.DataType)
						bw.QBuffer(b.MetaBinary)
						bw.U64(smoDateTime(b.CreatedTime))
						bw.U64(smoDateTime(b.UpdatedTime))
						bw.U64(ownerMeta.DataID)
						bw.String(ownerName)
						bw.Bool(friends[b.OwnerID])
						writeSMORatingMap(bw, b.Ratings)
						writeSMORatingMap(bw, ownerMeta.Ratings)
					})
				}
			})
		}
		return success(msg, w.Bytes())

	case 0x35: // FetchMyInfos(DataStoreFetchMyInfosParam) -> DataStoreFetchMyInfosResult
		_, p, err := r.Struct()
		if err != nil {
			return bad()
		}
		dtCount, err := p.ListHeader()
		if err != nil || dtCount > 64 {
			return bad()
		}
		balloonDTs := make([]uint16, 0, dtCount)
		balloonDTSet := make(map[uint16]bool, dtCount)
		for range dtCount {
			dt, err := p.U16()
			if err != nil {
				return bad()
			}
			balloonDTs = append(balloonDTs, dt)
			balloonDTSet[dt] = true
		}
		_, err = p.U16() // additionalOperation
		if err != nil {
			return bad()
		}

		var myBalloons []coredatastore.MetaInfo
		var myAchievement coredatastore.MetaInfo
		if env.CoreDataStore != nil {
			if len(balloonDTs) > 0 {
				metas, _, de := env.CoreDataStore.Search(pid, coredatastore.SearchParam{
					SearchTarget: coredatastore.SearchTypeOwn,
					DataTypes:    balloonDTs,
					ResultOption: coredatastore.ResultFlagMetaBinary | coredatastore.ResultFlagRatings,
					Limit:        64,
				})
				if de != nil {
					return dsErrResp(msg, de)
				}
				for _, m := range metas {
					if balloonDTSet[m.DataType] {
						myBalloons = append(myBalloons, m)
					}
				}
			}
			if ach, ok := smoOwnerAchievement(env.CoreDataStore, pid, pid, balloonDTSet); ok {
				myAchievement = ach
			}
		}

		w := rmc.NewWriter()
		w.StructOf(0, func(rw *rmc.Writer) {
			rw.List(len(myBalloons))
			for _, b := range myBalloons {
				rw.StructOf(0, func(bw *rmc.Writer) {
					bw.U64(b.DataID)
					bw.U16(b.DataType)
					bw.QBuffer(b.MetaBinary)
					bw.U64(smoDateTime(b.CreatedTime))
					bw.U64(smoDateTime(b.UpdatedTime))
					bw.Bool(false) // isCleared
					writeSMORatingMap(bw, b.Ratings)
					writeSMOBufMap(bw, env.smoBufs.allSlots(b.DataID))
				})
			}
			rw.StructOf(0, func(aw *rmc.Writer) {
				aw.U64(myAchievement.DataID)
				aw.U16(myAchievement.DataType)
				aw.QBuffer(myAchievement.MetaBinary)
				aw.U64(smoDateTime(myAchievement.CreatedTime))
				writeSMORatingMap(aw, myAchievement.Ratings)
				if myAchievement.DataID != 0 {
					writeSMOBufMap(aw, env.smoBufs.allSlots(myAchievement.DataID))
				} else {
					aw.List(0)
				}
			})
		})
		return success(msg, w.Bytes())
	}

	return notImplemented(env, msg)
}
