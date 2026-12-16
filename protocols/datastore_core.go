// Core-backed DataStore (0x73) wire handler: decodes Switch NEX 4.x RMC calls
// and delegates to internal/coredatastore (OpenPak title-storage v0.7.0).
//
// Only active when Env.CoreDataStore is non-nil (opted in via
// SWITCH_NEX_CORE_STORAGE=datastore); otherwise the per-title local/stub
// handlers in datastore.go run unchanged.
package protocols

import (
	"strings"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func dsQResult(err *coredatastore.Error) uint32 {
	if err == nil {
		return resultSuccess
	}
	return err.Code | rmc.ErrorCodeBit
}

func dsErrResp(msg *rmc.RMCMessage, err *coredatastore.Error) []byte {
	return errorResp(msg, err.Code)
}

// coreDataStoreHandler serves all standard NEX DataStore (0x73) methods through
// env.CoreDataStore. It returns (nil, false) for title-specific extension
// methods (such as SMO balloon methods 0x2F-0x35) so the caller can fall
// through to dataStoreTitleMethods.
func coreDataStoreHandler(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	ds := env.CoreDataStore
	if ds == nil {
		return nil, false
	}
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	r := rmc.NewReader(msg.Body)
	bad := func() ([]byte, bool) { return errorResp(msg, rmc.ResultDataStoreInvalidArg), true }

	switch msg.MethodID {
	case 0x0A: // PrepareUpdateObject
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return bad()
		}
		id, err := p.U64()
		if err != nil || id == 0 {
			return bad()
		}
		size, err := p.U32()
		if err != nil {
			return bad()
		}
		if _, err := p.U64(); err != nil {
			return bad()
		} // ownership is checked against the session
		extra, err := readCoreStringList(p, 64)
		if err != nil || extra == nil || p.Remaining() != 0 {
			return bad()
		}
		info, version, de := ds.PrepareUpdate(pid, id, size)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.U32(version)
			p.String(info.URL)
			p.EmptyList()
			formList(p, info.FormFields)
			p.Buffer(nil)
		})
		return success(msg, w.Bytes()), true
	case 0x0B: // CompleteUpdateObject
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return bad()
		}
		id, err := p.U64()
		if err != nil {
			return bad()
		}
		version, err := p.U32()
		if err != nil {
			return bad()
		}
		ok, err := p.Bool()
		if err != nil || p.Remaining() != 0 {
			return bad()
		}
		if de := ds.CompleteUpdate(pid, id, version, ok); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x18: // PreparePostObject(DataStorePreparePostParam) -> DataStoreReqPostInfo
		p, err := readCorePreparePost(r)
		if err != nil {
			return bad()
		}
		info, de := ds.PreparePost(pid, p)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(info.DataID)
			w.String(info.URL)
			w.EmptyList() // request headers
			formList(w, info.FormFields)
			w.Buffer(nil) // root CA
		})
		return success(msg, w.Bytes()), true

	case 0x1A: // CompletePostObject(DataStoreCompletePostParam{dataId, isSuccess})
		_, p, err := r.Struct()
		if err != nil {
			return bad()
		}
		id, err := p.U64()
		if err != nil {
			return bad()
		}
		ok, err := p.Bool()
		if err != nil {
			return bad()
		}
		if de := ds.CompletePost(pid, id, ok); de != nil {
			return dsErrResp(msg, de), true
		}
		if ok && env.ReviewGhost != nil {
			env.ReviewGhost(pid, id)
		}
		return success(msg, nil), true

	case 0x25: // CompletePostObjects(List<u64>)
		ids, err := readU64List(r, 64)
		if err != nil {
			return bad()
		}
		for _, id := range ids {
			if de := ds.CompletePost(pid, id, true); de != nil {
				return dsErrResp(msg, de), true
			}
			if env.ReviewGhost != nil {
				env.ReviewGhost(pid, id)
			}
		}
		return success(msg, nil), true

	case 0x15: // PostMetaBinary(DataStorePreparePostParam) -> u64 dataId
		p, err := readCorePreparePost(r)
		if err != nil {
			return bad()
		}
		id, de := ds.PostMetaBinary(pid, p)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		w.U64(id)
		return success(msg, w.Bytes()), true

	case 0x19: // PrepareGetObject(DataStorePrepareGetParam) -> DataStoreReqGetInfo
		p, err := readCorePrepareGet(r)
		if err != nil {
			return bad()
		}
		info, de := ds.PrepareGet(pid, p)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		writeCoreReqGetInfo(w, info)
		return success(msg, w.Bytes()), true

	case 0x2D: // GetObjectInfos(List<u64>) -> (List<ReqGetInfo>, List<Result>)
		ids, err := readU64List(r, 100)
		if err != nil {
			return bad()
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(ids))
		n := 0
		for _, id := range ids {
			info, de := ds.PrepareGet(pid, coredatastore.PrepareGetParam{DataID: id})
			if de != nil {
				results.U32(dsQResult(de))
				continue
			}
			writeCoreReqGetInfo(list, info)
			results.U32(resultSuccess)
			n++
		}
		w := rmc.NewWriter()
		w.List(n)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x08: // GetMeta(DataStoreGetMetaParam) -> DataStoreMetaInfo
		p, err := readCoreGetMeta(r)
		if err != nil {
			return bad()
		}
		mi, de := ds.GetMeta(pid, p)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		writeCoreMetaInfo(w, mi)
		return success(msg, w.Bytes()), true

	case 0x09: // GetMetas(List<u64>, DataStoreGetMetaParam) -> (List<MetaInfo>, List<Result>)
		ids, err := readU64List(r, 100)
		if err != nil {
			return bad()
		}
		p, err := readCoreGetMeta(r)
		if err != nil {
			return bad()
		}
		metas, errs := ds.GetMetas(pid, ids, p)
		return success(msg, encodeCoreMetaList(metas, errs)), true

	case 0x24: // GetMetasMultipleParam(List<DataStoreGetMetaParam>) -> (List<MetaInfo>, List<Result>)
		n, err := r.ListHeader()
		if err != nil || n > 100 {
			return bad()
		}
		metas := make([]coredatastore.MetaInfo, n)
		errs := make([]*coredatastore.Error, n)
		for i := range n {
			p, err := readCoreGetMeta(r)
			if err != nil {
				return bad()
			}
			metas[i], errs[i] = ds.GetMeta(pid, p)
		}
		return success(msg, encodeCoreMetaList(metas, errs)), true

	case 0x1C: // GetSpecificMeta(DataStoreGetSpecificMetaParam{List<u64>}) -> List<SpecificMetaInfo>
		_, p, err := r.Struct()
		if err != nil {
			return bad()
		}
		ids, err := readU64List(p, 100)
		if err != nil {
			return bad()
		}
		metas, errs := ds.GetMetas(pid, ids, coredatastore.GetMetaParam{})
		var found []coredatastore.MetaInfo
		for i, mi := range metas {
			if errs[i] == nil {
				found = append(found, mi)
			}
		}
		w := rmc.NewWriter()
		w.List(len(found))
		for _, mi := range found {
			w.StructOf(0, func(w *rmc.Writer) {
				w.U64(mi.DataID)
				w.U64(mi.OwnerID)
				w.U32(mi.Size)
				w.U16(mi.DataType)
				w.U32(0) // version
			})
		}
		return success(msg, w.Bytes()), true

	case 0x0C, 0x2E: // SearchObject / SearchObjectLight(DataStoreSearchParam) -> DataStoreSearchResult
		q, err := readCoreSearchParam(r)
		if err != nil {
			return bad()
		}
		found, total, de := ds.Search(pid, q)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		totalType := coredatastore.TotalCountExact
		if total != uint32(len(found)) {
			totalType = coredatastore.TotalCountMinimum
		}
		if q.HasTotalCountFlag && !q.TotalCountEnabled {
			total = 0
			totalType = coredatastore.TotalCountDisabled
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(total)
			w.List(len(found))
			for _, mi := range found {
				writeCoreMetaInfo(w, mi)
			}
			w.U8(totalType)
		})
		return success(msg, w.Bytes()), true

	case 0x26: // ChangeMeta(DataStoreChangeMetaParam)
		p, err := readCoreChangeMeta(r)
		if err != nil {
			return bad()
		}
		if de := ds.ChangeMeta(pid, p); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x27: // ChangeMetas(List<u64>, List<DataStoreChangeMetaParam>, bool transactional) -> List<Result>
		ids, err := readU64List(r, 100)
		if err != nil {
			return bad()
		}
		n, err := r.ListHeader()
		if err != nil || n > 100 {
			return bad()
		}
		params := make([]coredatastore.ChangeMetaParam, n)
		for i := range n {
			p, err := readCoreChangeMeta(r)
			if err != nil {
				return bad()
			}
			if i < uint32(len(ids)) && p.DataID == 0 {
				p.DataID = ids[i]
			}
			params[i] = p
		}
		_, _ = r.Bool() // transactional
		w := rmc.NewWriter()
		w.List(len(params))
		for _, p := range params {
			w.U32(dsQResult(ds.ChangeMeta(pid, p)))
		}
		return success(msg, w.Bytes()), true

	case 0x04: // DeleteObject(DataStoreDeleteParam{dataId, password})
		id, err := readCoreDeleteID(r)
		if err != nil {
			return bad()
		}
		if de := ds.Delete(pid, id); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x05: // DeleteObjects(List<DataStoreDeleteParam>, bool transactional) -> List<Result>
		n, err := r.ListHeader()
		if err != nil || n > 100 {
			return bad()
		}
		ids := make([]uint64, n)
		for i := range n {
			id, err := readCoreDeleteID(r)
			if err != nil {
				return bad()
			}
			ids[i] = id
		}
		_, _ = r.Bool() // transactional
		w := rmc.NewWriter()
		w.List(len(ids))
		for _, id := range ids {
			w.U32(dsQResult(ds.Delete(pid, id)))
		}
		return success(msg, w.Bytes()), true

	case 0x1D: // GetPersistenceInfo(u64 ownerId, u16 slot) -> DataStorePersistenceInfo
		owner, err := r.U64()
		if err != nil {
			return bad()
		}
		slot, err := r.U16()
		if err != nil {
			return bad()
		}
		pi, de := ds.GetPersistenceInfo(pid, owner, slot)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		writePersistenceInfo(w, pi.OwnerID, pi.Slot, pi.DataID)
		return success(msg, w.Bytes()), true

	case 0x1E: // GetPersistenceInfos(u64 ownerId, List<u16> slots) -> (List<PersistenceInfo>, List<Result>)
		owner, err := r.U64()
		if err != nil {
			return bad()
		}
		n, err := r.ListHeader()
		if err != nil || n > 64 {
			return bad()
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(int(n))
		count := 0
		for range n {
			slot, err := r.U16()
			if err != nil {
				return bad()
			}
			pi, de := ds.GetPersistenceInfo(pid, owner, slot)
			if de != nil {
				results.U32(dsQResult(de))
				continue
			}
			writePersistenceInfo(list, pi.OwnerID, pi.Slot, pi.DataID)
			results.U32(resultSuccess)
			count++
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x1F: // PerpetuateObject(u16 slot, u64 dataId, bool deleteLast)
		slot, err := r.U16()
		if err != nil {
			return bad()
		}
		id, err := r.U64()
		if err != nil {
			return bad()
		}
		delLast, err := r.Bool()
		if err != nil {
			return bad()
		}
		if de := ds.Perpetuate(pid, slot, id, delLast); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x20: // UnperpetuateObject(u16 slot, bool deleteLast)
		slot, err := r.U16()
		if err != nil {
			return bad()
		}
		delLast, err := r.Bool()
		if err != nil {
			return bad()
		}
		if de := ds.Unperpetuate(pid, slot, delLast); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x16: // TouchObject(DataStoreTouchObjectParam)
		_, p, err := r.Struct()
		if err != nil {
			return bad()
		}
		id, err := p.U64()
		if err != nil {
			return bad()
		}
		if de := ds.Touch(pid, id); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x0F: // RateObject(DataStoreRatingTarget, DataStoreRateObjectParam, bool fetchRatings) -> DataStoreRatingInfo
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return bad()
		}
		val, err := readCoreRateParam(r)
		if err != nil {
			return bad()
		}
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		ri, de := ds.Rate(pid, target, val)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		if !fetch {
			ri = coredatastore.RatingInfo{}
		}
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, ri)
		return success(msg, w.Bytes()), true

	case 0x2B: // RateObjectWithPosting(RatingTarget, RateObjectParam, PreparePostParam, bool fetchRatings)
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return bad()
		}
		val, err := readCoreRateParam(r)
		if err != nil {
			return bad()
		}
		if _, err := readCorePreparePost(r); err != nil {
			return bad()
		}
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		ri, de := ds.Rate(pid, target, val)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		if !fetch {
			ri = coredatastore.RatingInfo{}
		}
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, ri)
		return success(msg, w.Bytes()), true

	case 0x2C: // RateObjectsWithPosting(List<RatingTarget>, List<RateParam>, List<PreparePostParam>, bool transactional, bool fetchRatings)
		tn, err := r.ListHeader()
		if err != nil || tn > 100 {
			return bad()
		}
		targets := make([]coredatastore.RatingTarget, tn)
		for i := range tn {
			t, err := readCoreRatingTarget(r)
			if err != nil {
				return bad()
			}
			targets[i] = t
		}
		pn, err := r.ListHeader()
		if err != nil || pn != tn {
			return bad()
		}
		vals := make([]int32, pn)
		for i := range pn {
			v, err := readCoreRateParam(r)
			if err != nil {
				return bad()
			}
			vals[i] = v
		}
		ppn, err := r.ListHeader()
		if err != nil || ppn != tn {
			return bad()
		}
		for range ppn {
			if _, err := readCorePreparePost(r); err != nil {
				return bad()
			}
		}
		_, _ = r.Bool()
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(targets))
		count := 0
		for i, t := range targets {
			ri, de := ds.Rate(pid, t, vals[i])
			if de != nil {
				results.U32(dsQResult(de))
				continue
			}
			results.U32(resultSuccess)
			if fetch {
				writeCoreRatingInfo(list, ri)
				count++
			}
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x28: // RateObjects(List<RatingTarget>, List<RateObjectParam>, bool transactional, bool fetchRatings)
		tn, err := r.ListHeader()
		if err != nil || tn > 100 {
			return bad()
		}
		targets := make([]coredatastore.RatingTarget, tn)
		for i := range tn {
			t, err := readCoreRatingTarget(r)
			if err != nil {
				return bad()
			}
			targets[i] = t
		}
		pn, err := r.ListHeader()
		if err != nil || pn != tn {
			return bad()
		}
		vals := make([]int32, pn)
		for i := range pn {
			v, err := readCoreRateParam(r)
			if err != nil {
				return bad()
			}
			vals[i] = v
		}
		_, _ = r.Bool() // transactional
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(targets))
		count := 0
		for i, t := range targets {
			ri, de := ds.Rate(pid, t, vals[i])
			if de != nil {
				results.U32(dsQResult(de))
				continue
			}
			results.U32(resultSuccess)
			if fetch {
				writeCoreRatingInfo(list, ri)
				count++
			}
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x10: // GetRating(DataStoreRatingTarget, u64 accessPassword) -> DataStoreRatingInfo
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return bad()
		}
		_, _ = r.U64() // accessPassword
		ri, de := ds.GetRating(pid, target)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, ri)
		return success(msg, w.Bytes()), true

	case 0x11: // GetRatings(List<u64> dataIds, u64 accessPassword) -> (List<Map<i8, RatingInfo>>, List<Result>)
		ids, err := readU64List(r, 100)
		if err != nil {
			return bad()
		}
		_, _ = r.U64() // accessPassword
		ratings, errs := ds.GetRatings(pid, ids)
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(ids))
		count := 0
		for i, rs := range ratings {
			if errs[i] != nil {
				results.U32(dsQResult(errs[i]))
				continue
			}
			list.List(len(rs))
			for _, slot := range rs {
				list.U8(uint8(slot.Slot))
				writeCoreRatingInfo(list, slot.Rating)
			}
			results.U32(resultSuccess)
			count++
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x17: // GetRatingWithLog(DataStoreRatingTarget, u64 accessPassword) -> (RatingInfo, RatingLog)
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return bad()
		}
		_, _ = r.U64() // accessPassword
		ri, rl, de := ds.GetRatingWithLog(pid, target)
		if de != nil {
			return dsErrResp(msg, de), true
		}
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, ri)
		w.StructOf(0, func(w *rmc.Writer) {
			w.Bool(rl.IsRated)
			w.U64(rl.PID)
			w.U32(uint32(rl.RatingValue))
			if rl.LockExpirationTime.IsZero() {
				w.U64(0)
			} else {
				w.U64(switchnex.MakeDateTime(rl.LockExpirationTime))
			}
		})
		return success(msg, w.Bytes()), true

	case 0x12: // ResetRating(DataStoreRatingTarget, u64 updatePassword)
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return bad()
		}
		_, _ = r.U64() // updatePassword
		if de := ds.ResetRating(pid, target); de != nil {
			return dsErrResp(msg, de), true
		}
		return success(msg, nil), true

	case 0x13: // ResetRatings(List<u64>, bool transactional) -> List<Result>
		ids, err := readU64List(r, 100)
		if err != nil {
			return bad()
		}
		_, _ = r.Bool() // transactional
		errs := ds.ResetRatings(pid, ids)
		w := rmc.NewWriter()
		w.List(len(errs))
		for _, de := range errs {
			w.U32(dsQResult(de))
		}
		return success(msg, w.Bytes()), true
	}

	return nil, false
}

// ---- wire readers ----

func readCorePermission(r *rmc.Reader) (coredatastore.Permission, error) {
	var perm coredatastore.Permission
	_, p, err := r.Struct()
	if err != nil {
		return perm, err
	}
	if perm.Permission, err = p.U8(); err != nil {
		return perm, err
	}
	if p.Remaining() > 0 {
		perm.RecipientIDs, _ = readU64List(p, 100)
	}
	return perm, nil
}

func readCoreStringList(r *rmc.Reader, maxItems uint32) ([]string, error) {
	n, err := r.ListHeader()
	if err != nil || n > maxItems {
		return nil, err
	}
	out := make([]string, 0, n)
	for range n {
		s, err := r.String()
		if err != nil {
			return out, err
		}
		out = append(out, s)
	}
	return out, nil
}

func readCoreRatingInitList(r *rmc.Reader) []coredatastore.RatingInit {
	n, err := r.ListHeader()
	if err != nil || n > 16 {
		return nil
	}
	out := make([]coredatastore.RatingInit, 0, n)
	for range n {
		_, ws, err := r.Struct()
		if err != nil {
			break
		}
		slot, err := ws.U8()
		if err != nil {
			break
		}
		_, rp, err := ws.Struct()
		if err != nil {
			break
		}
		var ri coredatastore.RatingInit
		ri.Slot = int8(slot)
		ri.Flag, _ = rp.U8()
		ri.InternalFlag, _ = rp.U8()
		ri.LockType, _ = rp.U8()
		if v, err := rp.I64(); err == nil {
			ri.InitialValue = v
		}
		if v, err := rp.U32(); err == nil {
			ri.RangeMin = int32(v)
		}
		if v, err := rp.U32(); err == nil {
			ri.RangeMax = int32(v)
		}
		if v, err := rp.U8(); err == nil {
			ri.PeriodHour = int8(v)
		}
		if v, err := rp.U16(); err == nil {
			ri.PeriodDay = int16(v)
		}
		out = append(out, ri)
	}
	return out
}

func readCorePreparePost(r *rmc.Reader) (coredatastore.PreparePostParam, error) {
	p := coredatastore.PreparePostParam{PersistenceSlot: coredatastore.NoPersistenceSlot}
	_, s, err := r.Struct()
	if err != nil {
		return p, err
	}
	if p.Size, err = s.U32(); err != nil {
		return p, err
	}
	if p.Name, err = s.String(); err != nil {
		return p, err
	}
	if p.DataType, err = s.U16(); err != nil {
		return p, err
	}
	if p.MetaBinary, err = s.QBuffer(); err != nil {
		return p, err
	}
	if p.Permission, err = readCorePermission(s); err != nil {
		return p, err
	}
	if p.DelPermission, err = readCorePermission(s); err != nil {
		return p, err
	}
	p.Flag, _ = s.U32()
	p.Period, _ = s.U16()
	p.ReferDataID, _ = s.U32()
	if s.Remaining() > 0 {
		p.Tags, _ = readCoreStringList(s, 64)
	}
	if s.Remaining() > 0 {
		p.RatingInit = readCoreRatingInitList(s)
	}
	if s.Remaining() > 0 {
		if _, pi, err := s.Struct(); err == nil {
			if slot, err := pi.U16(); err == nil {
				p.PersistenceSlot = slot
			}
		}
	}
	return p, nil
}

func readCorePrepareGet(r *rmc.Reader) (coredatastore.PrepareGetParam, error) {
	var p coredatastore.PrepareGetParam
	_, s, err := r.Struct()
	if err != nil {
		return p, err
	}
	if p.DataID, err = s.U64(); err != nil {
		return p, err
	}
	if _, err = s.U32(); err != nil { // lockId
		return p, err
	}
	if _, t, err := s.Struct(); err == nil {
		p.PersistenceTarget.OwnerID, _ = t.U64()
		p.PersistenceTarget.Slot, _ = t.U16()
	}
	return p, nil
}

func readCoreGetMeta(r *rmc.Reader) (coredatastore.GetMetaParam, error) {
	var g coredatastore.GetMetaParam
	_, s, err := r.Struct()
	if err != nil {
		return g, err
	}
	if g.DataID, err = s.U64(); err != nil {
		return g, err
	}
	if _, t, err := s.Struct(); err == nil {
		g.PersistenceTarget.OwnerID, _ = t.U64()
		g.PersistenceTarget.Slot, _ = t.U16()
	}
	g.ResultOption, _ = s.U8()
	return g, nil
}

func readCoreChangeMeta(r *rmc.Reader) (coredatastore.ChangeMetaParam, error) {
	var p coredatastore.ChangeMetaParam
	ver, s, err := r.Struct()
	if err != nil {
		return p, err
	}
	if p.DataID, err = s.U64(); err != nil {
		return p, err
	}
	if p.ModifiesFlag, err = s.U32(); err != nil {
		return p, err
	}
	if p.Name, err = s.String(); err != nil {
		return p, err
	}
	if p.Permission, err = readCorePermission(s); err != nil {
		return p, err
	}
	if p.DelPermission, err = readCorePermission(s); err != nil {
		return p, err
	}
	if p.Period, err = s.U16(); err != nil {
		return p, err
	}
	if p.MetaBinary, err = s.QBuffer(); err != nil {
		return p, err
	}
	if p.Tags, err = readCoreStringList(s, 64); err != nil {
		return p, err
	}
	_, _ = s.U64() // updatePassword
	_, _ = s.U32() // referredCnt
	p.DataType, _ = s.U16()
	p.Status, _ = s.U8()
	if s.Remaining() > 0 {
		_, _, _ = s.Struct() // compareParam
	}
	if ver >= 1 && s.Remaining() > 0 {
		if _, t, err := s.Struct(); err == nil {
			p.PersistenceTarget.OwnerID, _ = t.U64()
			p.PersistenceTarget.Slot, _ = t.U16()
		}
	}
	return p, nil
}

func readCoreDeleteID(r *rmc.Reader) (uint64, error) {
	_, p, err := r.Struct()
	if err != nil {
		return 0, err
	}
	return p.U64()
}

func readCoreRatingTarget(r *rmc.Reader) (coredatastore.RatingTarget, error) {
	var t coredatastore.RatingTarget
	_, s, err := r.Struct()
	if err != nil {
		return t, err
	}
	if t.DataID, err = s.U64(); err != nil {
		return t, err
	}
	slot, err := s.U8()
	if err != nil {
		return t, err
	}
	t.Slot = int8(slot)
	return t, nil
}

func readCoreRateParam(r *rmc.Reader) (int32, error) {
	_, s, err := r.Struct()
	if err != nil {
		return 0, err
	}
	v, err := s.U32()
	return int32(v), err
}

func readCoreSearchParam(r *rmc.Reader) (coredatastore.SearchParam, error) {
	q := coredatastore.SearchParam{Limit: 20}
	ver, s, err := r.Struct()
	if err != nil {
		return q, err
	}
	if q.SearchTarget, err = s.U8(); err != nil {
		return q, err
	}
	if q.OwnerIDs, err = readU64List(s, 100); err != nil {
		return q, err
	}
	q.OwnerType, _ = s.U8()
	_, _ = readU64List(s, 100) // destinationIds
	q.DataType, _ = s.U16()
	if v, err := s.U64(); err == nil {
		q.CreatedAfter = switchnex.ParseDateTime(v)
	}
	if v, err := s.U64(); err == nil {
		q.CreatedBefore = switchnex.ParseDateTime(v)
	}
	if v, err := s.U64(); err == nil {
		q.UpdatedAfter = switchnex.ParseDateTime(v)
	}
	if v, err := s.U64(); err == nil {
		q.UpdatedBefore = switchnex.ParseDateTime(v)
	}
	q.ReferDataID, _ = s.U32()
	q.Tags, _ = readCoreStringList(s, 16)
	q.ResultOrderColumn, _ = s.U8()
	q.ResultOrder, _ = s.U8()
	if off, length, err := readResultRange(s); err == nil {
		q.Offset = min(off, 100000)
		if length > 0 {
			q.Limit = min(length, 100)
		}
	}
	if v, err := s.U8(); err == nil {
		q.ResultOption = v
	}
	if v, err := s.U32(); err == nil {
		q.MinimalRatingFrequency = v
	}
	if s.Remaining() > 0 {
		_, _ = s.Bool() // useCache (rev >= 1 / NEX 4.0)
	}
	if s.Remaining() > 0 {
		if b, err := s.Bool(); err == nil {
			q.HasTotalCountFlag = ver >= 3 || s.Remaining() >= 4
			q.TotalCountEnabled = b
		}
	}
	if s.Remaining() > 0 {
		if n, err := s.ListHeader(); err == nil && n <= 16 {
			q.DataTypes = make([]uint16, 0, n)
			for range n {
				dt, err := s.U16()
				if err != nil {
					break
				}
				q.DataTypes = append(q.DataTypes, dt)
			}
		}
	}
	return q, nil
}

// ---- wire writers ----

func writeCoreReqGetInfo(w *rmc.Writer, info coredatastore.ReqGetInfo) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(info.URL)
		w.EmptyList() // request headers
		w.U32(info.Size)
		w.Buffer(nil) // root CA
		w.U64(info.DataID)
	})
}

func writeCorePermission(w *rmc.Writer, p coredatastore.Permission) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U8(p.Permission)
		w.List(len(p.RecipientIDs))
		for _, id := range p.RecipientIDs {
			w.U64(id)
		}
	})
}

func writeCoreRatingInfo(w *rmc.Writer, ri coredatastore.RatingInfo) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(uint64(ri.TotalValue))
		w.U32(ri.Count)
		w.U64(uint64(ri.InitialValue))
	})
}

func writeCoreMetaInfo(w *rmc.Writer, o coredatastore.MetaInfo) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(o.DataID)
		w.U64(o.OwnerID)
		w.U32(o.Size)
		w.String(o.Name)
		w.U16(o.DataType)
		w.QBuffer(o.MetaBinary)
		writeCorePermission(w, o.Permission)
		writeCorePermission(w, o.DelPermission)
		w.U64(switchnex.MakeDateTime(o.CreatedTime))
		w.U64(switchnex.MakeDateTime(o.UpdatedTime))
		w.U16(o.Period)
		w.U8(o.Status)
		w.U32(o.ReferredCnt)
		w.U32(o.ReferDataID)
		w.U32(o.Flag)
		w.U64(switchnex.MakeDateTime(o.ReferredTime))
		w.U64(switchnex.MakeDateTime(o.ExpireTime))
		w.List(len(o.Tags))
		for _, t := range o.Tags {
			w.String(strings.TrimSpace(t))
		}
		w.List(len(o.Ratings))
		for _, rt := range o.Ratings {
			w.StructOf(0, func(w *rmc.Writer) {
				w.U8(uint8(rt.Slot))
				writeCoreRatingInfo(w, rt.Rating)
			})
		}
	})
}

func encodeCoreMetaList(metas []coredatastore.MetaInfo, errs []*coredatastore.Error) []byte {
	list, results := rmc.NewWriter(), rmc.NewWriter()
	results.List(len(metas))
	n := 0
	for i, mi := range metas {
		if errs[i] != nil {
			results.U32(dsQResult(errs[i]))
			continue
		}
		writeCoreMetaInfo(list, mi)
		results.U32(resultSuccess)
		n++
	}
	w := rmc.NewWriter()
	w.List(n)
	w.Raw(list.Bytes())
	w.Raw(results.Bytes())
	return w.Bytes()
}
