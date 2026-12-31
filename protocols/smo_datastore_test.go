package protocols

import (
	"bytes"
	"testing"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/rmc"
)

func buildBufferQueueParam(w *rmc.Writer, dataID uint64, slot uint32) {
	w.StructOf(0, func(s *rmc.Writer) {
		s.U64(dataID)
		s.U32(slot)
	})
}

func TestSMOBufferQueues(t *testing.T) {
	env := testEnv()
	env.DataStore = DSBalloonErrors

	// 0x2F AddToBufferQueue
	req := rmc.NewWriter()
	buildBufferQueueParam(req, 1001, 2)
	req.QBuffer([]byte("coin-reward-1"))
	if body := dsCall(t, env, 7, 0x2F, req.Bytes()); len(body) != 0 {
		t.Fatalf("0x2F expected empty body, got %x", body)
	}

	// 0x30 AddToBufferQueues (2 items, one on same queue, one on slot 3)
	req = rmc.NewWriter()
	req.List(2)
	buildBufferQueueParam(req, 1001, 2)
	buildBufferQueueParam(req, 1001, 3)
	req.List(2)
	req.QBuffer([]byte("coin-reward-2"))
	req.QBuffer([]byte("burst-notice"))
	body := dsCall(t, env, 7, 0x30, req.Bytes())
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("0x30 list header n=%d err=%v", n, err)
	}
	for i := range 2 {
		res, _ := r.U32()
		if res != resultSuccess {
			t.Fatalf("0x30 result[%d]=%#x, want success", i, res)
		}
	}

	// 0x31 GetBufferQueue(1001, 2) -> 2 buffers in FIFO order
	req = rmc.NewWriter()
	buildBufferQueueParam(req, 1001, 2)
	body = dsCall(t, env, 7, 0x31, req.Bytes())
	r = rmc.NewReader(body)
	n, err = r.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("0x31 count=%d err=%v", n, err)
	}
	b0, _ := r.QBuffer()
	b1, _ := r.QBuffer()
	if !bytes.Equal(b0, []byte("coin-reward-1")) || !bytes.Equal(b1, []byte("coin-reward-2")) {
		t.Fatalf("0x31 got %q, %q", b0, b1)
	}

	// 0x32 GetBufferQueues([(1001,2), (1001,3)])
	req = rmc.NewWriter()
	req.List(2)
	buildBufferQueueParam(req, 1001, 2)
	buildBufferQueueParam(req, 1001, 3)
	body = dsCall(t, env, 7, 0x32, req.Bytes())
	r = rmc.NewReader(body)
	n, err = r.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("0x32 outer count=%d err=%v", n, err)
	}
	q0n, _ := r.ListHeader()
	for range q0n {
		_, _ = r.QBuffer()
	}
	q1n, _ := r.ListHeader()
	if q0n != 2 || q1n != 1 {
		t.Fatalf("0x32 inner counts=%d,%d want 2,1", q0n, q1n)
	}
	q1b, _ := r.QBuffer()
	if !bytes.Equal(q1b, []byte("burst-notice")) {
		t.Fatalf("0x32 slot 3 got %q", q1b)
	}
	rn, _ := r.ListHeader()
	if rn != 2 {
		t.Fatalf("0x32 results count=%d want 2", rn)
	}
	for i := range 2 {
		res, _ := r.U32()
		if res != resultSuccess {
			t.Fatalf("0x32 result[%d]=%#x", i, res)
		}
	}

	// 0x33 ClearBufferQueues([(1001,2)])
	req = rmc.NewWriter()
	req.List(1)
	buildBufferQueueParam(req, 1001, 2)
	body = dsCall(t, env, 7, 0x33, req.Bytes())
	r = rmc.NewReader(body)
	if rn, _ := r.ListHeader(); rn != 1 {
		t.Fatalf("0x33 count=%d", rn)
	}
	if res, _ := r.U32(); res != resultSuccess {
		t.Fatalf("0x33 res=%#x", res)
	}
	if got := env.smoBufs.get(1001, 2); len(got) != 0 {
		t.Fatalf("slot 2 not cleared: %d left", len(got))
	}
	if got := env.smoBufs.get(1001, 3); len(got) != 1 {
		t.Fatalf("slot 3 unexpectedly cleared")
	}
}

func TestSMOSearchBalloonAndFetchMyInfos(t *testing.T) {
	const (
		pidAlice uint64 = 0x1001
		pidBob   uint64 = 0x1002
		pidCarol uint64 = 0x1003
	)
	store, _ := newWireCoreDS(t, "super-mario-odyssey", mapID{
		pidAlice: "acct-alice",
		pidBob:   "acct-bob",
		pidCarol: "acct-carol",
	})

	env := testEnv()
	env.DataStore = DSBalloonErrors
	env.CoreDataStore = store
	env.AccountName = func(pid uint64) string {
		switch pid {
		case pidAlice:
			return "Alice"
		case pidBob:
			return "Bob"
		case pidCarol:
			return "Carol"
		}
		return ""
	}
	env.SetFriends(pidAlice, []uint64{pidCarol})

	// Post achievement (slot 0, dataType 0) and kingdom balloon (dataType 3) for Bob, Carol, and Alice.
	postObj := func(pid uint64, name string, dt uint16, slot uint16, meta []byte) uint64 {
		body := dsCall(t, env, pid, 0x15, buildPreparePost(name, dt, 0, slot, meta))
		id, err := rmc.NewReader(body).U64()
		if err != nil || id == 0 {
			t.Fatalf("PostMetaBinary(%s): id=%d err=%v", name, id, err)
		}
		return id
	}
	aliceAch := postObj(pidAlice, "Alice", 0, 0, []byte("alice-ach"))
	aliceBal := postObj(pidAlice, "AliceBalloon", 3, coredatastore.NoPersistenceSlot, []byte("alice-pos"))
	postObj(pidBob, "Bob", 0, 0, []byte("bob-ach"))
	bobBal := postObj(pidBob, "BobBalloon", 3, coredatastore.NoPersistenceSlot, []byte("bob-pos"))
	carolAch := postObj(pidCarol, "Carol", 0, 0, []byte("carol-ach"))
	carolBal := postObj(pidCarol, "CarolBalloon", 3, coredatastore.NoPersistenceSlot, []byte("carol-pos"))

	// Add a payout buffer onto Alice's balloon (slot 1) and achievement (slot 0).
	qReq := rmc.NewWriter()
	buildBufferQueueParam(qReq, aliceBal, 1)
	qReq.QBuffer([]byte("found-by-bob"))
	dsCall(t, env, pidBob, 0x2F, qReq.Bytes())
	qReq = rmc.NewWriter()
	buildBufferQueueParam(qReq, aliceAch, 0)
	qReq.QBuffer([]byte("rank-up"))
	dsCall(t, env, pidAlice, 0x2F, qReq.Bytes())

	// 0x34 SearchBalloon as Alice for dataType=3: must exclude Alice, sort friend Carol before Bob.
	sReq := rmc.NewWriter()
	sReq.StructOf(0, func(s *rmc.Writer) {
		s.U16(3) // dataType (kingdom)
		s.U8(10) // userRank
		s.U8(2)  // resultSetCount
	})
	body := dsCall(t, env, pidAlice, 0x34, sReq.Bytes())
	r := rmc.NewReader(body)
	setCount, err := r.ListHeader()
	if err != nil || setCount != 1 {
		t.Fatalf("SearchBalloon setCount=%d err=%v", setCount, err)
	}
	_, setR, err := r.Struct()
	if err != nil {
		t.Fatalf("SearchBalloon resultSet struct: %v", err)
	}
	bCount, err := setR.ListHeader()
	if err != nil || bCount != 2 {
		t.Fatalf("SearchBalloon balloons=%d want 2 (err=%v)", bCount, err)
	}
	// First balloon must be Carol (friend).
	_, b0, err := setR.Struct()
	if err != nil {
		t.Fatalf("balloon[0] struct: %v", err)
	}
	id0, _ := b0.U64()
	owner0, _ := b0.U64()
	_, _ = b0.U32()    // size
	_, _ = b0.String() // name
	dt0, _ := b0.U16()
	meta0, _ := b0.QBuffer()
	_, _ = b0.U64() // created
	_, _ = b0.U64() // updated
	ownerDataID0, _ := b0.U64()
	ownerName0, _ := b0.String()
	isFriend0, _ := b0.Bool()
	if id0 != carolBal || owner0 != pidCarol || dt0 != 3 || !bytes.Equal(meta0, []byte("carol-pos")) ||
		ownerDataID0 != carolAch || ownerName0 != "Carol" || !isFriend0 {
		t.Fatalf("balloon[0] mismatch: id=%d owner=%d dt=%d meta=%q ownerData=%d ownerName=%q friend=%v",
			id0, owner0, dt0, meta0, ownerDataID0, ownerName0, isFriend0)
	}
	// Second balloon must be Bob (non-friend).
	_, b1, err := setR.Struct()
	if err != nil {
		t.Fatalf("balloon[1] struct: %v", err)
	}
	id1, _ := b1.U64()
	owner1, _ := b1.U64()
	_, _ = b1.U32()
	_, _ = b1.String()
	_, _ = b1.U16()
	_, _ = b1.QBuffer()
	_, _ = b1.U64()
	_, _ = b1.U64()
	_, _ = b1.U64()
	ownerName1, _ := b1.String()
	isFriend1, _ := b1.Bool()
	if id1 != bobBal || owner1 != pidBob || ownerName1 != "Bob" || isFriend1 {
		t.Fatalf("balloon[1] mismatch: id=%d owner=%d ownerName=%q friend=%v", id1, owner1, ownerName1, isFriend1)
	}

	// 0x35 FetchMyInfos as Alice for balloonDataTypes=[3]
	fReq := rmc.NewWriter()
	fReq.StructOf(0, func(s *rmc.Writer) {
		s.List(1)
		s.U16(3)
		s.U16(0) // additionalOperation
	})
	body = dsCall(t, env, pidAlice, 0x35, fReq.Bytes())
	r = rmc.NewReader(body)
	_, res, err := r.Struct()
	if err != nil {
		t.Fatalf("FetchMyInfos result struct: %v", err)
	}
	mbCount, err := res.ListHeader()
	if err != nil || mbCount != 1 {
		t.Fatalf("FetchMyInfos balloons=%d want 1 (err=%v)", mbCount, err)
	}
	_, mb, err := res.Struct()
	if err != nil {
		t.Fatalf("FetchMyInfos balloon[0]: %v", err)
	}
	mbID, _ := mb.U64()
	mbDT, _ := mb.U16()
	mbMeta, _ := mb.QBuffer()
	_, _ = mb.U64() // created
	_, _ = mb.U64() // updated
	mbCleared, _ := mb.Bool()
	// ratings map
	rMapN, _ := mb.ListHeader()
	for range rMapN {
		_, _ = mb.U8()
		_, _, _ = mb.Struct()
	}
	// buffers map
	bMapN, _ := mb.ListHeader()
	if mbID != aliceBal || mbDT != 3 || !bytes.Equal(mbMeta, []byte("alice-pos")) || mbCleared || bMapN != 1 {
		t.Fatalf("FetchMyInfos balloon mismatch: id=%d dt=%d meta=%q cleared=%v bufSlots=%d",
			mbID, mbDT, mbMeta, mbCleared, bMapN)
	}
	slotK, _ := mb.U8()
	slotLen, _ := mb.ListHeader()
	slotVal, _ := mb.QBuffer()
	if slotK != 1 || slotLen != 1 || !bytes.Equal(slotVal, []byte("found-by-bob")) {
		t.Fatalf("FetchMyInfos balloon buffer slot=%d len=%d val=%q", slotK, slotLen, slotVal)
	}

	// Achievement result
	_, ach, err := res.Struct()
	if err != nil {
		t.Fatalf("FetchMyInfos achievement: %v", err)
	}
	achID, _ := ach.U64()
	achDT, _ := ach.U16()
	achMeta, _ := ach.QBuffer()
	_, _ = ach.U64() // created
	arN, _ := ach.ListHeader()
	for range arN {
		_, _ = ach.U8()
		_, _, _ = ach.Struct()
	}
	abN, _ := ach.ListHeader()
	if achID != aliceAch || achDT != 0 || !bytes.Equal(achMeta, []byte("alice-ach")) || abN != 1 {
		t.Fatalf("FetchMyInfos achievement mismatch: id=%d dt=%d meta=%q bufSlots=%d", achID, achDT, achMeta, abN)
	}
}
