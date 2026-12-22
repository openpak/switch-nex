package protocols

import (
	"context"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

type battleRatingStub struct {
	SMM2FullBackend
	prev    SMM2BattleRating
	cur     SMM2BattleRating
	penalty bool
}

func (b *battleRatingStub) GetBattleRating(_ context.Context, _ uint64) (SMM2BattleRating, SMM2BattleRating, bool, error) {
	return b.prev, b.cur, b.penalty, nil
}

func TestSMM2GetBattleModeRatingWireFormat(t *testing.T) {
	e := smm2Env()
	stub := &battleRatingStub{
		prev:    SMM2BattleRating{Rating: 840, Rank: 1},
		cur:     SMM2BattleRating{Rating: 840, Rank: 1},
		penalty: false,
	}
	e.SMM2 = stub
	e.SMM2Blobs = &fakeBlobs{sizes: map[string]int64{}}

	read0x75 := func() (bool, uint32, uint8, uint32, uint8) {
		t.Helper()
		body := call(t, e, 77, 0x75, nil)
		r := rmc.NewReader(body)
		pen, err := r.Bool()
		if err != nil {
			t.Fatalf("bool: %v", err)
		}
		_, pStruct, err := r.Struct()
		if err != nil {
			t.Fatalf("prev struct: %v", err)
		}
		pRate, _ := pStruct.U32()
		pRank, _ := pStruct.U8()
		_, cStruct, err := r.Struct()
		if err != nil {
			t.Fatalf("cur struct: %v", err)
		}
		cRate, _ := cStruct.U32()
		cRank, _ := cStruct.U8()
		if r.Remaining() != 0 {
			t.Fatalf("trailing %d bytes", r.Remaining())
		}
		return pen, pRate, pRank, cRate, cRank
	}

	// Normal completed match: penaltyApplied=false, prev == cur.
	if pen, pr, pk, cr, ck := read0x75(); pen || pr != 840 || pk != 1 || cr != 840 || ck != 1 {
		t.Fatalf("normal 0x75 = (%v, %d/%d -> %d/%d), want (false, 840/1 -> 840/1)", pen, pr, pk, cr, ck)
	}

	// Interrupted Versus match penalized: penaltyApplied=true, prev != cur.
	stub.prev = SMM2BattleRating{Rating: 1020, Rank: 2}
	stub.cur = SMM2BattleRating{Rating: 990, Rank: 1}
	stub.penalty = true
	if pen, pr, pk, cr, ck := read0x75(); !pen || pr != 1020 || pk != 2 || cr != 990 || ck != 1 {
		t.Fatalf("penalized 0x75 = (%v, %d/%d -> %d/%d), want (true, 1020/2 -> 990/1)", pen, pr, pk, cr, ck)
	}
}
