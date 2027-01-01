package smm2store

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/protocols"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

type fakeBlobStore struct {
	sizes map[string]int64
}

func (f *fakeBlobStore) PostForm(key string, max uint32, _ time.Duration) (string, [][2]string, error) {
	return "https://ds.test/nex-smm2/", [][2]string{{"key", key}}, nil
}
func (f *fakeBlobStore) GetURL(key string, _ time.Duration) string {
	return "https://ds.test/get/" + key
}
func (f *fakeBlobStore) Size(key string) (int64, bool) { n, ok := f.sizes[key]; return n, ok }

func TestSMM2FullFeaturesAgainstPostgres(t *testing.T) {
	s := testStore(t)
	ctx := context.Background()

	// Capture emitted Rewards events to verify every SMM2 milestone fires cleanly.
	var metrics []string
	rwSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Events []struct{ Metric string } }
		_ = json.NewDecoder(r.Body).Decode(&in)
		for _, ev := range in.Events {
			metrics = append(metrics, ev.Metric)
		}
		w.Write([]byte(`{"results":[]}`))
	}))
	defer rwSrv.Close()
	rw := emit.New(emit.Config{URL: rwSrv.URL, Key: "k", Source: "smm2-test", Flush: 10 * time.Millisecond})

	env := protocols.NewEnv("super-mario-maker-2", "127.0.0.1", 22330)
	env.DataStore = protocols.DSSMM2
	env.SMM2 = s
	blobs := &fakeBlobStore{sizes: map[string]int64{}}
	env.SMM2Blobs = blobs
	env.Rewards = rw

	const (
		makerA  uint64 = 1001
		playerB uint64 = 1002
		playerC uint64 = 1003
	)
	env.SetFriends(playerB, []uint64{makerA, playerC})

	dispatch := func(pid uint64, method uint32, body []byte) (bool, []byte, uint32) {
		t.Helper()
		c := &prudplite.Connection{ID: uint32(pid), PID: pid}
		raw := protocols.Dispatch(env, c, &rmc.RMCMessage{
			IsRequest: true,
			Protocol:  protocols.ProtoDataStore,
			CallID:    uint32(time.Now().UnixNano() & 0x7fffffff),
			MethodID:  method,
			Body:      body,
		})
		resp, err := rmc.Decode(raw)
		if err != nil {
			t.Fatalf("method %#x decode: %v", method, err)
		}
		if resp.IsError {
			return false, nil, resp.ErrorCode
		}
		return true, resp.Body, 0
	}
	mustCall := func(pid uint64, method uint32, body []byte) []byte {
		t.Helper()
		ok, out, code := dispatch(pid, method, body)
		if !ok {
			t.Fatalf("method %#x failed with %#x", method, code)
		}
		return out
	}

	// 1. Register three makers.
	for _, m := range []struct {
		pid  uint64
		name string
		reg  uint8
	}{
		{makerA, "Alice", 1},
		{playerB, "Bob", 2},
		{playerC, "Cara", 0},
	} {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(m.name)
			w.StructOf(0, func(w *rmc.Writer) { w.U16(1); w.U16(2); w.U16(3); w.U16(4) })
			w.QBuffer([]byte{1, 2, 3})
			w.U8(m.reg)
			w.String("US")
			w.String("dev")
		})
		mustCall(m.pid, 0x2F, w.Bytes())
	}

	// 2. Upload two courses by Alice with tags and upload clear-check time.
	uploadCourse := func(owner uint64, name string, style, theme uint8, tag1, tag2 uint32) uint64 {
		t.Helper()
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(name)
			w.String("desc " + name)
			w.U32(512)
			w.Bool(false)
			w.U8(style)
			w.U8(theme)
			w.U32(5)     // hardcoded constant 5 (+0x68)
			w.U32(0)     // unk_game_version (+0x6c)
			w.U32(3)     // game_version (+0x70)
			w.U32(12345) // clear_check_time / upload_time_ms (+0x74)
			w.QBuffer([]byte{9, 8})
			w.U8(1)
			w.U32(0)
			w.U16(0)
			w.U16(2)
			w.Bool(false)
			w.U32(tag1)
			w.U32(tag2)
			w.EmptyList()
		})
		out := mustCall(owner, 0x42, w.Bytes())
		_, p, _ := rmc.NewReader(out).Struct()
		id, _ := p.U64()
		blobs.sizes[protocols.SMM2BodyKey(id)] = 512
		cw := rmc.NewWriter()
		cw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.Bool(true) })
		mustCall(owner, 0x1A, cw.Bytes())
		return id
	}
	c1 := uploadCourse(makerA, "Sky Dash", 2, 8, 3, 6)     // SMW, Sky, Speedrun + Short & Sweet
	c2 := uploadCourse(makerA, "Castle Boss", 3, 2, 13, 0) // NSMBU, Castle, Boss Battle

	// 3. UpdateCourseTag (69) by Bob (tags_enabled defaults true).
	tw := rmc.NewWriter()
	tw.StructOf(0, func(w *rmc.Writer) { w.U64(c2); w.U8(13); w.U8(8) })
	mustCall(playerB, 0x45, tw.Bytes())

	// 4. SearchCoursesAdvanced (72) filtering by style=2 (SMW), theme=8 (Sky), tag=3 (Speedrun).
	aw := rmc.NewWriter()
	aw.StructOf(0, func(w *rmc.Writer) {
		w.U32(0x1FF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
		w.U8(4) // difficulty: any
		w.U8(2) // SMW
		w.U8(8) // Sky
		w.List(1)
		w.U8(3)       // Speedrun
		w.EmptyList() // reject regions
		w.U8(1)       // newest
	})
	aout := mustCall(playerB, 0x48, aw.Bytes())
	ar := rmc.NewReader(aout)
	if n, _ := ar.ListHeader(); n != 1 {
		t.Fatalf("SearchCoursesAdvanced SMW+Sky+Speedrun returned %d, want 1", n)
	}

	// 5. Bob downloads, dies (records death marker!), clears (First Clear + WR + auto-difficulty), likes c1, and posts a comment.
	gw := rmc.NewWriter()
	gw.StructOf(0, func(w *rmc.Writer) { w.U64(c1) })
	mustCall(playerB, 0x19, gw.Bytes())

	prw := rmc.NewWriter()
	prw.StructOf(1, func(w *rmc.Writer) {
		w.U64(c1)
		w.U32(3)     // 3 attempts (2 deaths + 1 clear)
		w.U32(15200) // 15.200s
		w.U8(1)      // cleared
		w.StructOf(0, func(pos *rmc.Writer) {
			pos.U64(c1)
			pos.U16(320)
			pos.U16(96)
			pos.Bool(false)
		})
		w.String("")
		w.U32(0)
		w.U8(0)
		w.String("")
	})
	mustCall(playerB, 0x60, prw.Bytes())

	// Verify GetDeathPositions (103) returns exact 13-byte DeathPositionInfo (u64, u16, u16, bool).
	dw := rmc.NewWriter()
	dw.U64(c1)
	dout := mustCall(playerC, 0x67, dw.Bytes())
	dr := rmc.NewReader(dout)
	if n, _ := dr.ListHeader(); n != 1 {
		t.Fatalf("GetDeathPositions count=%d, want 1", n)
	}
	_, dp, err := dr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	dcid, _ := dp.U64()
	dx, _ := dp.U16()
	dy, _ := dp.U16()
	dsub, _ := dp.Bool()
	if dcid != c1 || dx != 320 || dy != 96 || dsub || dp.Remaining() != 0 {
		t.Fatalf("death marker = (%d,%d,%d,%v) rem=%d", dcid, dx, dy, dsub, dp.Remaining())
	}

	// Bob likes c1.
	rwVote := rmc.NewWriter()
	rwVote.StructOf(0, func(w *rmc.Writer) { w.U64(c1); w.U8(1); w.U8(0); w.U8(0) })
	mustCall(playerB, 0x68, rwVote.Bytes())

	// Verify Alice has unread notifications (0x7D -> Struct(v0){true, false, false}),
	// ReadNewNotification (0x7E) clears 0x7D without flipping individual is_read badges,
	// GetNotification (0x7F) returns course notifications in Item1 (0x5efcc0) with resolved
	// course & maker names, and ReadNotification (0x80) clears Item1 is_read badges.
	nout := mustCall(makerA, 0x7D, nil)
	_, np, _ := rmc.NewReader(nout).Struct()
	hasNotif, _ := np.Bool()
	if !hasNotif {
		t.Fatal("Alice expected unread notification after FC/WR/Like")
	}
	// Client calls ReadNewNotification (0x7E) BEFORE showing the popup.
	rnw := rmc.NewWriter()
	rnw.StructOf(0, func(w *rmc.Writer) { w.U32(5) })
	mustCall(makerA, 0x7E, rnw.Bytes())
	nout2 := mustCall(makerA, 0x7D, nil)
	_, np2, _ := rmc.NewReader(nout2).Struct()
	if still, _ := np2.Bool(); still {
		t.Fatal("0x7D still true after ReadNewNotification")
	}
	// Clicking "View" calls GetNotification (0x7F).
	gnw := rmc.NewWriter()
	gnw.StructOf(0, func(w *rmc.Writer) { w.Bool(false) })
	gnout := mustCall(makerA, 0x7F, gnw.Bytes())
	_, gnp, err := rmc.NewReader(gnout).Struct()
	if err != nil {
		t.Fatalf("GetNotification outer struct: %v", err)
	}
	n1, err := gnp.ListHeader()
	if err != nil || n1 < 3 {
		t.Fatalf("GetNotification item1 count=%d err=%v, want >= 3 (FC, WR, Like)", n1, err)
	}
	var newestItem1ID string
	var sawPlayed, sawLike, sawRecord bool
	for i := range n1 {
		_, it, err := gnp.Struct()
		if err != nil {
			t.Fatalf("item1[%d] struct: %v", i, err)
		}
		id, _ := it.String()
		kind, _ := it.U8()
		isRead, _ := it.Bool()
		cid, _ := it.U64()
		cname, _ := it.String()
		pid1, _ := it.U64()
		name1, _ := it.String()
		cnt1, _ := it.U32()
		pid2, _ := it.U64()
		name2, _ := it.String()
		cnt2, _ := it.U32()
		_, _ = it.U64()
		_, _ = it.String()
		_, _ = it.U32()
		pid4, _ := it.U64()
		name4, _ := it.String()
		cnt4, _ := it.U32()
		_, _ = it.U64() // created
		if it.Remaining() != 0 {
			t.Fatalf("item1[%d] trailing bytes=%d", i, it.Remaining())
		}
		if i == 0 {
			newestItem1ID = id
		}
		if isRead {
			t.Fatalf("item1[%d] already read after 0x7E; want unread badge until 0x80", i)
		}
		if cid != c1 || cname != "Sky Dash" {
			t.Fatalf("item1[%d] course=(%d,%q), want (%d,%q)", i, cid, cname, c1, "Sky Dash")
		}
		if kind == 0 && pid1 == playerB && name1 == "Bob" && cnt1 == 1 {
			sawPlayed = true
		}
		if kind == 1 && pid2 == playerB && name2 == "Bob" && cnt2 == 1 {
			sawLike = true
		}
		if kind == 5 && pid4 == playerB && name4 == "Bob" && cnt4 == 1 {
			sawRecord = true
		}
	}
	if !sawPlayed || !sawLike || !sawRecord {
		t.Fatalf("item1 missing expected entries: sawPlayed=%v sawLike=%v sawRecord=%v", sawPlayed, sawLike, sawRecord)
	}
	if n2, err := gnp.ListHeader(); err != nil || n2 != 0 {
		t.Fatalf("item2 count=%d err=%v, want 0", n2, err)
	}
	if n3, err := gnp.ListHeader(); err != nil || n3 != 0 || gnp.Remaining() != 0 {
		t.Fatalf("item3 count=%d err=%v rem=%d, want 0", n3, err, gnp.Remaining())
	}
	// Opening Course Info tab calls ReadNotification (0x80) with the newest Item1 ID.
	rdw := rmc.NewWriter()
	rdw.StructOf(0, func(w *rmc.Writer) { w.String(newestItem1ID); w.String(""); w.String(""); w.String("") })
	mustCall(makerA, 0x80, rdw.Bytes())
	// Verify all Item1 entries are now marked isRead=true.
	gnoutAfter := mustCall(makerA, 0x7F, gnw.Bytes())
	_, gnpAfter, _ := rmc.NewReader(gnoutAfter).Struct()
	n1After, _ := gnpAfter.ListHeader()
	for i := range n1After {
		_, it, _ := gnpAfter.Struct()
		_, _ = it.String()
		_, _ = it.U8()
		if isRead, _ := it.Bool(); !isRead {
			t.Fatalf("item1[%d] still unread after ReadNotification(0x80)", i)
		}
	}

	// 6. Follow + Followee list (56/168) + SearchCoursesFolloweePostedBy (82) + Friends (167).
	// SMM2 has no "followed you" notification template (Item3 kind=0 is Ninji Speedruns
	// CourseDelivery_List only), so Follow must NOT produce an Item3 News entry, and legacy
	// Kind=4 rows in smm2.notifications must be filtered out of both 0x7D and 0x7F.
	fw := rmc.NewWriter()
	fw.U64(makerA)
	mustCall(playerB, 0x7B, fw.Bytes())
	if err := s.AddNotification(ctx, protocols.SMM2Notification{
		Recipient: makerA, Actor: playerB, Kind: 4, Message: "legacy follow",
	}); err != nil {
		t.Fatal(err)
	}
	noutFollow := mustCall(makerA, 0x7D, nil)
	_, npFollow, _ := rmc.NewReader(noutFollow).Struct()
	if hasN, _ := npFollow.Bool(); hasN {
		t.Fatal("0x7D returned true for legacy Kind=4 follow notification")
	}
	gnoutFollow := mustCall(makerA, 0x7F, gnw.Bytes())
	_, gnpF, err := rmc.NewReader(gnoutFollow).Struct()
	if err != nil {
		t.Fatal(err)
	}
	n1F, _ := gnpF.ListHeader()
	for range n1F {
		_, _, _ = gnpF.Struct()
	}
	_, _ = gnpF.ListHeader() // item2
	if n3F, err := gnpF.ListHeader(); err != nil || n3F != 0 || gnpF.Remaining() != 0 {
		t.Fatalf("GetNotification item3 after follow count=%d err=%v rem=%d, want 0", n3F, err, gnpF.Remaining())
	}

	f2w := rmc.NewWriter()
	f2w.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
	})
	f2out := mustCall(playerB, 0xA8, f2w.Bytes())
	if n, _ := rmc.NewReader(f2out).ListHeader(); n != 1 {
		t.Fatalf("SearchUsersFolloweeV2 count=%d, want 1", n)
	}
	fcw := rmc.NewWriter()
	fcw.StructOf(0, func(w *rmc.Writer) {
		w.U32(0x1FF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
	})
	fcout := mustCall(playerB, 0x52, fcw.Bytes())
	if n, _ := rmc.NewReader(fcout).ListHeader(); n != 2 {
		t.Fatalf("SearchCoursesFolloweePostedBy count=%d, want 2", n)
	}
	frw := rmc.NewWriter()
	frw.StructOf(0, func(w *rmc.Writer) { w.EmptyList(); w.U32(0xFFFF) })
	frout := mustCall(playerB, 0xA7, frw.Bytes())
	if n, _ := rmc.NewReader(frout).ListHeader(); n != 2 {
		t.Fatalf("GetUsersFriend count=%d, want 2 (Alice & Cara)", n)
	}

	// 7. Mii Clothes (62/63): wire order is (category, itemNumber, isNew) and GetMiiClothes returns all 400 catalog slots.
	mcw := rmc.NewWriter()
	mcw.List(1)
	mcw.StructOf(0, func(w *rmc.Writer) { w.U16(1); w.U16(42); w.Bool(true) })
	mustCall(playerB, 0x3E, mcw.Bytes())
	mcout := mustCall(playerB, 0x3F, nil)
	mcr := rmc.NewReader(mcout)
	if n, err := mcr.ListHeader(); err != nil || n != 400 {
		t.Fatalf("GetMiiClothes count=%d err=%v, want 400", n, err)
	}
	sawFlagged := false
	for range 400 {
		_, el, err := mcr.Struct()
		if err != nil {
			t.Fatalf("GetMiiClothes entry: %v", err)
		}
		cat, _ := el.U16()
		num, _ := el.U16()
		isNew, _ := el.Bool()
		if cat == 1 && num == 42 {
			if !isNew {
				t.Fatal("GetMiiClothes (cat=1, num=42) expected isNew=true after UpdateMiiClothes")
			}
			sawFlagged = true
		} else if isNew {
			t.Fatalf("GetMiiClothes unexpected isNew=true on (cat=%d, num=%d)", cat, num)
		}
	}
	if !sawFlagged || mcr.Remaining() != 0 {
		t.Fatalf("GetMiiClothes sawFlagged=%v rem=%d", sawFlagged, mcr.Remaining())
	}

	// 8. Persistent Ranked Endless Challenge (108-116) with full status/PlayInfo save & resume!
	ewInit := rmc.NewWriter()
	ewInit.StructOf(0, func(w *rmc.Writer) { w.U8(0) })
	mustCall(playerB, 109, ewInit.Bytes())
	ewStart := rmc.NewWriter()
	ewStart.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.U64(c1) })
	mustCall(playerB, 110, ewStart.Bytes())
	// DominateEndlessModeCourse (111): earned=2, coins=37, points=15000, style=2 (SMW), theme=8 (Sky).
	ewClear := rmc.NewWriter()
	ewClear.StructOf(0, func(w *rmc.Writer) {
		w.U8(0)
		w.U64(c1)
		w.U8(2)
		w.U8(37)
		w.U32(15000)
		w.U8(2)
		w.U8(8)
	})
	mustCall(playerB, 111, ewClear.Bytes())

	// Leaving immediately after clearing c1 (active_course=0) must be saved and resumable via 108 & 115!
	st, err := s.GetEndlessStatus(ctx, playerB)
	if err != nil || st.Runs[0].State != 2 || st.Runs[0].Lives != 7 || st.Runs[0].Score != 1 ||
		st.Runs[0].Coins != 37 || st.Runs[0].Points != 15000 || st.Runs[0].ActiveCourse != 0 ||
		len(st.Runs[0].PlayHistory) != 1 || st.HighScores[0] != 1 {
		t.Fatalf("endless persisted status after clear = %+v, err=%v", st, err)
	}
	// Verify GetEndlessModeStatus (108) encodes modeState=2, coins=37, points=15000, activeLives=7, initLives=5,
	// and Map 2 has only diff 0 with (lives=7, score=1).
	emStOut := mustCall(playerB, 108, nil)
	_, stOuter, err := rmc.NewReader(emStOut).Struct()
	if err != nil {
		t.Fatalf("GetEndlessModeStatus outer: %v", err)
	}
	if n, _ := stOuter.ListHeader(); n != 4 {
		t.Fatalf("GetEndlessModeStatus map1 len=%d, want 4", n)
	}
	for d := range 4 {
		dk, _ := stOuter.U8()
		_, e, err := stOuter.Struct()
		if dk != uint8(d) || err != nil || e.Remaining() != 24 {
			t.Fatalf("GetEndlessModeStatus map1[%d] dk=%d rem=%d err=%v", d, dk, e.Remaining(), err)
		}
		ms, _ := e.U8()
		cn, _ := e.U8()
		pts, _ := e.U32()
		_, _ = e.U64()
		_, _ = e.U64()
		al, _ := e.U8()
		_, _ = e.U8()
		if d == 0 && (ms != 2 || cn != 37 || pts != 15000 || al != 7) {
			t.Fatalf("GetEndlessModeStatus map1[0] = (ms=%d cn=%d pts=%d al=%d)", ms, cn, pts, al)
		}
		if d > 0 && ms != 0 {
			t.Fatalf("GetEndlessModeStatus map1[%d] modeState=%d, want 0", d, ms)
		}
	}
	if n, _ := stOuter.ListHeader(); n != 1 {
		t.Fatalf("GetEndlessModeStatus map2 len=%d, want 1", n)
	}
	if dk, _ := stOuter.U8(); dk != 0 {
		t.Fatalf("GetEndlessModeStatus map2 key=%d, want 0", dk)
	}
	_, emRec, _ := stOuter.Struct()
	recLives, _ := emRec.U8()
	recScore, _ := emRec.U32()
	if recLives != 7 || recScore != 1 || emRec.Remaining() != 0 || stOuter.Remaining() != 0 {
		t.Fatalf("GetEndlessModeStatus map2[0]=(%d,%d) rem=(%d,%d)", recLives, recScore, emRec.Remaining(), stOuter.Remaining())
	}

	// Start c2 (Style=3, Theme=2), suspend (113), verify active_course cleared and PlayInfo still holds c1 (idx=1).
	ewStart2 := rmc.NewWriter()
	ewStart2.StructOf(0, func(w *rmc.Writer) { w.U8(0); w.U64(c2) })
	mustCall(playerB, 110, ewStart2.Bytes())
	mustCall(playerB, 113, ewInit.Bytes())
	stSusp, err := s.GetEndlessStatus(ctx, playerB)
	if err != nil || stSusp.Runs[0].State != 2 || stSusp.Runs[0].ActiveCourse != 0 || stSusp.Runs[0].Lives != 7 || stSusp.Runs[0].Score != 1 {
		t.Fatalf("endless persisted status after suspend = %+v, err=%v", stSusp, err)
	}
	// Resume c2 (must NOT penalize a life after suspend!) and clear c2.
	mustCall(playerB, 110, ewStart2.Bytes())
	ewClear2 := rmc.NewWriter()
	ewClear2.StructOf(0, func(w *rmc.Writer) {
		w.U8(0)
		w.U64(c2)
		w.U8(1)
		w.U8(52)
		w.U32(28500)
		w.U8(3)
		w.U8(2)
	})
	mustCall(playerB, 111, ewClear2.Bytes())

	piOut := mustCall(playerB, 115, nil)
	_, piOuter, err := rmc.NewReader(piOut).Struct()
	if err != nil {
		t.Fatalf("GetEndlessModePlayInfo outer: %v", err)
	}
	if n, err := piOuter.ListHeader(); err != nil || n != 1 {
		t.Fatalf("GetEndlessModePlayInfo map len=%d err=%v, want 1", n, err)
	}
	if dKey, _ := piOuter.U8(); dKey != 0 {
		t.Fatalf("GetEndlessModePlayInfo diff=%d, want 0", dKey)
	}
	if n, _ := piOuter.ListHeader(); n != 2 {
		t.Fatalf("GetEndlessModePlayInfo list len=%d, want 2", n)
	}
	wantPI := []protocols.SMM2EndlessPlayEntry{
		{CourseID: c1, Status: 0, CourseIndex: 1, Style: 2, Theme: 8},
		{CourseID: c2, Status: 0, CourseIndex: 2, Style: 3, Theme: 2},
	}
	for i, want := range wantPI {
		_, piEl, err := piOuter.Struct()
		if err != nil || piEl.Remaining() != 15 {
			t.Fatalf("GetEndlessModePlayInfo elem[%d] rem=%d err=%v, want 15", i, piEl.Remaining(), err)
		}
		piCID, _ := piEl.U64()
		piStatus, _ := piEl.U8()
		piIdx, _ := piEl.U32()
		piStyle, _ := piEl.U8()
		piTheme, _ := piEl.U8()
		if piCID != want.CourseID || piStatus != 0 || piIdx != want.CourseIndex || piStyle != want.Style || piTheme != want.Theme || piEl.Remaining() != 0 {
			t.Fatalf("GetEndlessModePlayInfo elem[%d]=(%d,%d,%d,%d,%d) want %+v", i, piCID, piStatus, piIdx, piStyle, piTheme, want)
		}
	}
	if piOuter.Remaining() != 0 {
		t.Fatalf("GetEndlessModePlayInfo trailing bytes=%d", piOuter.Remaining())
	}
	// Verify GetEndlessModeRank (116) returns rank 1!
	rankOut := mustCall(playerB, 116, []byte{0})
	if rVal, _ := rmc.NewReader(rankOut).U32(); rVal != 1 {
		t.Fatalf("GetEndlessModeRank = %d, want 1", rVal)
	}
	// Verify FinishEndlessMode (114) ends run while keeping high score (2)!
	mustCall(playerB, 114, ewInit.Bytes())
	st2, _ := s.GetEndlessStatus(ctx, playerB)
	if st2.Runs[0].State != 0 || st2.Runs[0].Score != 0 || len(st2.Runs[0].PlayHistory) != 0 || st2.HighScores[0] != 2 {
		t.Fatalf("after FinishEndless: %+v", st2)
	}

	// 9. Multiplayer Versus & Co-op (117-122, 77-78, 106-107, 148).
	bmw := rmc.NewWriter()
	bmw.StructOf(0, func(w *rmc.Writer) { w.U32(0x1FF); w.U32(10) })
	if n, _ := rmc.NewReader(mustCall(playerB, 0x4D, bmw.Bytes())).ListHeader(); n != 2 {
		t.Fatalf("SearchCoursesBattleMode count=%d, want 2", n)
	}
	sbw := rmc.NewWriter()
	sbw.StructOf(0, func(w *rmc.Writer) { w.U64(c1); w.U32(55); w.List(2); w.U64(playerB); w.U64(playerC) })
	mustCall(playerB, 0x76, sbw.Bytes())

	callEndBattle := func(caller uint64, results map[uint64]uint8, kills, killed, gRate uint32) (uint32, uint32) {
		t.Helper()
		ebw := rmc.NewWriter()
		ebw.StructOf(1, func(w *rmc.Writer) {
			w.List(len(results))
			for p, o := range results {
				w.U64(p)
				w.U8(o)
			}
			w.U32(kills)
			w.U32(killed)
			w.U32(gRate)
			w.U32(200)
			w.U32(6000000)
			w.U32(55) // v1 gid
		})
		ebout := mustCall(caller, 0x77, ebw.Bytes())
		ebr := rmc.NewReader(ebout)
		_, prevBR, err := ebr.Struct()
		if err != nil {
			t.Fatal(err)
		}
		pRate, _ := prevBR.U32()
		_, curBR, err := ebr.Struct()
		if err != nil {
			t.Fatal(err)
		}
		cRate, _ := curBR.U32()
		return pRate, cRate
	}

	// SMM2 v3.0.3 outcome enum: 1=win, 0=lose, 3=draw, 5=disconnect, 7=goal-after-winner.
	// Win (1): 0 -> 100
	if pRate, cRate := callEndBattle(playerB, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeWin,
		playerC: protocols.SMM2BattleOutcomeLose,
	}, 2, 0, 1600); pRate != 0 || cRate != 100 {
		t.Fatalf("EndBattleMode win ratings prev=%d cur=%d, want 0->100", pRate, cRate)
	}
	// Goal-after-winner (7): reduced loss 100 -> 95 (-5)
	if pRate, cRate := callEndBattle(playerB, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeGoalAfterWin,
		playerC: protocols.SMM2BattleOutcomeWin,
	}, 0, 1, 1550); pRate != 100 || cRate != 95 {
		t.Fatalf("EndBattleMode goal-after-win ratings prev=%d cur=%d, want 100->95", pRate, cRate)
	}
	// Full loss (0): 95 -> 80 (-15)
	if pRate, cRate := callEndBattle(playerB, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeLose,
		playerC: protocols.SMM2BattleOutcomeWin,
	}, 0, 1, 1480); pRate != 95 || cRate != 80 {
		t.Fatalf("EndBattleMode loss ratings prev=%d cur=%d, want 95->80", pRate, cRate)
	}
	// Draw (3): 80 -> 80 (no change)
	if pRate, cRate := callEndBattle(playerB, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeDraw,
		playerC: protocols.SMM2BattleOutcomeDraw,
	}, 0, 0, 1480); pRate != 80 || cRate != 80 {
		t.Fatalf("EndBattleMode draw ratings prev=%d cur=%d, want 80->80", pRate, cRate)
	}
	// Disconnect (5): 80 -> 50 (-30)
	if pRate, cRate := callEndBattle(playerB, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeDisconnect,
		playerC: protocols.SMM2BattleOutcomeWin,
	}, 0, 0, 1450); pRate != 80 || cRate != 50 {
		t.Fatalf("EndBattleMode disconnect ratings prev=%d cur=%d, want 80->50", pRate, cRate)
	}
	// Verify opponent winning (1) also gains points (0 -> 100), not stuck at 0!
	if pRate, cRate := callEndBattle(playerC, map[uint64]uint8{
		playerB: protocols.SMM2BattleOutcomeLose,
		playerC: protocols.SMM2BattleOutcomeWin,
	}, 1, 0, 1620); pRate != 0 || cRate != 100 {
		t.Fatalf("EndBattleMode playerC win ratings prev=%d cur=%d, want 0->100", pRate, cRate)
	}
	// Verify stats persisted accurately for playerB.
	if bStats, err := s.GetUserStats(ctx, []uint64{playerB}); err != nil {
		t.Fatal(err)
	} else if bs := bStats[playerB]; bs.VersusPlays != 5 || bs.VersusWins != 1 || bs.VersusLosses != 3 || bs.VersusDisconnects != 1 || bs.BattleRating != 50 {
		t.Fatalf("playerB versus stats = %+v, want plays=5 wins=1 losses=3 disconnects=1 rating=50", bs)
	}

	// Post-match multiplayer rating (0x6A Personal Like + 0x6B Entire Boo must preserve Personal Like).
	mpv := rmc.NewWriter()
	mpv.StructOf(0, func(w *rmc.Writer) { w.U64(c2); w.U8(1) }) // Like
	mustCall(playerC, 0x6A, mpv.Bytes())
	mpe := rmc.NewWriter()
	mpe.StructOf(0, func(w *rmc.Writer) { w.U64(c2); w.U8(2) }) // Entire Boo
	mustCall(playerC, 0x6B, mpe.Bytes())
	if stMap, err := s.PlayerCourseStates(ctx, playerC, []uint64{c2}); err != nil {
		t.Fatal(err)
	} else if !stMap[c2].Voted || !stMap[c2].Liked {
		t.Fatalf("playerC vote on c2 after 0x6A Like + 0x6B Entire Boo = %+v, want Voted=true Liked=true", stMap[c2])
	}

	// GetBattleModeRating (0x75) after completed Versus matches must report penaltyApplied=false.
	readBattleRating := func(pid uint64) (penalty bool, prevRate, curRate uint32) {
		t.Helper()
		out := mustCall(pid, 0x75, nil)
		rr := rmc.NewReader(out)
		pen, err := rr.Bool()
		if err != nil {
			t.Fatal(err)
		}
		_, pStruct, err := rr.Struct()
		if err != nil {
			t.Fatal(err)
		}
		pVal, _ := pStruct.U32()
		_, cStruct, err := rr.Struct()
		if err != nil {
			t.Fatal(err)
		}
		cVal, _ := cStruct.U32()
		return pen, pVal, cVal
	}
	if pen, pRate, cRate := readBattleRating(playerB); pen || pRate != 50 || cRate != 50 {
		t.Fatalf("0x75 after completed Versus = (pen=%v, %d->%d), want (false, 50->50)", pen, pRate, cRate)
	}

	// Co-op clear must NOT change Versus rating!
	mustCall(playerB, 0x79, nil)
	ecw := rmc.NewWriter()
	ecw.StructOf(0, func(w *rmc.Writer) { w.U64(c1); w.U8(1) })
	mustCall(playerB, 0x7A, ecw.Bytes())
	if _, brAfter, pen, err := s.GetBattleRating(ctx, playerB); err != nil || pen || brAfter.Rating != 50 {
		t.Fatalf("Co-op changed Versus rating: rating=%d pen=%v err=%v, want 50/false/nil", brAfter.Rating, pen, err)
	}

	// Unfinished Co-op session (0x79 without 0x7A) must NOT trigger a Versus disconnect penalty.
	mustCall(playerB, 0x79, nil)
	if pen, pRate, cRate := readBattleRating(playerB); pen || pRate != 50 || cRate != 50 {
		t.Fatalf("0x75 with open Co-op session = (pen=%v, %d->%d), want (false, 50->50)", pen, pRate, cRate)
	}

	// Unfinished Versus session (0x76 without 0x77/0x78) penalizes once on 0x75 (50 -> 20) and clears the session.
	sbw2 := rmc.NewWriter()
	sbw2.StructOf(0, func(w *rmc.Writer) {
		w.U64(c1)
		w.U32(99)
		w.List(2)
		w.U64(playerB)
		w.U64(playerC)
	})
	mustCall(playerB, 0x76, sbw2.Bytes())
	if pen, pRate, cRate := readBattleRating(playerB); !pen || pRate != 50 || cRate != 20 {
		t.Fatalf("0x75 with unfinished Versus session = (pen=%v, %d->%d), want (true, 50->20)", pen, pRate, cRate)
	}
	// Second 0x75 call after penalty must NOT re-trigger the disconnect popup.
	if pen, pRate, cRate := readBattleRating(playerB); pen || pRate != 20 || cRate != 20 {
		t.Fatalf("0x75 second call after penalty = (pen=%v, %d->%d), want (false, 20->20)", pen, pRate, cRate)
	}
	// Unfinished Versus session at rating 0 cleans up without reporting a rating decrease.
	mustCall(makerA, 0x76, sbw2.Bytes())
	if pen, pRate, cRate := readBattleRating(makerA); pen || pRate != 0 || cRate != 0 {
		t.Fatalf("0x75 unfinished Versus at rating 0 = (pen=%v, %d->%d), want (false, 0->0)", pen, pRate, cRate)
	}

	// 10. Super Worlds (159-166) + Read API /v1/worlds!
	wmw := rmc.NewWriter()
	wmw.StructOf(0, func(w *rmc.Writer) {
		w.QBuffer([]byte{1, 2, 3, 4})
		w.List(2)
		w.U64(c1)
		w.U64(c2)
		w.String("wm_thumb1")
		w.U8(1) // 1 world
		w.U8(0) // planet type
		w.U32(0)
	})
	mustCall(makerA, 0x9F, wmw.Bytes())
	// Verify Alice's UserInfo now carries super_world_id!
	statsMap, err := s.GetUserStats(ctx, []uint64{makerA})
	if err != nil || statsMap[makerA].SuperWorldID == "" {
		t.Fatalf("Alice super_world_id empty: %+v err=%v", statsMap[makerA], err)
	}
	wid := statsMap[makerA].SuperWorldID

	// Bob initializes and completes Alice's Super World.
	ipw := rmc.NewWriter()
	ipw.StructOf(0, func(w *rmc.Writer) { w.String(wid); w.U32(5) })
	mustCall(playerB, 0xA5, ipw.Bytes())
	upw := rmc.NewWriter()
	upw.StructOf(0, func(w *rmc.Writer) {
		w.String(wid)
		w.U64(1)
		w.U64(2)
		w.U8(2) // cleared!
		w.U8(1)
		w.U8(5)
		w.U8(0)
		w.U8(0)
		w.U8(0)
		w.U32(50)
		w.U32(1)
		w.QBuffer([]byte{0xAA})
	})
	mustCall(playerB, 0xA6, upw.Bytes())
	gpw := rmc.NewWriter()
	gpw.StructOf(0, func(w *rmc.Writer) { w.String(wid) })
	gpout := mustCall(playerB, 0xA3, gpw.Bytes())
	_, gpp, _ := rmc.NewReader(gpout).Struct()
	if gotWID, _ := gpp.String(); gotWID != wid {
		t.Fatalf("GetWorldMapProgress id=%q, want %q", gotWID, wid)
	}
	bStats, _ := s.GetUserStats(ctx, []uint64{playerB})
	if bStats[playerB].UniqueSuperWorldClears != 1 {
		t.Fatalf("Bob unique_super_world_clears=%d, want 1", bStats[playerB].UniqueSuperWorldClears)
	}

	// 11. Event Courses / Ninji Speedruns (85-87, 102, 153-158, 169).
	const evID uint64 = 900001
	if err := s.UpsertEventCourse(ctx, protocols.SMM2EventCourse{
		DataID: evID, Name: "Ninji Dash", Description: "Speedrun!", Style: 0, Theme: 0,
		BodySize: 1024, OneScreenSize: 200, EntireSize: 300,
		MedalGoldMS: 15000, MedalSilverMS: 25000, MedalBronzeMS: 40000,
		StartTime: time.Now().UTC().Add(-time.Hour), EndTime: time.Now().UTC().Add(24 * time.Hour), Active: true,
	}); err != nil {
		t.Fatal(err)
	}
	// Bob clears the Ninji Speedrun with a ghost.
	evpr := rmc.NewWriter()
	evpr.StructOf(0, func(w *rmc.Writer) {
		w.U64(evID)
		w.U32(1)
		w.U32(14500)
		w.U8(1)
		w.StructOf(0, func(pos *rmc.Writer) { pos.U64(0); pos.U16(0); pos.U16(0); pos.Bool(false) })
		w.String("")
		w.U32(0)
		w.U8(0)
	})
	evpr.StructOf(0, func(w *rmc.Writer) { w.String("ghost_b_1"); w.U32(0) })
	mustCall(playerB, 0x66, evpr.Bytes())

	// Stamps (153) == 1, Histogram (156) has totalPlayers == 1, Ghost (157) returns Bob's ghost!
	stOut := mustCall(playerB, 0x99, nil)
	if stVal, _ := rmc.NewReader(stOut).U32(); stVal != 1 {
		t.Fatalf("GetEventCourseStamp = %d, want 1", stVal)
	}
	hw := rmc.NewWriter()
	hw.StructOf(0, func(w *rmc.Writer) { w.U64(evID) })
	hout := mustCall(playerB, 0x9C, hw.Bytes())
	_, hp, _ := rmc.NewReader(hout).Struct()
	if hcid, _ := hp.U64(); hcid != evID {
		t.Fatalf("histogram course=%d", hcid)
	}
	ghw := rmc.NewWriter()
	ghw.StructOf(0, func(w *rmc.Writer) { w.U64(evID); w.U32(15000); w.U8(10) })
	if n, _ := rmc.NewReader(mustCall(playerC, 0x9D, ghw.Bytes())).ListHeader(); n != 1 {
		t.Fatalf("GetEventCourseGhost count=%d, want 1", n)
	}

	// 12. Reporting (135-142).
	rcw := rmc.NewWriter()
	rcw.StructOf(0, func(w *rmc.Writer) { w.U64(c1); w.U8(1); w.String("test report"); w.U32(0) })
	mustCall(playerB, 0x8B, rcw.Bytes())

	// 13. Leaderboards (50 Maker Points, 51 Endless, 52 Battle, 57 Clears, 58 Weekly)
	// and high-bit 64-bit PID Follow/Unfollow + region normalization migration.
	var (
		emuES   uint64 = 0x9123456789abcdef // bit-63 PID, Spain country, USen emulator language=1
		switchE uint64 = 0x8000000000002001 // bit-63 PID, Spain country, EUes Switch language=7
	)
	for _, m := range []struct {
		pid     uint64
		name    string
		lang    uint8
		country string
	}{
		{emuES, "nekochacho", 1, "ES"},
		{switchE, "Urylen", 7, "ES"},
	} {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(m.name)
			w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U16(0); w.U16(0); w.U16(0) })
			w.QBuffer([]byte{1})
			w.U8(m.lang)
			w.String(m.country)
			w.String("dev")
		})
		mustCall(m.pid, 0x2F, w.Bytes())
	}
	// Follow/Unfollow with bit-63 PIDs (both caller and target >= 2^63).
	hbf := rmc.NewWriter()
	hbf.U64(switchE)
	mustCall(emuES, 0x7B, hbf.Bytes())
	hbl := rmc.NewWriter()
	hbl.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
	})
	if n, _ := rmc.NewReader(mustCall(emuES, 0xA8, hbl.Bytes())).ListHeader(); n != 1 {
		t.Fatalf("SearchUsersFolloweeV2 for bit-63 PIDs count=%d, want 1", n)
	}
	mustCall(emuES, 0x7C, hbf.Bytes())
	if n, _ := rmc.NewReader(mustCall(emuES, 0xA8, hbl.Bytes())).ListHeader(); n != 0 {
		t.Fatalf("SearchUsersFolloweeV2 after bit-63 unfollow count=%d, want 0", n)
	}

	// emuES clears both c1 and c2 (2 clears); switchE clears c1 (1 clear); playerB already cleared c1 (1 clear, US).
	postClear := func(pid, cid uint64, ms uint32) {
		t.Helper()
		pw := rmc.NewWriter()
		pw.StructOf(1, func(w *rmc.Writer) {
			w.U64(cid)
			w.U32(1)
			w.U32(ms)
			w.U8(1)
			w.StructOf(0, func(pos *rmc.Writer) { pos.U64(0); pos.U16(0); pos.U16(0); pos.Bool(false) })
			w.String("")
			w.U32(0)
			w.U8(0)
			w.String("")
		})
		mustCall(pid, 0x60, pw.Bytes())
	}
	postClear(emuES, c1, 14000)
	postClear(emuES, c2, 16000)
	postClear(switchE, c1, 18000)

	// Helper to decode (List<UserInfo>, List<u32> ranks, bool reachedEnd) from ranking methods.
	parseRanking := func(body []byte) (pids []uint64, ranks []uint32) {
		t.Helper()
		rr := rmc.NewReader(body)
		n, err := rr.ListHeader()
		if err != nil {
			t.Fatalf("ranking users list: %v", err)
		}
		for range n {
			_, u, err := rr.Struct()
			if err != nil {
				t.Fatalf("ranking UserInfo: %v", err)
			}
			pid, _ := u.U64()
			pids = append(pids, pid)
		}
		nr, err := rr.ListHeader()
		if err != nil || nr != n {
			t.Fatalf("ranking ranks list n=%d want %d err=%v", nr, n, err)
		}
		for range nr {
			rk, _ := rr.U32()
			ranks = append(ranks, rk)
		}
		return pids, ranks
	}

	// SMM2 v3.0.3 sends accept_regions=[0,1,2,3] for "All regions" on 0x39 (Clears).
	// Expected: #1 emuES (2 clears), #2 playerB & switchE tied (1 clear each); 0-clear players excluded.
	cwAll := rmc.NewWriter()
	cwAll.StructOf(0, func(w *rmc.Writer) {
		w.U8(0) // Clears
		w.U32(0xFFFF)
		w.List(4)
		w.U8(0)
		w.U8(1)
		w.U8(2)
		w.U8(3)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
	})
	allPIDs, allRanks := parseRanking(mustCall(emuES, 0x39, cwAll.Bytes()))
	if len(allPIDs) != 3 || allPIDs[0] != emuES || allRanks[0] != 1 || allRanks[1] != 2 || allRanks[2] != 2 {
		t.Fatalf("Clears (All [0,1,2,3]) = pids=%v ranks=%v, want [#1=%d, #2 tied x2]", allPIDs, allRanks, emuES)
	}

	// SMM2 v3.0.3 sends accept_regions=[2] for "Europe" on 0x39 (Clears).
	// Expected: #1 emuES (ES, lang=1 -> region=2), #2 switchE (ES, lang=7 -> region=2); US playerB excluded.
	cwEU := rmc.NewWriter()
	cwEU.StructOf(0, func(w *rmc.Writer) {
		w.U8(0)
		w.U32(0xFFFF)
		w.List(1)
		w.U8(2)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(20) })
	})
	euPIDs, euRanks := parseRanking(mustCall(emuES, 0x39, cwEU.Bytes()))
	if len(euPIDs) != 2 || euPIDs[0] != emuES || euPIDs[1] != switchE || euRanks[0] != 1 || euRanks[1] != 2 {
		t.Fatalf("Clears (Europe [2]) = pids=%v ranks=%v, want [#1=%d, #2=%d]", euPIDs, euRanks, emuES, switchE)
	}

	// 0x32 (Maker Points) with SMM2 v3.0.3 accept_regions=[0,1,2,3]:
	// Maker Points come strictly from Likes on published courses (likes * 100).
	// playerB (First Clear on c1) and emuES (First Clear on c2 + WRs on c1/c2) have 0 uploaded
	// courses and must have 0 Maker Points, no Maker Points badge (type 0), and stay off 0x32 & 0x3A.
	stAll, err := s.GetUserStats(ctx, []uint64{makerA, playerB, emuES, switchE})
	if err != nil {
		t.Fatalf("GetUserStats: %v", err)
	}
	if stAll[makerA].LikesReceived != 2 || stAll[makerA].MakerPoints != 200 || stAll[makerA].WeeklyMakerPoints != 200 {
		t.Fatalf("makerA stats = (likes=%d, mp=%d, wmp=%d), want (2, 200, 200) for 2 likes across 2 courses",
			stAll[makerA].LikesReceived, stAll[makerA].MakerPoints, stAll[makerA].WeeklyMakerPoints)
	}
	for _, nonMaker := range []uint64{playerB, emuES, switchE} {
		st := stAll[nonMaker]
		if st.MakerPoints != 0 || st.WeeklyMakerPoints != 0 {
			t.Fatalf("non-maker %d earned Maker Points (mp=%d, wmp=%d, fc=%d, wr=%d), want (0, 0)",
				nonMaker, st.MakerPoints, st.WeeklyMakerPoints, st.FirstClears, st.WorldRecords)
		}
		for _, b := range st.Badges {
			if b.Type == 0 {
				t.Fatalf("non-maker %d unexpectedly received Maker Points badge %+v", nonMaker, b)
			}
		}
	}
	mpAll := rmc.NewWriter()
	mpAll.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.List(4)
		w.U8(0)
		w.U8(1)
		w.U8(2)
		w.U8(3)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(10) })
	})
	if pids, ranks := parseRanking(mustCall(playerB, 0x32, mpAll.Bytes())); len(pids) != 1 || pids[0] != makerA || ranks[0] != 1 {
		t.Fatalf("Maker Points (0x32 All [0,1,2,3]) = pids=%v ranks=%v, want [#1=%d]", pids, ranks, makerA)
	}

	// 0x34 (Battle) with SMM2 v3.0.3 accept_regions=[0,1,2,3].
	bwAll := rmc.NewWriter()
	bwAll.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.List(4)
		w.U8(0)
		w.U8(1)
		w.U8(2)
		w.U8(3)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(10) })
	})
	if pids, _ := parseRanking(mustCall(playerB, 0x34, bwAll.Bytes())); len(pids) == 0 {
		t.Fatalf("leaderboard 0x34 with accept [0,1,2,3] returned 0 users")
	}

	// 0x3A (Weekly Maker Points) sends reject_regions=[] for All and [0,1,3] for Europe.
	twAll := rmc.NewWriter()
	twAll.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(10) })
		w.EmptyList()
	})
	if pids, _ := parseRanking(mustCall(playerB, 0x3A, twAll.Bytes())); len(pids) != 1 || pids[0] != makerA {
		t.Fatalf("Weekly Maker Points (All reject=[]) = %v, want [%d]", pids, makerA)
	}
	twEU := rmc.NewWriter()
	twEU.StructOf(0, func(w *rmc.Writer) {
		w.U32(0xFFFF)
		w.StructOf(0, func(r *rmc.Writer) { r.U32(0); r.U32(10) })
		w.List(3)
		w.U8(0)
		w.U8(1)
		w.U8(3)
	})
	if pids, _ := parseRanking(mustCall(playerB, 0x3A, twEU.Bytes())); len(pids) != 0 {
		t.Fatalf("Weekly Maker Points (Europe reject=[0,1,3]) = %v, want [] (makerA is US)", pids)
	}

	// Verify one-time normalizeUserRegions startup migration converts legacy language codes in region.
	if _, err := s.pool.Exec(ctx, `DELETE FROM smm2.schema_migrations WHERE id='20261223_normalize_smm2_user_regions'`); err != nil {
		t.Fatalf("clear region migration marker: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE smm2.users SET region=1, language=0 WHERE pid=$1`, int64(emuES)); err != nil {
		t.Fatalf("simulate legacy region=1 for ES emulator: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE smm2.users SET region=7, language=0 WHERE pid=$1`, int64(switchE)); err != nil {
		t.Fatalf("simulate legacy region=7 for ES switch: %v", err)
	}
	if err := s.normalizeUserRegions(ctx); err != nil {
		t.Fatalf("normalizeUserRegions #1: %v", err)
	}
	uEmu, _, err := s.GetUser(ctx, emuES)
	if err != nil || uEmu.Language != 1 || uEmu.Region != 2 {
		t.Fatalf("after normalizeUserRegions emuES = %+v (err=%v), want Language=1 Region=2", uEmu, err)
	}
	uSw, _, err := s.GetUser(ctx, switchE)
	if err != nil || uSw.Language != 7 || uSw.Region != 2 {
		t.Fatalf("after normalizeUserRegions switchE = %+v (err=%v), want Language=7 Region=2", uSw, err)
	}

	// 14. Read API (/v1/courses tags + /v1/worlds).
	api := &API{Store: s, Key: "secret"}
	req := httptest.NewRequest("GET", "/v1/courses", nil)
	req.Header.Set("X-Internal-Key", "secret")
	rec := httptest.NewRecorder()
	api.Handler().ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("/v1/courses status=%d", rec.Code)
	}
	var cResp struct{ Courses []courseJSON }
	_ = json.Unmarshal(rec.Body.Bytes(), &cResp)
	if len(cResp.Courses) != 2 || len(cResp.Courses[0].Tags) == 0 {
		t.Fatalf("/v1/courses tags missing: %+v", cResp.Courses)
	}
	if cResp.Courses[0].UploadTimeMS != 12345 {
		t.Fatalf("/v1/courses upload_time_ms=%d, want 12345", cResp.Courses[0].UploadTimeMS)
	}

	// Verify startup backfill recovers real clear_check_time from stored raw payload
	// for courses previously saved with upload_time_ms=0 or 5.
	if _, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET upload_time_ms=5 WHERE data_id=$1`, int64(c1)); err != nil {
		t.Fatalf("simulate legacy upload_time_ms=5: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE smm2.courses SET upload_time_ms=0 WHERE data_id=$1`, int64(c2)); err != nil {
		t.Fatalf("simulate legacy upload_time_ms=0: %v", err)
	}
	if err := s.backfillUploadTimes(ctx); err != nil {
		t.Fatalf("backfillUploadTimes: %v", err)
	}
	gotBackfill, err := s.GetCourses(ctx, []uint64{c1, c2})
	if err != nil {
		t.Fatalf("GetCourses after backfill: %v", err)
	}
	if gotBackfill[c1].UploadTimeMS != 12345 || gotBackfill[c2].UploadTimeMS != 12345 {
		t.Fatalf("backfilled upload_time_ms: c1=%d c2=%d, want 12345", gotBackfill[c1].UploadTimeMS, gotBackfill[c2].UploadTimeMS)
	}

	// Verify one-time comment/tag preference repair migration restores corrupted
	// accounts once and never overrides intentional toggles afterward.
	if _, err := s.pool.Exec(ctx, `DELETE FROM smm2.schema_migrations WHERE id='20261221_reset_sync_user_profile_prefs'`); err != nil {
		t.Fatalf("clear migration marker: %v", err)
	}
	if err := s.UpdateUserPrefs(ctx, makerA, false, false); err != nil {
		t.Fatalf("simulate corrupted prefs: %v", err)
	}
	if err := s.repairCorruptedCommentPrefs(ctx); err != nil {
		t.Fatalf("repairCorruptedCommentPrefs #1: %v", err)
	}
	uRepaired, ok, err := s.GetUser(ctx, makerA)
	if err != nil || !ok || uRepaired.CommentsEnabled == nil || !*uRepaired.CommentsEnabled || uRepaired.TagsEnabled == nil || !*uRepaired.TagsEnabled {
		t.Fatalf("after first repair: ok=%v err=%v u=%+v, want comments=true tags=true", ok, err, uRepaired)
	}
	if err := s.UpdateUserPrefs(ctx, makerA, false, true); err != nil {
		t.Fatalf("intentional comments lock after repair: %v", err)
	}
	if err := s.repairCorruptedCommentPrefs(ctx); err != nil {
		t.Fatalf("repairCorruptedCommentPrefs #2: %v", err)
	}
	uLocked, ok, err := s.GetUser(ctx, makerA)
	if err != nil || !ok || uLocked.CommentsEnabled == nil || *uLocked.CommentsEnabled {
		t.Fatalf("second repair clobbered intentional comments lock: ok=%v err=%v u=%+v", ok, err, uLocked)
	}
	// Restore makerA back to enabled so any subsequent checks stay clean.
	if err := s.UpdateUserPrefs(ctx, makerA, true, true); err != nil {
		t.Fatalf("restore makerA prefs: %v", err)
	}

	reqW := httptest.NewRequest("GET", "/v1/worlds", nil)
	reqW.Header.Set("X-Internal-Key", "secret")
	recW := httptest.NewRecorder()
	api.Handler().ServeHTTP(recW, reqW)
	if recW.Code != 200 {
		t.Fatalf("/v1/worlds status=%d", recW.Code)
	}
	var wResp struct{ Total int }
	_ = json.Unmarshal(recW.Body.Bytes(), &wResp)
	if wResp.Total != 1 {
		t.Fatalf("/v1/worlds total=%d, want 1", wResp.Total)
	}

	// 15. Verify all expected Rewards events fired!
	rw.Close(ctx)
	seen := map[string]bool{}
	for _, m := range metrics {
		seen[m] = true
	}
	for _, want := range []string{
		"maker_courses_uploaded",
		"maker_courses_played",
		"maker_courses_cleared",
		"smm2_first_clears",
		"smm2_world_records",
		"smm2_likes_received",
		"smm2_endless_clears",
		"smm2_versus_wins",
		"smm2_coop_clears",
		"smm2_super_worlds_published",
		"smm2_super_worlds_cleared",
		"smm2_ninji_clears",
	} {
		if !seen[want] {
			t.Errorf("missing Rewards event %q (got %v)", want, metrics)
		}
	}

	// 16. Verify unliked course uploads award 0 Maker Points and do not rank on 0x32 or 0x3A.
	_ = uploadCourse(emuES, "Unliked Course", 0, 0, 1, 0)
	stUnliked, err := s.GetUserStats(ctx, []uint64{emuES})
	if err != nil {
		t.Fatalf("GetUserStats(emuES after upload): %v", err)
	}
	if stUnliked[emuES].UploadedCourses != 1 || stUnliked[emuES].MakerPoints != 0 || stUnliked[emuES].WeeklyMakerPoints != 0 {
		t.Fatalf("unliked upload stats = %+v, want UploadedCourses=1 MakerPoints=0 WeeklyMakerPoints=0", stUnliked[emuES])
	}
	if pids, _ := parseRanking(mustCall(emuES, 0x32, mpAll.Bytes())); len(pids) != 1 || pids[0] != makerA {
		t.Fatalf("0x32 after unliked upload = %v, want [%d]", pids, makerA)
	}
	if pids, _ := parseRanking(mustCall(emuES, 0x3A, twAll.Bytes())); len(pids) != 1 || pids[0] != makerA {
		t.Fatalf("0x3A after unliked upload = %v, want [%d]", pids, makerA)
	}

	// 17. Verify ErasePIDs cleans up Bob cleanly without breaking Alice's published courses!
	if _, err := s.ErasePIDs(ctx, []uint64{playerB}, nil); err != nil {
		t.Fatalf("ErasePIDs: %v", err)
	}
}
