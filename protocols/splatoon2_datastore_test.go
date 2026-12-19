// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"encoding/binary"
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestSplatoon2CustomDataStore(t *testing.T) {
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.DataStore = DSEmptySuccess
	call := func(method uint32, body []byte) []byte {
		return dataStoreHandler(env, &prudplite.Connection{PID: 42}, &rmc.RMCMessage{
			Protocol: ProtoDataStore, MethodID: method, CallID: 1, Body: body,
		})
	}

	// 0x31 GetCoconutObjects (matches exact 15B prod capture: empty pid list, region=1, postType=4, festId=-1)
	coconutReq := rmc.NewWriter()
	coconutReq.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList()
		w.U8(1)
		w.U8(4)
		w.U32(0xffffffff)
	})
	body := decodeSuccessBody(t, call(0x31, coconutReq.Bytes()))
	rr := rmc.NewReader(body)
	n1, e1 := rr.ListHeader()
	n2, e2 := rr.ListHeader()
	if e1 != nil || e2 != nil || n1 != 0 || n2 != 0 || rr.Remaining() != 0 {
		t.Fatalf("0x31 empty coconut: n1=%d n2=%d rem=%d errs=%v/%v", n1, n2, rr.Remaining(), e1, e2)
	}

	// 0x32 Coconut report/register
	act := rmc.NewWriter()
	act.StructOf(0, func(w *rmc.Writer) {
		w.U64(12345)
		w.String("https://verse.openpak.org/p/1")
		w.String("en")
	})
	if b := decodeSuccessBody(t, call(0x32, act.Bytes())); len(b) != 0 {
		t.Fatalf("0x32 expected empty body, got %dB", len(b))
	}

	// 0x37 GetAnemoOrder with no pending order -> Struct(0){-1,-1,-1,-1}
	anemoEmpty := decodeSuccessBody(t, call(0x37, nil))
	_, pin, err := rmc.NewReader(anemoEmpty).Struct()
	if err != nil {
		t.Fatalf("0x37 struct: %v", err)
	}
	for i := range 4 {
		v, err := pin.U32()
		if err != nil || v != 0xffffffff {
			t.Fatalf("0x37 empty field %d = %#x err=%v, want 0xffffffff", i, v, err)
		}
	}

	// Queue an Annie's Gear Shop order, verify 0x37 returns it, then complete via 0x38.
	if err := env.SetS2AnemoOrder(42, AnemoOrder{GearKind: 2, GearID: 3000, MainSkill: 201, Price: 0, Source: "rewards", Label: "Studio Headphones"}); err != nil {
		t.Fatalf("SetS2AnemoOrder: %v", err)
	}
	anemoQueued := decodeSuccessBody(t, call(0x37, nil))
	_, qin, err := rmc.NewReader(anemoQueued).Struct()
	if err != nil {
		t.Fatalf("0x37 queued struct: %v", err)
	}
	k, _ := qin.U32()
	gid, _ := qin.U32()
	sk, _ := qin.U32()
	pr, _ := qin.U32()
	if k != 2 || gid != 3000 || sk != 201 || pr != 0 {
		t.Fatalf("0x37 queued = (%d,%d,%d,%d), want (2,3000,201,0)", k, gid, sk, pr)
	}
	completeReq := rmc.NewWriter()
	completeReq.StructOf(0, func(w *rmc.Writer) {
		w.U32(2)
		w.U32(3000)
		w.U32(201)
		w.U32(0)
	})
	if b := decodeSuccessBody(t, call(0x38, completeReq.Bytes())); len(b) != 0 {
		t.Fatalf("0x38 expected empty body, got %dB", len(b))
	}
	if st := env.S2AnemoStatus(42); st.Pending != nil || st.CompletedCount != 1 {
		t.Fatalf("after 0x38 pickup: %+v", st)
	}

	// 0x42 PreparePostPlayLog -> DataStoreReqPostInfo struct
	postBody := decodeSuccessBody(t, call(0x42, []byte{0, 0, 0, 0, 0}))
	_, pi, err := rmc.NewReader(postBody).Struct()
	if err != nil {
		t.Fatalf("0x42 struct: %v", err)
	}
	if id, err := pi.U64(); err != nil || id == 0 {
		t.Fatalf("0x42 dataId=%d err=%v", id, err)
	}

	// 0x43 PrepareGetPlayLog without CoreDataStore -> DataStore::NotFound
	getReq := rmc.NewWriter()
	getReq.StructOf(0, func(w *rmc.Writer) {
		w.U64(999)
		w.U64(0)
		w.U32(0)
	})
	raw43 := call(0x43, getReq.Bytes())
	if code, isErr := rmc.ResponseError(raw43); !isErr || code != rmc.ResultDataStoreNotFound {
		t.Fatalf("0x43 want NotFound (%#x), got isErr=%v code=%#x", rmc.ResultDataStoreNotFound, isErr, code)
	}

	// 0x3D (battle stats) and 0x45 (Salmon Run stats) -> empty success
	for _, m := range []uint32{0x2F, 0x30, 0x3D, 0x45} {
		if b := decodeSuccessBody(t, call(m, []byte{1, 2, 3})); len(b) != 0 {
			t.Fatalf("0x%X expected empty body, got %dB", m, len(b))
		}
	}
}

func TestSplatoon2CoconutAndPlayLogCoreBacked(t *testing.T) {
	ids := mapID{7: "acct-7", 8: "acct-8"}
	store, _ := newWireCoreDS(t, "splatoon-2", ids)

	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	env.DataStore = DSEmptySuccess
	env.CoreDataStore = store

	// 1. Player 7 posts a valid Inkopolis Square Coconut drawing (with valid 0x1B8+ MetaBinary)
	// AND a non-Coconut object with empty MetaBinary (which must be filtered out because Splatoon 2's
	// CoconutMgr dereferences MetaBinary.data() unconditionally and crashes on empty MetaBinary).
	metaBin := make([]byte, s2CoconutMetaMinBytes+16)
	binary.LittleEndian.PutUint64(metaBin[0:8], uint64(len(metaBin)))
	binary.LittleEndian.PutUint64(metaBin[8:16], s2CoconutHeaderSize)
	binary.LittleEndian.PutUint64(metaBin[0x1B0:0x1B8], 16)
	postBody := dsCall(t, env, 7, 0x18, buildPreparePost("plaza-drawing", 1, 16, 0xFFFF, metaBin))
	_, pi, err := rmc.NewReader(postBody).Struct()
	if err != nil {
		t.Fatalf("0x18 struct: %v", err)
	}
	drawingID, err := pi.U64()
	if err != nil || drawingID == 0 {
		t.Fatalf("0x18 dataID=%d err=%v", drawingID, err)
	}
	comp := rmc.NewWriter()
	comp.StructOf(0, func(w *rmc.Writer) { w.U64(drawingID); w.Bool(true) })
	dsCall(t, env, 7, 0x1A, comp.Bytes())

	// Non-Coconut object with empty MetaBinary (matches prod objects id=49/94 that crashed Inkopolis News).
	emptyMetaPost := dsCall(t, env, 7, 0x18, buildPreparePost("", 0, 452, 0xFFFF, nil))
	_, epi, err := rmc.NewReader(emptyMetaPost).Struct()
	if err != nil {
		t.Fatalf("0x18 empty-meta struct: %v", err)
	}
	emptyID, _ := epi.U64()
	compEmpty := rmc.NewWriter()
	compEmpty.StructOf(0, func(w *rmc.Writer) { w.U64(emptyID); w.Bool(true) })
	dsCall(t, env, 7, 0x1A, compEmpty.Bytes())

	// 2. Player 7 posts a PlayLog via 0x42 PreparePostPlayLog + 0x1A CompletePostObject.
	plBody := dsCall(t, env, 7, 0x42, []byte{0, 0, 0, 0, 0})
	_, pli, err := rmc.NewReader(plBody).Struct()
	if err != nil {
		t.Fatalf("0x42 struct: %v", err)
	}
	playLogID, err := pli.U64()
	if err != nil || playLogID == 0 {
		t.Fatalf("0x42 playLogID=%d err=%v", playLogID, err)
	}
	playLogURL, _ := pli.String()
	if playLogURL == "" {
		t.Fatal("0x42 expected non-empty presigned upload URL")
	}
	compPL := rmc.NewWriter()
	compPL.StructOf(0, func(w *rmc.Writer) { w.U64(playLogID); w.Bool(true) })
	dsCall(t, env, 7, 0x1A, compPL.Bytes())

	// 3. Player 8 walks into Inkopolis Square and calls 0x31 GetCoconutObjects.
	// Must receive Player 7's drawing (with signed ReqGetInfo + metaBin) and NOT the PlayLog.
	coconutReq := rmc.NewWriter()
	coconutReq.StructOf(0, func(w *rmc.Writer) {
		w.EmptyList()
		w.U8(2)          // region
		w.U8(4)          // postType
		w.U32(0xffffffff) // festivalId
	})
	resp31 := dsCall(t, env, 8, 0x31, coconutReq.Bytes())
	rr := rmc.NewReader(resp31)
	nInfo, err := rr.ListHeader()
	if err != nil || nInfo != 1 {
		t.Fatalf("0x31 expected 1 coconut drawing (excluding playlog), got n=%d err=%v", nInfo, err)
	}
	_, info, err := rr.Struct()
	if err != nil {
		t.Fatalf("0x31 coconut struct: %v", err)
	}
	_, reqGet, err := info.Struct()
	if err != nil {
		t.Fatalf("0x31 ReqGetInfo: %v", err)
	}
	dlURL, _ := reqGet.String()
	if dlURL == "" {
		t.Fatal("0x31 expected non-empty ReqGetInfo URL")
	}
	_, meta, err := info.Struct()
	if err != nil {
		t.Fatalf("0x31 CoconutMetaInfo: %v", err)
	}
	gotID, _ := meta.U64()
	gotAuthor, _ := meta.U64()
	gotReg, _ := meta.U8()
	gotType, _ := meta.U8()
	_, _ = meta.U8()
	gotFest, _ := meta.U32()
	_, _ = meta.String()
	gotBin, _ := meta.QBuffer()
	if gotID != drawingID || gotAuthor != 7 || gotReg != 2 || gotType != 4 || gotFest != 0xffffffff || len(gotBin) != len(metaBin) {
		t.Fatalf("0x31 meta mismatch: id=%d author=%d reg=%d type=%d fest=%#x bin=%x", gotID, gotAuthor, gotReg, gotType, gotFest, gotBin)
	}
	nRes, err := rr.ListHeader()
	if err != nil || nRes != 1 {
		t.Fatalf("0x31 results count=%d err=%v", nRes, err)
	}
	resCode, _ := rr.U32()
	if resCode != resultSuccess {
		t.Fatalf("0x31 qResult=%#x, want %#x", resCode, resultSuccess)
	}

	// 4. Player 7 fetches their PlayLog via 0x43 PrepareGetPlayLog.
	req43 := rmc.NewWriter()
	req43.StructOf(0, func(w *rmc.Writer) {
		w.U64(playLogID)
		w.U64(0)
		w.U32(0)
	})
	resp43 := dsCall(t, env, 7, 0x43, req43.Bytes())
	_, g43, err := rmc.NewReader(resp43).Struct()
	if err != nil {
		t.Fatalf("0x43 struct: %v", err)
	}
	if u, _ := g43.String(); u == "" {
		t.Fatal("0x43 expected non-empty download URL")
	}
}
