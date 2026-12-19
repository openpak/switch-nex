// SPDX-License-Identifier: AGPL-3.0-only

// Splatoon 2's custom DataStore (0x73) extension methods (0x2F..0x45).
//
// Wire layouts verified directly from Splatoon 2 v5.5.2 (0100F8F0000A2000) main.bin
// DataStoreProtocolClient (ExtractCallSpecificResults + Add/Extract DDL):
//
//	0x31 (49) GetCoconutObjects(CoconutGetParam) -> (list<CoconutGetInfo>, list<qResult>)
//	0x32 (50) Report/RegisterCoconutPost(Struct{dataId u64, str1, str2}) -> empty
//	0x37 (55) GetAnemoOrder() -> Struct(0){int32 gearKind, int32 gearId, int32 mainSkill, int32 price}
//	0x38 (56) CompleteAnemoOrder(Struct(0){int32, int32, int32, int32}) -> empty
//	0x3D (61) UploadVSBattleResult(...) -> empty (recorded in PlayLog history & Rewards)
//	0x42 (66) PreparePostPlayLog(PlayLogPreparePostParam) -> DataStoreReqPostInfo
//	0x43 (67) PrepareGetPlayLog(PlayLogPrepareGetParam) -> DataStoreReqGetInfo
//	0x45 (69) UploadCoopResult(...) -> empty (recorded in PlayLog history & Rewards)
//	0x2F, 0x30, 0x33..0x36, 0x39..0x3C, 0x3E..0x41, 0x44: telemetry uploads -> empty
//
// Standard DataStore methods (0x01..0x2E, used for uploading Inkopolis Square Coconut
// drawings via PreparePostObject/CompletePostObject) fall through to coreDataStoreHandler.
package protocols

import (
	"encoding/binary"
	"log"
	"slices"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

const (
	s2PlayLogDataType     = uint16(0x7001)
	s2PlayLogTag          = "s2_playlog"
	s2CoconutMaxItems     = 32
	s2PlayLogMaxSize      = 256 << 10 // 256 KiB cap for PreparePostPlayLog
	s2CoconutMetaMinBytes = 0x1B8     // 440B header before compressed 320x120 drawing
	s2CoconutHeaderSize   = 0x1A0     // expected uint64 headerSize at +0x08 (main.bin 0x388388)
)

// isValidS2CoconutMeta validates the CoconutMetaInfo.MetaBinary layout expected
// by Splatoon 2 v5.5.2 CoconutMgr (main.bin 0x388378..0x3883b4). Returning an
// entry with an empty MetaBinary causes an immediate NULL-pointer dereference
// in the game client right before Inkopolis News.
func isValidS2CoconutMeta(meta []byte) bool {
	if len(meta) < s2CoconutMetaMinBytes {
		return false
	}
	totalSize := binary.LittleEndian.Uint64(meta[0:8])
	headerSize := binary.LittleEndian.Uint64(meta[8:16])
	drawingLen := binary.LittleEndian.Uint64(meta[0x1B0:0x1B8])
	if totalSize != uint64(len(meta)) || headerSize != s2CoconutHeaderSize {
		return false
	}
	return drawingLen <= uint64(len(meta)-s2CoconutMetaMinBytes)
}

func splatoon2DataStore(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	if msg.MethodID < 0x2F || msg.MethodID > 0x45 {
		return nil, false
	}
	var pid uint64
	if c != nil {
		pid = c.PID
	}
	switch msg.MethodID {
	case 0x31: // GetCoconutObjects -> (list<CoconutGetInfo>, list<qResult>)
		return s2GetCoconutObjects(env, pid, msg), true
	case 0x32: // Coconut post report/link -> empty
		return s2CoconutAction(env, pid, msg), true
	case 0x37: // GetAnemoOrder (Murch SplatNet Gear Shop check) -> Struct(0){i32, i32, i32, i32}
		return s2GetAnemoOrder(env, pid, msg), true
	case 0x38: // CompleteAnemoOrder (Murch pickup receipt) -> empty
		return s2CompleteAnemoOrder(env, pid, msg), true
	case 0x3D: // VS battle result upload -> empty
		recordS2PlayLog(env, pid, "vs", 0, len(msg.Body), "VS Battle")
		return success(msg, nil), true
	case 0x42: // PreparePostPlayLog -> DataStoreReqPostInfo
		return s2PreparePostPlayLog(env, pid, msg), true
	case 0x43: // PrepareGetPlayLog -> DataStoreReqGetInfo
		return s2PrepareGetPlayLog(env, pid, msg), true
	case 0x45: // Salmon Run result upload -> empty
		recordS2PlayLog(env, pid, "salmon_run", 0, len(msg.Body), "Salmon Run")
		return success(msg, nil), true
	default:
		// Remaining custom methods all have empty response handlers in main.bin.
		return success(msg, nil), true
	}
}

func s2GetCoconutObjects(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	_, in, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	pids, err := readU64List(in, 64)
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	region, e1 := in.U8()
	postType, e2 := in.U8()
	festivalID, e3 := in.U32()
	if e1 != nil || e2 != nil || e3 != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}

	writeEmpty := func() []byte {
		w := rmc.NewWriter()
		w.EmptyList() // list<CoconutGetInfo>
		w.EmptyList() // list<qResult>
		return success(msg, w.Bytes())
	}

	ds := env.CoreDataStore
	if ds == nil {
		return writeEmpty()
	}

	q := coredatastore.SearchParam{
		OwnerIDs:          pids,
		ResultOrderColumn: 1,    // created time
		ResultOrder:       1,    // descending (newest first)
		ResultOption:      0x05, // tags (0x01) + metaBinary (0x04)
		Limit:             s2CoconutMaxItems,
	}
	metas, _, de := ds.Search(pid, q)
	if de != nil || len(metas) == 0 {
		return writeEmpty()
	}

	infos := rmc.NewWriter()
	results := rmc.NewWriter()
	var resCodes []uint32
	n := 0
	for _, mi := range metas {
		if mi.DataType == s2PlayLogDataType || slices.Contains(mi.Tags, s2PlayLogTag) {
			continue
		}
		if !isValidS2CoconutMeta(mi.MetaBinary) {
			continue
		}
		getInfo, gde := ds.PrepareGet(pid, coredatastore.PrepareGetParam{DataID: mi.DataID})
		if gde != nil {
			continue
		}
		lang := ""
		for _, tag := range mi.Tags {
			if tag != "" {
				lang = tag
				break
			}
		}
		infos.StructOf(0, func(w *rmc.Writer) {
			writeCoreReqGetInfo(w, getInfo)
			w.StructOf(0, func(m *rmc.Writer) {
				m.U64(mi.DataID)
				m.U64(mi.OwnerID) // tweetId / author identifier
				m.U8(region)
				m.U8(postType)
				m.U8(0) // themeId
				m.U32(festivalID)
				m.String(lang)
				m.QBuffer(mi.MetaBinary)
			})
		})
		resCodes = append(resCodes, resultSuccess)
		n++
	}
	if n == 0 {
		return writeEmpty()
	}
	results.List(len(resCodes))
	for _, code := range resCodes {
		results.U32(code)
	}
	w := rmc.NewWriter()
	w.List(n)
	w.Raw(infos.Bytes())
	w.Raw(results.Bytes())
	return success(msg, w.Bytes())
}

func s2CoconutAction(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	_, in, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	dataID, e1 := in.U64()
	s1, e2 := in.String()
	s2, e3 := in.String()
	if e1 != nil || e2 != nil || e3 != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	log.Printf("[%s] datastore: pid=%s coconut 0x32 dataId=%d len=(%d,%d)", env.Name, redact.Tag(pid), dataID, len(s1), len(s2))
	return success(msg, nil)
}

func s2PreparePostPlayLog(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	ds := env.CoreDataStore
	if ds == nil {
		id := env.dataID.Add(1)
		recordS2PlayLog(env, pid, "playlog", id, len(msg.Body), "PlayLog")
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U64(id)
			w.String("")
			w.EmptyList()
			w.EmptyList()
			w.Buffer(nil)
		})
		return success(msg, w.Bytes())
	}
	info, de := ds.PreparePost(pid, coredatastore.PreparePostParam{
		Size:     s2PlayLogMaxSize,
		Name:     "s2_playlog",
		DataType: s2PlayLogDataType,
		Permission: coredatastore.Permission{
			Permission: 2, // private to owner
		},
		DelPermission: coredatastore.Permission{
			Permission: 2,
		},
		Tags: []string{s2PlayLogTag},
	})
	if de != nil {
		return dsErrResp(msg, de)
	}
	recordS2PlayLog(env, pid, "playlog", info.DataID, len(msg.Body), "PlayLog")
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(info.DataID)
		w.String(info.URL)
		w.EmptyList()
		formList(w, info.FormFields)
		w.Buffer(nil)
	})
	return success(msg, w.Bytes())
}

func s2PrepareGetPlayLog(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	_, in, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	dataID, e1 := in.U64()
	_, e2 := in.U64() // timestamp
	_, e3 := in.U32() // param
	if e1 != nil || e2 != nil || e3 != nil || dataID == 0 {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	ds := env.CoreDataStore
	if ds == nil {
		return errorResp(msg, rmc.ResultDataStoreNotFound)
	}
	info, de := ds.PrepareGet(pid, coredatastore.PrepareGetParam{DataID: dataID})
	if de != nil {
		return dsErrResp(msg, de)
	}
	w := rmc.NewWriter()
	writeCoreReqGetInfo(w, info)
	return success(msg, w.Bytes())
}
