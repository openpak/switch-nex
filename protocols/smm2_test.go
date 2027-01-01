package protocols

import (
	"encoding/binary"
	"encoding/hex"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func smm2Env() *Env {
	e := testEnv()
	e.DataStore = DSSMM2
	return e
}

// getUsersBody is the console's GetUsers request (2026-10-10): a GetUsersParam
// structure, not a bare list, around one PID and result option 0xE284.
func getUsersBody(pid uint64) []byte {
	b, _ := hex.DecodeString("0010000000" + "01000000")
	b = binary.LittleEndian.AppendUint64(b, pid)
	return binary.LittleEndian.AppendUint32(b, 0xE284)
}

func registerUserBody(name string) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(name)
		w.StructOf(0, func(w *rmc.Writer) { w.U16(1); w.U16(2); w.U16(3); w.U16(4) })
		w.QBuffer([]byte{0xAA, 0xBB, 0xCC})
		w.U8(1)
		w.String("GB")
		w.String("device")
	})
	return w.Bytes()
}

// TestSMM2GetUsersReadsTheConsolesRequest: the framed request used to fail its
// parse (InvalidArgument, "Couldn't retrieve uploaded courses"). An
// unregistered player is zero users and one NotFound, with the error bit set
// as a List<Result> carries it.
func TestSMM2GetUsersReadsTheConsolesRequest(t *testing.T) {
	env := smm2Env()
	_, body, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x30, getUsersBody(77))))
	if errCode != 0 {
		t.Fatalf("GetUsers: %#x", errCode)
	}
	if hex.EncodeToString(body) != "00000000"+"01000000"+"04006980" {
		t.Fatalf("GetUsers for a new player = %x", body)
	}
}

// TestSMM2RegisterThenGetUsers: the Mii picker registers, then asks again, and
// that answer must carry the profile, as a UserInfo the client reads to the end.
func TestSMM2RegisterThenGetUsers(t *testing.T) {
	env := smm2Env()
	if _, _, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x2F, registerUserBody("Maker")))); errCode != 0 {
		t.Fatalf("RegisterUser: %#x", errCode)
	}
	_, body, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x30, getUsersBody(77))))
	if errCode != 0 {
		t.Fatalf("GetUsers: %#x", errCode)
	}
	r := rmc.NewReader(body)
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("users: %d", n)
	}
	readUserInfo(t, r, 77, "Maker")
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("results: %d", n)
	}
	if code, _ := r.U32(); code != 0x00010001 {
		t.Fatalf("result %#x", code)
	}
	if r.Remaining() != 0 {
		t.Fatalf("%d bytes left over", r.Remaining())
	}

	// An empty PID list asks for the caller's own profile.
	empty, _ := hex.DecodeString("0008000000" + "00000000" + "84e20000")
	_, body, _ = decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x30, empty)))
	if n, _ := rmc.NewReader(body).ListHeader(); n != 1 {
		t.Fatal("an empty list did not return the caller's profile")
	}

	// SyncUserProfile answers the stored profile back.
	sync := rmc.NewWriter()
	sync.StructOf(0, func(w *rmc.Writer) {
		w.String("Maker2")
		w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U16(0); w.U16(0); w.U16(0) })
		w.QBuffer(nil)
		w.U8(1)
		w.String("GB")
		w.Bool(true)
		w.Bool(true)
		w.String("guid")
		w.U32(0)
	})
	_, body, errCode = decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x31, sync.Bytes())))
	if errCode != 0 {
		t.Fatalf("SyncUserProfile: %#x", errCode)
	}
	_, res, err := rmc.NewReader(body).Struct()
	if err != nil {
		t.Fatal(err)
	}
	if pid, _ := res.U64(); pid != 77 {
		t.Fatalf("sync pid %d", pid)
	}
	if name, _ := res.String(); name != "Maker2" {
		t.Fatalf("sync name %q", name)
	}
	_, _, err = res.Struct() // clothes
	if err != nil {
		t.Fatal(err)
	}
	if _, err = res.QBuffer(); err != nil {
		t.Fatal(err)
	}
	if _, err = res.U8(); err != nil {
		t.Fatal(err)
	}
	if _, err = res.String(); err != nil {
		t.Fatal(err)
	}
	if _, err = res.U8(); err != nil {
		t.Fatal(err)
	}
	commOn, err := res.Bool()
	if err != nil || !commOn {
		t.Fatalf("SyncUserProfileResult comments_enabled = (%v, %v), want (true, nil)", commOn, err)
	}
	tagsOn, err := res.Bool()
	if err != nil || !tagsOn {
		t.Fatalf("SyncUserProfileResult tags_enabled = (%v, %v), want (true, nil)", tagsOn, err)
	}
	if res.Remaining() != 0 {
		t.Fatalf("SyncUserProfileResult has %d unread bytes", res.Remaining())
	}
}

// TestSMM2SyncUserProfilePrefsAndChangeMask verifies SMM2 v3.0.3 SyncUserProfile (0x31):
//   - login syncs without sync_flags bits 0x20/0x40 preserve server prefs and echo them
//     in SyncUserProfileResult so stale local saves self-heal;
//   - explicit toggles with sync_flags 0x20 (comments) and 0x40 (tags) update and echo back;
//   - v1 SyncUserProfileParam requests receive a v1 SyncUserProfileResult with the trailing bool.
func TestSMM2SyncUserProfilePrefsAndChangeMask(t *testing.T) {
	env := smm2Env()
	if _, _, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x2F, registerUserBody("Maker")))); errCode != 0 {
		t.Fatalf("RegisterUser: %#x", errCode)
	}

	callSync := func(ver uint8, commOn, tagsOn bool, flags uint32, v1Bool bool) (resVer uint8, gotComm, gotTags, gotV1 bool) {
		t.Helper()
		w := rmc.NewWriter()
		w.StructOf(ver, func(w *rmc.Writer) {
			w.String("Maker")
			w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U16(0); w.U16(0); w.U16(0) })
			w.QBuffer(nil)
			w.U8(1)
			w.String("US")
			w.Bool(commOn)
			w.Bool(tagsOn)
			w.String("00000000-0000-0000-0000-000000000000")
			w.U32(flags)
			if ver >= 1 {
				w.Bool(v1Bool)
			}
		})
		_, body, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x31, w.Bytes())))
		if errCode != 0 {
			t.Fatalf("SyncUserProfile(ver=%d flags=%#x): %#x", ver, flags, errCode)
		}
		rv, res, err := rmc.NewReader(body).Struct()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = res.U64()
		_, _ = res.String()
		_, _, _ = res.Struct()
		_, _ = res.QBuffer()
		_, _ = res.U8()
		_, _ = res.String()
		_, _ = res.U8()
		c, err := res.Bool()
		if err != nil {
			t.Fatal(err)
		}
		tg, err := res.Bool()
		if err != nil {
			t.Fatal(err)
		}
		var v1 bool
		if rv >= 1 {
			v1, err = res.Bool()
			if err != nil {
				t.Fatal(err)
			}
		}
		if res.Remaining() != 0 {
			t.Fatalf("SyncUserProfileResult(v%d) has %d unread bytes", rv, res.Remaining())
		}
		return rv, c, tg, v1
	}

	// 1. Stale local save sends false/false on login sync (flags=0x88, bits 0x20/0x40 unset):
	//    server must preserve true/true and return true/true in v1 SyncUserProfileResult.
	rv, c, tg, v1 := callSync(1, false, false, smm2SyncFlagRegion|smm2SyncFlagDevice, true)
	if rv != 1 || !c || !tg || !v1 {
		t.Fatalf("login sync got (v%d, comm=%v, tags=%v, v1=%v), want (v1, true, true, true)", rv, c, tg, v1)
	}

	// 2. Explicit comments lock (flags=0x20) disables comments while keeping tags enabled.
	rv, c, tg, _ = callSync(1, false, false, smm2SyncFlagComments, true)
	if rv != 1 || c || !tg {
		t.Fatalf("lock comments got (v%d, comm=%v, tags=%v), want (v1, false, true)", rv, c, tg)
	}

	// 3. Explicit tags lock (flags=0x40) disables tags while preserving locked comments.
	rv, c, tg, _ = callSync(1, true, false, smm2SyncFlagTags, false)
	if rv != 1 || c || tg {
		t.Fatalf("lock tags got (v%d, comm=%v, tags=%v), want (v1, false, false)", rv, c, tg)
	}

	// 4. Explicit comments unlock (flags=0x20) re-enables comments cleanly.
	rv, c, tg, _ = callSync(1, true, false, smm2SyncFlagComments, true)
	if rv != 1 || !c || tg {
		t.Fatalf("unlock comments got (v%d, comm=%v, tags=%v), want (v1, true, false)", rv, c, tg)
	}
}

// readUserInfo walks UserInfo v3 field by field (kinnay's datastore_smm2
// UserInfo.load) and insists the structure is consumed exactly.
func readUserInfo(t *testing.T, r *rmc.Reader, pid uint64, name string) {
	t.Helper()
	ver, u, err := r.Struct()
	if err != nil || ver != 3 {
		t.Fatalf("UserInfo header: v%d %v", ver, err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	got, err := u.U64()
	must(err)
	if got != pid {
		t.Fatalf("pid %d", got)
	}
	code, err := u.String()
	must(err)
	if len(code) != 9 {
		t.Fatalf("maker code %q", code)
	}
	n, err := u.String()
	must(err)
	if n != name {
		t.Fatalf("name %q", n)
	}
	_, _, err = u.Struct()
	must(err) // clothes
	_, err = u.QBuffer()
	must(err)
	_, err = u.String()
	must(err) // country
	_, err = u.U8()
	must(err)
	_, err = u.U64()
	must(err)
	for range 3 {
		_, err = u.Bool()
		must(err)
	}
	u8u32 := func() {
		t.Helper()
		c, err := u.ListHeader()
		must(err)
		for range c {
			_, err = u.U8()
			must(err)
			_, err = u.U32()
			must(err)
		}
	}
	for range 5 {
		u8u32() // play, maker, endless, multiplayer, unk7
	}
	badges, err := u.ListHeader()
	must(err)
	for range badges {
		_, _, err = u.Struct()
		must(err)
	}
	u8u32()
	u8u32()
	_, err = u.Bool()
	must(err)
	_, err = u.U64()
	must(err)
	_, err = u.Bool()
	must(err)
	_, _, err = u.Struct()
	must(err) // UnknownStruct3
	_, err = u.String()
	must(err)
	u8u32()
	_, err = u.Bool()
	must(err)
	if u.Remaining() != 0 {
		t.Fatalf("UserInfo has %d unread bytes", u.Remaining())
	}
}

// TestSMM2CourseWorldListsAreValidEmpties: the hub's lists answer empty
// envelopes, not NotImplemented.
func TestSMM2CourseWorldListsAreValidEmpties(t *testing.T) {
	env := smm2Env()
	for _, m := range []uint32{0x49, 0x4A, 0x47, 0x54, 0x6C, 0x75, 0x9A, 0x3B} {
		if _, _, errCode := decodeResponse(Dispatch(env, conn(1), request(ProtoDataStore, m, nil))); errCode != 0 {
			t.Errorf("method %#x: %#x", m, errCode)
		}
	}
	_, body, _ := decodeResponse(Dispatch(env, conn(1), request(ProtoDataStore, 0x49, nil)))
	if hex.EncodeToString(body) != "0000000001" {
		t.Fatalf("SearchCoursesLatest = %x, want an empty list and true", body)
	}
}

// The account's display name wins over the maker name the game sent, on read and when the game
// registers; a maker the process does not know keeps the name the game sent.
func TestSMM2PrefersTheAccountName(t *testing.T) {
	env := smm2Env()
	env.AccountName = func(pid uint64) string {
		if pid == 77 {
			return "FromAccount"
		}
		return ""
	}
	if _, _, errCode := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x2F, registerUserBody("GameSent")))); errCode != 0 {
		t.Fatalf("RegisterUser: %#x", errCode)
	}
	if u, ok := env.getSMM2User(77); !ok || u.Name != "FromAccount" {
		t.Fatalf("signed-in maker: %+v", u)
	}
	if _, _, errCode := decodeResponse(Dispatch(env, conn(78), request(ProtoDataStore, 0x2F, registerUserBody("GameSent")))); errCode != 0 {
		t.Fatalf("RegisterUser: %#x", errCode)
	}
	if u, ok := env.getSMM2User(78); !ok || u.Name != "GameSent" {
		t.Fatalf("unknown maker: %+v", u)
	}
}

func TestSMM2RegionFromProfileAndSync(t *testing.T) {
	cases := []struct {
		country string
		lang    uint8
		want    uint8
	}{
		{"JP", 0, 0},
		{"KR", 13, 0},
		{"US", 1, 1},
		{"MX", 3, 1},
		{"ES", 1, 2}, // emulator defaulting to en-US with Spain account country
		{"ES", 7, 2},
		{"GB", 5, 2},
		{"AU", 5, 3},
		{"NZ", 1, 3},
		{"", 0, 0},
		{"", 1, 1},
		{"", 3, 1},
		{"", 5, 2},
		{"", 7, 2},
		{"", 13, 0},
	}
	for _, tc := range cases {
		if got := SMM2RegionFromProfile(tc.country, tc.lang); got != tc.want {
			t.Errorf("SMM2RegionFromProfile(%q, %d) = %d, want %d", tc.country, tc.lang, got, tc.want)
		}
	}

	// Register with emulator language=1 (USen) and country="ES" -> Region must be 2 (Europe), Language=1.
	env := smm2Env()
	reg := rmc.NewWriter()
	reg.StructOf(0, func(w *rmc.Writer) {
		w.String("EmuES")
		w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U16(0); w.U16(0); w.U16(0) })
		w.QBuffer(nil)
		w.U8(1) // USen RegionLanguageType
		w.String("ES")
		w.String("dev")
	})
	if _, _, code := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x2F, reg.Bytes()))); code != 0 {
		t.Fatalf("RegisterUser: %#x", code)
	}
	u, ok := env.getSMM2User(77)
	if !ok || u.Language != 1 || u.Region != 2 {
		t.Fatalf("stored user = %+v (ok=%v), want Language=1 Region=2", u, ok)
	}

	// SyncUserProfileResult must echo Language=1 before country and Region=2 after country.
	sync := rmc.NewWriter()
	sync.StructOf(1, func(w *rmc.Writer) {
		w.String("EmuES")
		w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U16(0); w.U16(0); w.U16(0) })
		w.QBuffer(nil)
		w.U8(1)
		w.String("ES")
		w.Bool(true)
		w.Bool(true)
		w.String("dev")
		w.U32(0)
		w.Bool(true)
	})
	_, body, code := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x31, sync.Bytes())))
	if code != 0 {
		t.Fatalf("SyncUserProfile: %#x", code)
	}
	_, res, err := rmc.NewReader(body).Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = res.U64()
	_, _ = res.String()
	_, _, _ = res.Struct()
	_, _ = res.QBuffer()
	gotLang, _ := res.U8()
	gotCountry, _ := res.String()
	gotRegion, _ := res.U8()
	if gotLang != 1 || gotCountry != "ES" || gotRegion != 2 {
		t.Fatalf("SyncUserProfileResult = (lang=%d country=%q region=%d), want (1, ES, 2)", gotLang, gotCountry, gotRegion)
	}
}

func TestSMM2FollowUnfollowHighBitPID(t *testing.T) {
	env := smm2Env()
	const (
		caller uint64 = 0x8000000000000042
		target uint64 = 0xf123456789abcdef
	)
	env.putSMM2User(caller, &smm2User{Name: "Caller", Country: "ES", Region: 2})
	env.putSMM2User(target, &smm2User{Name: "Target", Country: "ES", Region: 2})

	encodePID := func(p uint64) []byte {
		w := rmc.NewWriter()
		w.U64(p)
		return w.Bytes()
	}

	if ok, _, code := decodeResponse(Dispatch(env, conn(caller), request(ProtoDataStore, 0x7B, encodePID(target)))); !ok || code != 0 {
		t.Fatalf("FollowUser(bit-63 target): ok=%v code=%#x, want success", ok, code)
	}
	if !env.smm2.follows[[2]uint64{caller, target}] {
		t.Fatal("follow edge not recorded for bit-63 PIDs")
	}
	if ok, _, code := decodeResponse(Dispatch(env, conn(caller), request(ProtoDataStore, 0x7C, encodePID(target)))); !ok || code != 0 {
		t.Fatalf("UnfollowUser(bit-63 target): ok=%v code=%#x, want success", ok, code)
	}
	if env.smm2.follows[[2]uint64{caller, target}] {
		t.Fatal("unfollow did not remove edge for bit-63 PIDs")
	}
	// Self-follow and zero target remain invalid.
	if ok, _, code := decodeResponse(Dispatch(env, conn(caller), request(ProtoDataStore, 0x7B, encodePID(caller)))); ok || code != rmc.ResultInvalidArgument {
		t.Fatalf("self-follow: ok=%v code=%#x, want InvalidArgument", ok, code)
	}
	if ok, _, code := decodeResponse(Dispatch(env, conn(caller), request(ProtoDataStore, 0x7B, encodePID(0)))); ok || code != rmc.ResultInvalidArgument {
		t.Fatalf("zero target follow: ok=%v code=%#x, want InvalidArgument", ok, code)
	}
}

func TestSMM2AcceptToRejectRegions(t *testing.T) {
	if got := smm2AcceptToRejectRegions(nil); len(got) != 0 {
		t.Fatalf("nil accept -> %v, want empty", got)
	}
	if got := smm2AcceptToRejectRegions([]uint8{0, 1, 2, 3}); len(got) != 0 {
		t.Fatalf("all accept [0,1,2,3] -> %v, want empty", got)
	}
	got := smm2AcceptToRejectRegions([]uint8{2})
	if len(got) != 3 || got[0] != 0 || got[1] != 1 || got[2] != 3 {
		t.Fatalf("europe accept [2] -> %v, want [0 1 3]", got)
	}
	got = smm2AcceptToRejectRegions([]uint8{0, 2})
	if len(got) != 2 || got[0] != 1 || got[1] != 3 {
		t.Fatalf("asia+europe accept [0,2] -> %v, want [1 3]", got)
	}
}

func TestSMM2EndlessStatusAndPlayInfoWireFormat(t *testing.T) {
	env, mem, _ := courseEnv()
	mem.courses[101] = &SMM2Course{DataID: 101, Owner: 1, Status: SMM2Complete, Style: 2, Theme: 8, BodySize: 10}
	mem.courses[102] = &SMM2Course{DataID: 102, Owner: 1, Status: SMM2Deleted, Style: 0, Theme: 0, BodySize: 10}

	var st SMM2EndlessStatus
	// d=0: started but 0 clears (not resumable yet)
	st.Runs[0] = SMM2EndlessRun{Difficulty: 0, State: 1, Lives: 5, Score: 0, ActiveCourse: 101}
	st.HighScores[0] = 12 // must NOT leak into Map 2 current run score
	// d=1: cleared 2 courses (including a course later deleted) and left (active_course=0, state=2)
	st.Runs[1] = SMM2EndlessRun{
		Difficulty: 1, State: 2, Lives: 7, Score: 2, Coins: 37, Points: 15000,
		PlayHistory: []SMM2EndlessPlayEntry{
			{CourseID: 101, Status: 0, CourseIndex: 1, Style: 2, Theme: 8},
			{CourseID: 102, Status: 0, CourseIndex: 2, Style: 3, Theme: 2},
		},
	}
	st.HighScores[1] = 20
	// d=2: legacy pre-migration active run (no PlayHistory, Score=1, PlayedCourses=[101])
	st.Runs[2] = SMM2EndlessRun{
		Difficulty: 2, State: 1, Lives: 14, Score: 1, Coins: 99, Points: 42000,
		PlayedCourses: []uint64{101},
	}
	// d=3: idle
	st.Runs[3] = SMM2EndlessRun{Difficulty: 3, State: 0, Lives: 30}

	// Verify GetEndlessModeStatus (0x6C) matches SMM2 v3.0.3 @ 0x5e7680 / 0x14ec2d0 / 0x1a26850.
	statusBytes := smm2StatusDurable(st)
	sVer, sOuter, err := rmc.NewReader(statusBytes).Struct()
	if err != nil || sVer != 0 {
		t.Fatalf("status outer v%d err=%v", sVer, err)
	}
	m1Len, err := sOuter.ListHeader()
	if err != nil || m1Len != 4 {
		t.Fatalf("status map1 len=%d err=%v, want 4", m1Len, err)
	}
	wantM1 := []struct {
		state, coins, activeLives, initLives uint8
		points                               uint32
	}{
		{0, 0, 0, 5, 0},
		{2, 37, 7, 5, 15000},
		{1, 99, 14, 15, 42000},
		{0, 0, 0, 30, 0},
	}
	for d, want := range wantM1 {
		key, _ := sOuter.U8()
		ev, entry, err := sOuter.Struct()
		if key != uint8(d) || err != nil || ev != 0 || entry.Remaining() != 24 {
			t.Fatalf("status map1[%d] key=%d v%d rem=%d err=%v", d, key, ev, entry.Remaining(), err)
		}
		modeState, _ := entry.U8()
		coins, _ := entry.U8()
		points, _ := entry.U32()
		_, _ = entry.U64() // started
		_, _ = entry.U64() // updated
		activeLives, _ := entry.U8()
		initLives, _ := entry.U8()
		if modeState != want.state || coins != want.coins || points != want.points ||
			activeLives != want.activeLives || initLives != want.initLives || entry.Remaining() != 0 {
			t.Fatalf("status map1[%d] = (state=%d coins=%d pts=%d actLives=%d initLives=%d) want %+v",
				d, modeState, coins, points, activeLives, initLives, want)
		}
	}
	m2Len, err := sOuter.ListHeader()
	if err != nil || m2Len != 2 {
		t.Fatalf("status map2 len=%d err=%v, want 2 (only resumable diffs 1 & 2)", m2Len, err)
	}
	wantM2 := []struct {
		diff, lives uint8
		score       uint32
	}{
		{1, 7, 2},
		{2, 14, 1},
	}
	for i, want := range wantM2 {
		key, _ := sOuter.U8()
		ev, rec, err := sOuter.Struct()
		if key != want.diff || err != nil || ev != 0 || rec.Remaining() != 5 {
			t.Fatalf("status map2[%d] key=%d v%d rem=%d err=%v", i, key, ev, rec.Remaining(), err)
		}
		lives, _ := rec.U8()
		score, _ := rec.U32()
		if lives != want.lives || score != want.score || rec.Remaining() != 0 {
			t.Fatalf("status map2[%d] = (lives=%d score=%d) want %+v", i, lives, score, want)
		}
	}
	if sOuter.Remaining() != 0 {
		t.Fatalf("status trailing bytes=%d", sOuter.Remaining())
	}

	// Verify GetEndlessModePlayInfo (0x73) returns PlayHistory for d=1 (even with ActiveCourse=0
	// and deleted course 102) and synthesized legacy trail for d=2.
	body, err := smm2EndlessPlayInfo(t.Context(), env, st)
	if err != nil {
		t.Fatalf("smm2EndlessPlayInfo: %v", err)
	}
	ver, outer, err := rmc.NewReader(body).Struct()
	if err != nil || ver != 0 {
		t.Fatalf("outer struct v%d err=%v", ver, err)
	}
	n, err := outer.ListHeader()
	if err != nil || n != 2 {
		t.Fatalf("map len=%d err=%v, want 2", n, err)
	}
	// Diff 1: 2 entries from PlayHistory
	if diff, err := outer.U8(); err != nil || diff != 1 {
		t.Fatalf("diff[0]=%d err=%v, want 1", diff, err)
	}
	if listLen, err := outer.ListHeader(); err != nil || listLen != 2 {
		t.Fatalf("diff 1 list len=%d err=%v, want 2", listLen, err)
	}
	for i, want := range st.Runs[1].PlayHistory {
		elVer, el, err := outer.Struct()
		if err != nil || elVer != 0 || el.Remaining() != 15 {
			t.Fatalf("diff 1 elem[%d] v%d rem=%d err=%v", i, elVer, el.Remaining(), err)
		}
		cid, _ := el.U64()
		status, _ := el.U8()
		idx, _ := el.U32()
		style, _ := el.U8()
		theme, _ := el.U8()
		if cid != want.CourseID || status != 0 || idx != want.CourseIndex || style != want.Style || theme != want.Theme || el.Remaining() != 0 {
			t.Fatalf("diff 1 elem[%d]=(%d,%d,%d,%d,%d) want %+v", i, cid, status, idx, style, theme, want)
		}
	}
	// Diff 2: 1 synthesized entry from PlayedCourses=[101]
	if diff, err := outer.U8(); err != nil || diff != 2 {
		t.Fatalf("diff[1]=%d err=%v, want 2", diff, err)
	}
	if listLen, err := outer.ListHeader(); err != nil || listLen != 1 {
		t.Fatalf("diff 2 list len=%d err=%v, want 1", listLen, err)
	}
	elVer, el, err := outer.Struct()
	if err != nil || elVer != 0 || el.Remaining() != 15 {
		t.Fatalf("diff 2 elem v%d rem=%d err=%v", elVer, el.Remaining(), err)
	}
	cid, _ := el.U64()
	status, _ := el.U8()
	idx, _ := el.U32()
	style, _ := el.U8()
	theme, _ := el.U8()
	if cid != 101 || status != 0 || idx != 1 || style != 2 || theme != 8 || el.Remaining() != 0 || outer.Remaining() != 0 {
		t.Fatalf("diff 2 elem=(%d,%d,%d,%d,%d) rem=(%d,%d)", cid, status, idx, style, theme, el.Remaining(), outer.Remaining())
	}
}

func TestSMM2MiiClothesCatalogWireOrder(t *testing.T) {
	env, _, _ := courseEnv()
	ok, body, code := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, 0x3F, nil)))
	if !ok || code != 0 {
		t.Fatalf("GetMiiClothes: ok=%v code=%#x", ok, code)
	}
	r := rmc.NewReader(body)
	n, err := r.ListHeader()
	if err != nil || n != 400 {
		t.Fatalf("GetMiiClothes count=%d err=%v, want 400", n, err)
	}
	for cat := uint16(0); cat < 4; cat++ {
		for num := uint16(0); num < 100; num++ {
			v, el, err := r.Struct()
			if err != nil || v != 0 {
				t.Fatalf("entry (%d,%d) struct: v%d err=%v", cat, num, v, err)
			}
			gotCat, _ := el.U16()
			gotNum, _ := el.U16()
			gotNew, _ := el.Bool()
			if gotCat != cat || gotNum != num || gotNew || el.Remaining() != 0 {
				t.Fatalf("entry (%d,%d) = (%d,%d,%v) rem=%d", cat, num, gotCat, gotNum, gotNew, el.Remaining())
			}
		}
	}
	if r.Remaining() != 0 {
		t.Fatalf("GetMiiClothes trailing bytes=%d", r.Remaining())
	}
}
