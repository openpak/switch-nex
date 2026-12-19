package protocols

import (
	"testing"

	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

func TestSplatoon2Festival(t *testing.T) {
	env := NewEnv("splatoon-2", "127.0.0.1", 22320)
	c := &prudplite.Connection{PID: 7}
	call := func(m uint32, body []byte) ([]byte, bool) {
		return rankingSplatoon2(env, c, &rmc.RMCMessage{Protocol: 0x70, MethodID: m, Body: body})
	}
	vote := rmc.NewWriter()
	vote.StructOf(0, func(w *rmc.Writer) { w.U32(9); w.U8(1) })
	if _, ok := call(methodRankingS2UploadFestivalVote, vote.Bytes()); !ok {
		t.Fatal("vote not handled")
	}
	call(methodRankingS2UploadFestivalVote, vote.Bytes()) // repeat vote: still one participant
	score := rmc.NewWriter()
	score.StructOf(0, func(w *rmc.Writer) {
		w.U64(1)
		w.U8(0)
		w.U32(9)
		w.U8(1)
		w.U32(500)
		w.U32(0)
		w.U32(0)
		w.QBuffer(nil)
	})
	call(methodRankingS2UploadFestivalScore, score.Bytes())
	body := env.festivals.festivalResult(9)
	r := rmc.NewReader(body)
	ver, in, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	if ver != 1 {
		t.Fatalf("FestivalResult version = %d, want 1", ver)
	}
	id, _ := in.U32()
	n, _ := in.U32()
	np, _ := in.ListHeader()
	var parts [3]uint32
	for i := range parts {
		parts[i], _ = in.U32()
	}
	_, _ = in.ListHeader()
	var sc [3]uint32
	for i := range sc {
		sc[i], _ = in.U32()
	}
	_, _ = in.U64() // updatedTime
	_, _ = in.U8()  // v1 flag
	n64, _ := in.ListHeader()
	var sc64 [3]uint64
	for i := range sc64 {
		sc64[i], _ = in.U64()
	}
	if id != 9 || n != 1 || np != 3 || parts != [3]uint32{0, 1, 0} || sc != [3]uint32{0, 500, 0} || n64 != 3 || sc64 != [3]uint64{0, 500, 0} || in.Remaining() != 0 {
		t.Fatalf("result id=%d n=%d parts=%v scores=%v scores64=%v rest=%d", id, n, parts, sc, sc64, in.Remaining())
	}

	// FestivalViews sorts newest first, tracks leader, and clears leader on ties.
	if views := env.FestivalViews(); len(views) != 1 || views[0].ID != 9 || views[0].Leader == nil || *views[0].Leader != 1 || views[0].Participants != 1 {
		t.Fatalf("views: %+v", views)
	}
	tie := rmc.NewWriter()
	tie.StructOf(0, func(w *rmc.Writer) {
		w.U64(1)
		w.U8(0)
		w.U32(9)
		w.U8(0)
		w.U32(500)
		w.U32(0)
		w.U32(0)
		w.QBuffer(nil)
	})
	call(methodRankingS2UploadFestivalScore, tie.Bytes())
	other := rmc.NewWriter()
	other.StructOf(0, func(w *rmc.Writer) { w.U32(12); w.U8(2) })
	call(methodRankingS2UploadFestivalVote, other.Bytes())
	views := env.FestivalViews()
	if len(views) != 2 || views[0].ID != 12 || views[0].Leader != nil || views[1].ID != 9 || views[1].Leader != nil {
		t.Fatalf("sorted/tie views: %+v", views)
	}
}
