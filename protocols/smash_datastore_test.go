package protocols

import (
	"bytes"
	"testing"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/rmc"
)

func buildSmashPreparePost(name string, dataType uint16, size uint32, metaBin []byte) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(size)
		w.String(name)
		w.U16(dataType)
		w.QBuffer(metaBin)
		w.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.EmptyList() })
		w.StructOf(0, func(w *rmc.Writer) { w.U8(3); w.EmptyList() })
		w.U32(0)
		w.U16(90)
		w.U32(0)
		w.List(1)
		w.String("lang:en")
		w.EmptyList()
		w.StructOf(0, func(w *rmc.Writer) {
			w.U16(coredatastore.NoPersistenceSlot)
			w.Bool(false)
		})
		w.EmptyList()
	})
	return w.Bytes()
}

func buildSmashShareReq(post []byte, dataID uint64, ok bool, kind uint8, poster string, fighters []byte, stageAttr int64) []byte {
	w := rmc.NewWriter()
	w.Raw(post)
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(dataID)
		w.Bool(ok)
	})
	w.StructOf(1, func(w *rmc.Writer) {
		w.U8(kind)
		w.U8(0)
		w.U8(255)
		w.String(poster)
		w.String("")
		w.String("")
		w.Buffer(fighters)
		w.U8(1)
		w.List(3)
		w.String("country")
		w.WriteVariant(rmc.Variant{TypeID: 4, Str: "US"})
		w.String("stage")
		w.WriteVariant(rmc.Variant{TypeID: 1, I64: stageAttr})
		w.String("version")
		w.WriteVariant(rmc.Variant{TypeID: 6, U64: 0x9000})
		w.U32(1)
		w.U32(2)
	})
	return w.Bytes()
}

func buildSmashBrowseReq(dataType uint16, off, lim uint32) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.String("en")
		w.U16(dataType)
		w.U8(4)
		w.U8(3)
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(off)
			w.U32(lim)
		})
		w.List(2)
		w.StructOf(0, func(w *rmc.Writer) { w.U16(2); w.U32(0x9000) })
		w.StructOf(0, func(w *rmc.Writer) { w.U16(3); w.U32(0x9000) })
	})
	return w.Bytes()
}

func buildSmashActionReq(actions ...struct {
	id         uint64
	actionType int64
}) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.List(len(actions))
		for _, a := range actions {
			w.StructOf(0, func(w *rmc.Writer) {
				w.List(2)
				w.String("action_type")
				w.WriteVariant(rmc.Variant{TypeID: 1, I64: a.actionType})
				w.String("list_page_type")
				w.WriteVariant(rmc.Variant{TypeID: 1, I64: 1})
			})
			w.StructOf(0, func(w *rmc.Writer) {
				w.U64(a.id)
			})
		}
	})
	return w.Bytes()
}

type decodedShareMeta struct {
	dataID   uint64
	name     string
	dataType uint16
	likes    uint32
	kind     uint8
	fighters []byte
	code     string
	poster   string
}

func decodeBrowseResponse(t *testing.T, body []byte) ([]decodedShareMeta, uint16) {
	t.Helper()
	r := rmc.NewReader(body)
	_, base, err := r.Struct()
	if err != nil {
		t.Fatalf("base struct: %v", err)
	}
	n, err := base.ListHeader()
	if err != nil {
		t.Fatalf("list header: %v", err)
	}
	out := make([]decodedShareMeta, 0, n)
	for range n {
		_, itemS, err := base.Struct()
		if err != nil {
			t.Fatalf("C2ShareMetaInfo struct: %v", err)
		}
		_, metaS, err := itemS.Struct()
		if err != nil {
			t.Fatalf("DataStoreMetaInfo struct: %v", err)
		}
		var d decodedShareMeta
		d.dataID, _ = metaS.U64()
		_, _ = metaS.U64() // owner
		_, _ = metaS.U32() // size
		d.name, _ = metaS.String()
		d.dataType, _ = metaS.U16()
		_, _ = metaS.QBuffer()
		_, _, _ = metaS.Struct() // perm
		_, _, _ = metaS.Struct() // delPerm
		_, _ = metaS.U64()       // created
		_, _ = metaS.U64()       // updated
		_, _ = metaS.U16()       // period
		_, _ = metaS.U8()        // status
		_, _ = metaS.U32()       // referredCnt
		_, _ = metaS.U32()       // referDataID
		_, _ = metaS.U32()       // flag
		_, _ = metaS.U64()       // referred
		_, _ = metaS.U64()       // expire
		tagN, _ := metaS.ListHeader()
		for range tagN {
			_, _ = metaS.String()
		}
		rateN, err := metaS.ListHeader()
		if err != nil {
			t.Fatalf("ratings list: %v", err)
		}
		for range rateN {
			_, rs, _ := metaS.Struct()
			slot, _ := rs.U8()
			_, ri, _ := rs.Struct()
			tot, _ := ri.U64()
			_, _ = ri.U32()
			_, _ = ri.U64()
			if slot == 0 {
				d.likes = uint32(tot)
			}
		}

		d.kind, _ = itemS.U8()
		_, _ = itemS.U8()
		_, _ = itemS.U8()
		d.fighters, _ = itemS.Buffer()
		d.code, _ = itemS.String()
		_, _ = itemS.ListHeader()
		_, posterS, err := itemS.Struct()
		if err != nil {
			t.Fatalf("poster struct: %v", err)
		}
		_, _ = posterS.Bool()
		_, _ = posterS.U8()
		d.poster, _ = posterS.String()
		out = append(out, d)
	}
	_, der, err := r.Struct()
	if err != nil {
		t.Fatalf("derived total struct: %v", err)
	}
	tot, err := der.U16()
	if err != nil {
		t.Fatalf("total u16: %v", err)
	}
	return out, tot
}

func TestSmashSharedContentWireRoundTrip(t *testing.T) {
	const (
		pid1 uint64 = 0xBBBBBBBBBBBB0001
		pid2 uint64 = 0xBBBBBBBBBBBB0002
	)
	store, _ := newWireCoreDS(t, "super-smash-bros-ultimate", mapID{pid1: "acct-1", pid2: "acct-2"})
	sharedCh := make(chan coredatastore.SmashSharedItem, 4)

	e := testEnv()
	e.Name = "super-smash-bros-ultimate"
	e.DataStore = DSEmptyList
	e.CoreDataStore = store
	e.OnSmashShare = func(it coredatastore.SmashSharedItem) { sharedCh <- it }

	// Seed non-shared slot-0 record so we verify 0x42 skips it.
	dsCall(t, e, pid1, 0x15, buildSmashPreparePost("player-record", 16, 0, []byte{1, 2}))

	// Prepare + complete replay (type 2).
	prep1 := buildSmashPreparePost("Smash Replay", coredatastore.SmashDataTypeReplay, 2048, []byte{0xCA, 0xFE})
	_, p1, _ := rmc.NewReader(dsCall(t, e, pid1, 0x18, prep1)).Struct()
	id1, _ := p1.U64()
	code1, err := rmc.NewReader(dsCall(t, e, pid1, 0x3E, buildSmashShareReq(prep1, id1, true, 3, "Alice", []byte{6, 63}, 3))).String()
	if err != nil || len(code1) != 8 {
		t.Fatalf("0x3E code=%q err=%v", code1, err)
	}
	select {
	case got := <-sharedCh:
		if got.ShareCode != code1 || got.OwnerAccount != "acct-1" {
			t.Fatalf("OnSmashShare callback = %+v", got)
		}
	case <-time.After(time.Second):
		t.Fatal("OnSmashShare was not called")
	}

	// Prepare + complete stage (type 3).
	prep2 := buildSmashPreparePost("Custom Stage", coredatastore.SmashDataTypeStage, 1024, []byte{0xBE, 0xEF})
	_, p2, _ := rmc.NewReader(dsCall(t, e, pid2, 0x18, prep2)).Struct()
	id2, _ := p2.U64()
	code2, err := rmc.NewReader(dsCall(t, e, pid2, 0x3E, buildSmashShareReq(prep2, id2, true, 4, "Bob", nil, 10))).String()
	if err != nil || len(code2) != 8 {
		t.Fatalf("0x3E stage code=%q err=%v", code2, err)
	}

	// Failed upload returns DataStore::NotFound without publishing.
	if _, _, code := decodeResponse(Dispatch(e, conn(pid1), request(ProtoDataStore, 0x3E, buildSmashShareReq(prep1, 999999, false, 3, "Alice", nil, 1)))); code != rmc.ResultDataStoreNotFound {
		t.Fatalf("failed 0x3E want NotFound, got %#x", code)
	}

	// Like stage via 0x60 batch actions (alongside view=0, unlike).
	dsCall(t, e, pid1, 0x60, buildSmashActionReq(
		struct {
			id         uint64
			actionType int64
		}{id: id1, actionType: 0},
		struct {
			id         uint64
			actionType int64
		}{id: id2, actionType: 3},
	))

	// Browse Hot! (0xFFFF): stage should rank first with 1 like, replay second with 0.
	hot, total := decodeBrowseResponse(t, dsCall(t, e, pid1, 0x42, buildSmashBrowseReq(0xFFFF, 0, 100)))
	if total != 2 || len(hot) != 2 {
		t.Fatalf("Hot! browse = (%d items, total=%d)", len(hot), total)
	}
	if hot[0].dataID != id2 || hot[0].code != code2 || hot[0].likes != 1 || hot[0].poster != "Bob" {
		t.Fatalf("hot[0] = %+v, want stage id=%d code=%s likes=1", hot[0], id2, code2)
	}
	if hot[1].dataID != id1 || !bytes.Equal(hot[1].fighters, []byte{6, 63}) || hot[1].likes != 0 {
		t.Fatalf("hot[1] = %+v, want replay id=%d fighters=[6 63]", hot[1], id1)
	}

	// Browse Stages tab only.
	stages, stTotal := decodeBrowseResponse(t, dsCall(t, e, pid1, 0x42, buildSmashBrowseReq(coredatastore.SmashDataTypeStage, 0, 100)))
	if stTotal != 1 || len(stages) != 1 || stages[0].dataID != id2 {
		t.Fatalf("stages browse = (%+v, total=%d)", stages, stTotal)
	}

	// Unlike stage via 0x60 (action_type=4) clears its like back to 0.
	dsCall(t, e, pid1, 0x60, buildSmashActionReq(struct {
		id         uint64
		actionType int64
	}{id: id2, actionType: 4}))
	stages, _ = decodeBrowseResponse(t, dsCall(t, e, pid1, 0x42, buildSmashBrowseReq(coredatastore.SmashDataTypeStage, 0, 100)))
	if stages[0].likes != 0 {
		t.Fatalf("stage likes after unlike = %d, want 0", stages[0].likes)
	}

	// Download via 0x2D (GetObjectInfos).
	dw := rmc.NewWriter()
	dw.List(1)
	dw.U64(id1)
	dr := rmc.NewReader(dsCall(t, e, pid2, 0x2D, dw.Bytes()))
	if n, _ := dr.ListHeader(); n != 1 {
		t.Fatalf("0x2D list count = %d, want 1", n)
	}
	_, gi, _ := dr.Struct()
	getURL, _ := gi.String()
	_, _ = gi.ListHeader()
	sz, _ := gi.U32()
	if getURL == "" || sz != 2048 {
		t.Fatalf("0x2D info url=%q sz=%d", getURL, sz)
	}

	// Post-playback telemetry 0x4A and 0x4B.
	w4a := rmc.NewWriter()
	w4a.StructOf(0, func(w *rmc.Writer) { w.U64(id1); w.U8(3); w.U32(1) })
	dsCall(t, e, pid2, 0x4A, w4a.Bytes())

	w4b := rmc.NewWriter()
	w4b.List(2)
	w4b.StructOf(0, func(w *rmc.Writer) { w.U64(id1); w.U8(3); w.U32(1) })
	w4b.StructOf(0, func(w *rmc.Writer) { w.U64(id2); w.U8(1); w.U32(2) })
	r4b := rmc.NewReader(dsCall(t, e, pid2, 0x4B, w4b.Bytes()))
	if n, _ := r4b.ListHeader(); n != 2 {
		t.Fatalf("0x4B results = %d, want 2", n)
	}
	for range 2 {
		if res, _ := r4b.U32(); res != resultSuccess {
			t.Fatalf("0x4B result = %#x, want success", res)
		}
	}
}
