package protocols

import (
	"context"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

type memBackend struct {
	follows  map[[2]uint64]bool
	mu       sync.Mutex
	users    map[uint64]*smm2User
	courses  map[uint64]*SMM2Course
	next     uint64
	touched  uint64
	touchErr error
	result   SMM2Result
}

func newMem() *memBackend {
	return &memBackend{users: map[uint64]*smm2User{}, courses: map[uint64]*SMM2Course{}, next: 1000000}
}

func (m *memBackend) TouchUser(_ context.Context, pid uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.touched = pid
	return m.touchErr
}

func (m *memBackend) PutUser(_ context.Context, pid uint64, u *smm2User) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.users[pid] = u
	return nil
}
func (m *memBackend) GetUser(_ context.Context, pid uint64) (*smm2User, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	u, ok := m.users[pid]
	return u, ok, nil
}
func (m *memBackend) NewCourse(_ context.Context, c SMM2Course) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	c.DataID, c.Status, c.Created, c.Updated, c.Rel = m.next, SMM2Pending, time.Now(), time.Now(), map[uint8]uint32{}
	m.courses[c.DataID] = &c
	return c.DataID, nil
}
func (m *memBackend) own(owner, id uint64) *SMM2Course {
	c := m.courses[id]
	if c == nil || c.Owner != owner || c.Status == SMM2Deleted {
		return nil
	}
	return c
}
func (m *memBackend) UpdateCourse(_ context.Context, u SMM2Course) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.own(u.Owner, u.DataID)
	if c == nil {
		return false, nil
	}
	c.Name, c.Description, c.Style, c.Theme = u.Name, u.Description, u.Style, u.Theme
	return true, nil
}
func (m *memBackend) CompleteCourse(_ context.Context, owner, id uint64, size uint32) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.own(owner, id)
	if c == nil {
		return false, nil
	}
	c.Status, c.BodySize = SMM2Complete, size
	return true, nil
}
func (m *memBackend) SetRelation(_ context.Context, owner, id uint64, typ uint8, size uint32) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.own(owner, id)
	if c == nil {
		return false, nil
	}
	c.Rel[typ] = size
	return true, nil
}
func (m *memBackend) LatestPending(_ context.Context, owner uint64) (uint64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var best uint64
	for id, c := range m.courses {
		if c.Owner == owner && c.Status == SMM2Pending && id > best {
			best = id
		}
	}
	return best, nil
}
func (m *memBackend) DeleteCourse(_ context.Context, owner, id uint64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.own(owner, id)
	if c == nil {
		return false, nil
	}
	c.Status = SMM2Deleted
	return true, nil
}
func (m *memBackend) GetCourses(_ context.Context, ids []uint64) (map[uint64]SMM2Course, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[uint64]SMM2Course{}
	for _, id := range ids {
		if c := m.courses[id]; c != nil {
			out[id] = *c
		}
	}
	return out, nil
}
func (m *memBackend) Search(_ context.Context, q SMM2Query) ([]SMM2Course, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []SMM2Course
	for _, c := range m.courses {
		if c.Status != SMM2Complete {
			continue
		}
		if q.EndlessDifficulty != nil && (c.Difficulty != *q.EndlessDifficulty || c.BodySize == 0) || q.ExcludeOwner != 0 && c.Owner == q.ExcludeOwner {
			continue
		}
		if len(q.Owners) > 0 {
			hit := false
			for _, o := range q.Owners {
				hit = hit || o == c.Owner
			}
			if !hit {
				continue
			}
		}
		out = append(out, *c)
	}
	sort.Slice(out, func(i, j int) bool {
		if q.Sort == "stars" && out[i].Stars != out[j].Stars {
			return out[i].Stars > out[j].Stars
		}
		return out[i].DataID > out[j].DataID
	})
	total := len(out)
	if q.Offset < len(out) {
		out = out[q.Offset:]
	} else {
		out = nil
	}
	if q.Limit > 0 && len(out) > q.Limit {
		out = out[:q.Limit]
	}
	return out, total, nil
}
func (m *memBackend) CountByOwner(_ context.Context, owner uint64) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, c := range m.courses {
		if c.Owner == owner && c.Status != SMM2Deleted {
			n++
		}
	}
	return n, nil
}

type fakeBlobs struct{ sizes map[string]int64 }

func (f *fakeBlobs) PostForm(key string, max uint32, _ time.Duration) (string, [][2]string, error) {
	return "https://ds.test/nex-smm2/", [][2]string{{"key", key}, {"policy", fmt.Sprint(max)}}, nil
}
func (f *fakeBlobs) GetURL(key string, _ time.Duration) string { return "https://ds.test/get/" + key }
func (f *fakeBlobs) Size(key string) (int64, bool)             { n, ok := f.sizes[key]; return n, ok }

func courseEnv() (*Env, *memBackend, *fakeBlobs) {
	e := smm2Env()
	mem, blobs := newMem(), &fakeBlobs{sizes: map[string]int64{}}
	e.SMM2, e.SMM2Blobs = mem, blobs
	return e, mem, blobs
}

func prepareBody(name, desc string, style, theme uint8) []byte {
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(name)
		w.String(desc)
		w.U32(0)
		w.Bool(false)
		w.U8(style)
		w.U8(theme)
		for range 4 {
			w.U32(0)
		}
		w.QBuffer(nil)
		w.U8(0)
		w.U32(0)
		w.U16(0)
		w.U16(0)
		w.Bool(false)
		w.U32(0)
		w.U32(0)
		w.EmptyList()
	})
	return w.Bytes()
}

func call(t *testing.T, e *Env, pid uint64, method uint32, body []byte) []byte {
	t.Helper()
	_, resp, errCode := decodeResponse(Dispatch(e, conn(pid), request(ProtoDataStore, method, body)))
	if errCode != 0 {
		t.Fatalf("method %#x: error %#x", method, errCode)
	}
	return resp
}

func upload(t *testing.T, e *Env, b *fakeBlobs, pid uint64, name string) uint64 {
	t.Helper()
	r := rmc.NewReader(call(t, e, pid, 0x42, prepareBody(name, "desc of "+name, 1, 2)))
	_, info, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := info.U64()
	url, _ := info.String()
	if !strings.HasPrefix(url, "https://ds.test/nex-smm2/") {
		t.Fatalf("upload url %q", url)
	}
	if n, _ := info.ListHeader(); n != 0 {
		t.Fatalf("headers: %d", n)
	}
	if n, _ := info.ListHeader(); n != 2 { // the form fields
		t.Fatalf("form fields: %d", n)
	}
	b.sizes[SMM2BodyKey(id)] = 4321 // the console's S3 POST landed
	cw := rmc.NewWriter()
	cw.StructOf(0, func(w *rmc.Writer) {
		for range 5 {
			w.String("")
		}
		w.U64(id)
		w.Raw(prepareBody(name, "desc of "+name, 1, 2))
	})
	call(t, e, pid, 0x44, cw.Bytes())
	return id
}

// readCourseInfo walks CourseInfo field by field (datastore_smm2 CourseInfo.load)
// and insists it is consumed exactly.
func readCourseInfo(t *testing.T, r *rmc.Reader) (id uint64, code, name string, owner uint64, thumb string) {
	t.Helper()
	_, c, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	id, err = c.U64()
	must(err)
	code, err = c.String()
	must(err)
	owner, err = c.U64()
	must(err)
	name, err = c.String()
	must(err)
	_, err = c.String() // description
	must(err)
	for range 2 { // style, theme
		_, err = c.U8()
		must(err)
	}
	_, err = c.U64() // upload time
	must(err)
	for range 4 { // difficulty, tag1, tag2, unk
		_, err = c.U8()
		must(err)
	}
	_, err = c.U32()
	must(err)
	_, err = c.U16()
	must(err)
	_, err = c.U16()
	must(err)
	_, err = c.QBuffer()
	must(err)
	maps := func() {
		n, err := c.ListHeader()
		must(err)
		for range n {
			_, err = c.U8()
			must(err)
			_, err = c.U32()
			must(err)
		}
	}
	maps() // play stats
	maps() // ratings
	maps() // unk
	_, _, err = c.Struct()
	must(err) // time stats
	maps()    // comment stats
	for range 4 {
		_, err = c.U8()
		must(err)
	}
	for i := range 2 {
		_, th, err := c.Struct()
		must(err)
		url, _ := th.String()
		if i == 1 {
			thumb = url
		}
	}
	if c.Remaining() != 0 {
		t.Fatalf("CourseInfo has %d unread bytes", c.Remaining())
	}
	return
}

func TestSMM2CourseCodeRoundTrip(t *testing.T) {
	for _, id := range []uint64{1, 1000000, 1234567, 1<<36 - 1} {
		code := SMM2CourseCode(id)
		if len(code) != 11 || code[3] != '-' || code[7] != '-' {
			t.Fatalf("code %q", code)
		}
		got, ok := SMM2ParseCourseCode(code)
		if !ok || got != id {
			t.Fatalf("%d -> %q -> %d %v", id, code, got, ok)
		}
		if got, ok := SMM2ParseCourseCode(strings.ToLower(strings.ReplaceAll(code, "-", ""))); !ok || got != id {
			t.Fatalf("lower-case, no dashes: %v", ok)
		}
	}
	bad := SMM2CourseCode(1000000)
	bad = bad[:10] + string("0123456789BCDFGHJKLMNPQRSTVWXY"[(strings.IndexByte("0123456789BCDFGHJKLMNPQRSTVWXY", bad[10])+1)%30])
	if _, ok := SMM2ParseCourseCode(bad); ok {
		t.Fatal("a mistyped code parsed")
	}
}

// TestSMM2UploadThenBrowse: prepare, upload the body, complete, then the course
// shows in GetCourses, Latest and PostedBy, and downloads through PrepareGetObject.
func TestSMM2UploadThenBrowse(t *testing.T) {
	e, mem, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "Castle Rush")
	other := upload(t, e, blobs, 88, "Sky Run")
	if mem.courses[id].Name != "Castle Rush" || mem.courses[id].Status != SMM2Complete || mem.courses[id].BodySize != 4321 {
		t.Fatalf("stored %+v", mem.courses[id])
	}
	if mem.courses[id].Style != 1 || mem.courses[id].Theme != 2 {
		t.Fatalf("style/theme %d/%d", mem.courses[id].Style, mem.courses[id].Theme)
	}

	// GetCourses: one found, one NotFound, results in request order.
	gw := rmc.NewWriter()
	gw.StructOf(0, func(w *rmc.Writer) { w.List(2); w.U64(id); w.U64(9); w.U32(0x1FF) })
	r := rmc.NewReader(call(t, e, 77, 0x46, gw.Bytes()))
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("courses: %d", n)
	}
	gid, code, name, owner, _ := readCourseInfo(t, r)
	if gid != id || code != strings.ReplaceAll(SMM2CourseCode(id), "-", "") || name != "Castle Rush" || owner != 77 {
		t.Fatalf("course %d %q %q %d", gid, code, name, owner)
	}
	if n, _ := r.ListHeader(); n != 2 {
		t.Fatalf("results: %d", n)
	}
	if a, _ := r.U32(); a != resultSuccess {
		t.Fatalf("first result %#x", a)
	}
	if b, _ := r.U32(); b != resultNotFoundInList {
		t.Fatalf("second result %#x", b)
	}

	// SearchCoursesLatest: newest first.
	lw := rmc.NewWriter()
	lw.StructOf(0, func(w *rmc.Writer) {
		w.U32(0x1FF)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
	})
	r = rmc.NewReader(call(t, e, 77, 0x49, lw.Bytes()))
	if n, _ := r.ListHeader(); n != 2 {
		t.Fatalf("latest: %d", n)
	}
	if first, _, _, _, _ := readCourseInfo(t, r); first != other {
		t.Fatalf("latest first = %d, want %d", first, other)
	}

	// SearchCoursesPostedBy owner 77.
	pw := rmc.NewWriter()
	pw.StructOf(0, func(w *rmc.Writer) {
		w.U32(0x1FF)
		w.StructOf(0, func(w *rmc.Writer) { w.U32(0); w.U32(10) })
		w.List(1)
		w.U64(77)
	})
	r = rmc.NewReader(call(t, e, 99, 0x4A, pw.Bytes()))
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("posted by: %d", n)
	}
	if gid, _, _, owner, _ := readCourseInfo(t, r); gid != id || owner != 77 {
		t.Fatalf("posted by -> %d owner %d", gid, owner)
	}
	if ok, _ := r.Bool(); !ok || r.Remaining() != 0 {
		t.Fatalf("trailer: %v, %d left", ok, r.Remaining())
	}

	// Download.
	dw := rmc.NewWriter()
	dw.StructOf(0, func(w *rmc.Writer) {
		w.U64(id)
		w.U32(0)
		w.StructOf(0, func(w *rmc.Writer) { w.U16(0); w.U32(0) })
		w.U64(0)
	})
	r = rmc.NewReader(call(t, e, 99, 0x19, dw.Bytes()))
	_, info, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	if url, _ := info.String(); url != "https://ds.test/get/"+SMM2BodyKey(id) {
		t.Fatalf("download url %q", url)
	}
	info.ListHeader()
	if size, _ := info.U32(); size != 4321 {
		t.Fatalf("download size %d", size)
	}
	info.Buffer()
	if got, _ := info.U64(); got != id {
		t.Fatalf("download id %d", got)
	}

	// A pending course is not downloadable or listed.
	pending := rmc.NewReader(call(t, e, 77, 0x42, prepareBody("Draft", "", 0, 0)))
	_, pinfo, _ := pending.Struct()
	pid, _ := pinfo.U64()
	dw2 := rmc.NewWriter()
	dw2.StructOf(0, func(w *rmc.Writer) { w.U64(pid) })
	_, _, errCode := decodeResponse(Dispatch(e, conn(99), request(ProtoDataStore, 0x19, dw2.Bytes())))
	if errCode == 0 {
		t.Fatal("a pending course downloaded")
	}
}

func TestSMM2ThumbnailsAndDelete(t *testing.T) {
	e, mem, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "Pic")
	rw := rmc.NewWriter()
	rw.StructOf(0, func(w *rmc.Writer) {
		w.String(fmt.Sprint(id))
		w.U32(SMM2RelEntire)
		w.U32(900)
		w.U32(0)
		w.U32(0)
		w.EmptyList()
	})
	r := rmc.NewReader(call(t, e, 77, 0x84, rw.Bytes()))
	_, info, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	if s, _ := info.String(); s != fmt.Sprint(id) {
		t.Fatalf("relation data id %q", s)
	}
	if url, _ := info.String(); url != "https://ds.test/nex-smm2/" {
		t.Fatalf("relation url %q", url)
	}
	if mem.courses[id].Rel[SMM2RelEntire] != 900 {
		t.Fatalf("relation not recorded: %v", mem.courses[id].Rel)
	}
	gw := rmc.NewWriter()
	gw.StructOf(0, func(w *rmc.Writer) { w.List(1); w.U64(id); w.U32(0x1FF) })
	r = rmc.NewReader(call(t, e, 77, 0x46, gw.Bytes()))
	r.ListHeader()
	if _, _, _, _, thumb := readCourseInfo(t, r); thumb != "https://ds.test/get/"+SMM2RelationKey(id, SMM2RelEntire) {
		t.Fatalf("entire thumbnail url %q", thumb)
	}

	// Only the owner deletes.
	dw := rmc.NewWriter()
	dw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U64(0) })
	if _, _, errCode := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 0x04, dw.Bytes()))); errCode == 0 {
		t.Fatal("a stranger deleted a course")
	}
	call(t, e, 77, 0x04, dw.Bytes())
	if mem.courses[id].Status != SMM2Deleted {
		t.Fatal("owner delete did not stick")
	}
}

func TestSMM2UploadCapAndUserInfoCount(t *testing.T) {
	e, _, blobs := courseEnv()
	call(t, e, 77, 0x2F, registerUserBody("Maker"))
	for i := range SMM2MaxCourses {
		upload(t, e, blobs, 77, fmt.Sprintf("c%d", i))
	}
	if _, _, errCode := decodeResponse(Dispatch(e, conn(77), request(ProtoDataStore, 0x42, prepareBody("one too many", "", 0, 0)))); errCode == 0 {
		t.Fatal("the 33rd course was accepted")
	}
	r := rmc.NewReader(call(t, e, 77, 0x3C, nil))
	if ok, _ := r.Bool(); ok {
		t.Fatal("CanPostCourse true at 32/32")
	}
	if e.smm2Posted(77) != SMM2MaxCourses {
		t.Fatalf("posted %d", e.smm2Posted(77))
	}
}

// A restart: profiles come back from the durable store.
func TestSMM2UsersSurviveRestart(t *testing.T) {
	e, mem, _ := courseEnv()
	call(t, e, 77, 0x2F, registerUserBody("Maker"))
	e2 := smm2Env()
	e2.SMM2, e2.SMM2Blobs = mem, &fakeBlobs{}
	r := rmc.NewReader(call(t, e2, 77, 0x30, getUsersBody(77)))
	if n, _ := r.ListHeader(); n != 1 {
		t.Fatalf("users after restart: %d", n)
	}
	readUserInfo(t, r, 77, "Maker")
}

func (m *memBackend) MakerByCode(_ context.Context, code string) (SMM2Maker, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for pid := range m.users {
		if makerCode(pid) == code {
			return SMM2Maker{PID: pid}, true, nil
		}
	}
	return SMM2Maker{}, false, nil
}

func TestSMM2GetUserOrCourse(t *testing.T) {
	e, mem, blobs := courseEnv()
	mem.users[77] = &smm2User{Name: "Alice"}
	id := upload(t, e, blobs, 77, "Castle Rush")
	param := func(code string) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.String(code); p.U32(1); p.U32(0x1ff) })
		return w.Bytes()
	}
	for _, code := range []string{"S2P-192-5V1", "s2p1925v1"} {
		r := rmc.NewReader(call(t, e, 88, 131, param(code)))
		_, user, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		if pid, err := user.U64(); err != nil || pid != 0 {
			t.Fatal("expected empty user")
		}
		got, compact, name, owner, _ := readCourseInfo(t, r)
		if compact != "S2P1925V1" || got != id || owner != 77 || name != "Castle Rush" || r.Remaining() != 0 {
			t.Fatal("wrong course response")
		}
	}
	r := rmc.NewReader(call(t, e, 88, 131, param(makerCode(77))))
	readUserInfo(t, r, 77, "Alice")
	got, code, _, _, _ := readCourseInfo(t, r)
	if got != 0 || code != "" || r.Remaining() != 0 {
		t.Fatal("expected empty course")
	}
	reject := func(body []byte, want uint32) {
		t.Helper()
		_, _, rc := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 131, body)))
		if rc&^rmc.ErrorCodeBit != want {
			t.Fatalf("got %#x want %#x", rc, want)
		}
	}
	for _, body := range [][]byte{nil, param("ABC"), param("000-000-00!"), param("123456789")[:10]} {
		reject(body, rmc.ResultInvalidArgument)
	}
	reject(param(SMM2CourseCode(id+1)), rmc.ResultDataStoreNotFound)
	for _, status := range []int{SMM2Pending, SMM2Deleted} {
		mem.courses[id].Status = status
		reject(param(SMM2CourseCode(id)), rmc.ResultDataStoreNotFound)
	}
}

func TestSMM2HubNotificationsAndLogin(t *testing.T) {
	env, store := smm2Env(), newMem()
	env.SMM2 = store
	call := func(method uint32, req []byte, want string, code uint32) {
		t.Helper()
		ok, body, got := decodeResponse(Dispatch(env, conn(77), request(ProtoDataStore, method, req)))
		if ok != (code == 0) || got != code || fmt.Sprintf("%x", body) != want {
			t.Fatalf("method %#x: ok=%v body=%x code=%#x", method, ok, body, got)
		}
	}
	call(0x73, nil, "00080000000000000000000000", 0)
	store.users[77] = &smm2User{Name: "A"}
	store.users[88] = &smm2User{Name: "B"}
	target := []byte{88, 0, 0, 0, 0, 0, 0, 0}
	call(0x7B, target, "", 0)
	if !store.follows[[2]uint64{77, 88}] {
		t.Fatal("missing follow")
	}
	call(0x7C, target[:7], "", rmc.ResultInvalidArgument)
	call(0x7C, target, "", 0)
	call(0x7C, target, "", 0)
	if len(store.follows) != 0 {
		t.Fatal("unfollow failed")
	}
	call(0x7D, nil, "00000000", 0)
	call(0x7D, []byte{1}, "", rmc.ResultInvalidArgument)
	login := []byte{0, 4, 0, 0, 0, 99, 0, 0, 0}
	call(0x98, login[:8], "", rmc.ResultInvalidArgument)
	call(0x98, append(login, 0), "", rmc.ResultInvalidArgument)
	if store.touched != 0 {
		t.Fatal("invalid request changed activity")
	}
	call(0x98, login, "", 0)
	if store.touched != 77 {
		t.Fatalf("updated pid %d", store.touched)
	}
	store.touchErr = fmt.Errorf("offline")
	call(0x98, login, "", rmc.ResultSystemError)
	env.SMM2 = nil
	call(0x98, login, "", 0)
}

func TestSMM2PlayRequests(t *testing.T) {
	e, _, _ := courseEnv()
	w := rmc.NewWriter()
	w.StructOf(0, func(p *rmc.Writer) { p.U64(123); p.U32(7) })
	for _, test := range []struct {
		method uint32
		req    []byte
		want   string
	}{
		{61, w.Bytes(), "001a0000007b00000000000000" + strings.Repeat("00", 18)},
		{134, []byte{2}, "000800000000000000100e0000"},
		{134, []byte{3}, "000800000000000000100e0000"},

		{103, make([]byte, 8), "00000000"},
		{104, append([]byte{0, 11, 0, 0, 0}, make([]byte, 11)...), ""},
	} {
		got := call(t, e, 88, test.method, test.req)
		if fmt.Sprintf("%x", got) != test.want {
			t.Errorf("method %d: %x", test.method, got)
		}
		for _, bad := range [][]byte{test.req[:len(test.req)-1], append(test.req, 0)} {
			_, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, test.method, bad)))
			if code != rmc.ResultInvalidArgument {
				t.Errorf("method %d accepted malformed request: %#x", test.method, code)
			}
		}
	}
}

func TestSMM2EndlessSelection(t *testing.T) {
	e, m, _ := courseEnv()
	for i := 1; i <= 5; i++ {
		m.courses[uint64(i)] = &SMM2Course{DataID: uint64(i), Owner: 77, Status: SMM2Complete, BodySize: 12}
	}
	m.courses[2].Owner = 88
	m.courses[3].Status = SMM2Deleted
	m.courses[4].BodySize = 0
	m.courses[5].Difficulty = 1
	for d := uint8(0); d < 4; d++ {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.U8(d) })
		call(t, e, 88, 109, w.Bytes())
		for _, count := range []uint32{0, 1, 1000} {
			w = rmc.NewWriter()
			w.StructOf(0, func(p *rmc.Writer) { p.U32(0); p.U32(count); p.U8(d) })
			r := rmc.NewReader(call(t, e, 88, 79, w.Bytes()))
			n, err := r.ListHeader()
			if err != nil {
				t.Fatal(err)
			}
			if d < 2 && count != 0 {
				if n != 1 {
					t.Fatalf("difficulty %d: %d courses", d, n)
				}
				id, _, _, _, _ := readCourseInfo(t, r)
				if id != []uint64{1, 5}[d] {
					t.Fatalf("wrong course %d", id)
				}
			} else if n != 0 {
				t.Fatal("expected empty list")
			}
			if r.Remaining() != 0 {
				t.Fatal("unexpected trailing data")
			}
		}
	}
	for _, id := range []uint64{1, 2, 3, 4, 5, 6} {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.U8(0); p.U64(id) })
		ok, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 110, w.Bytes())))
		if ok != (id == 1) || (!ok && code != rmc.ResultDataStoreNotFound) {
			t.Fatalf("start course %d: %v %#x", id, ok, code)
		}
	}
	for _, method := range []uint32{79, 109} {
		for _, bad := range [][]byte{nil, {0, 1, 0, 0, 0, 4}, {0, 9, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 4}} {
			_, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, method, bad)))
			if code != rmc.ResultInvalidArgument {
				t.Fatalf("method %d: %#x", method, code)
			}
		}
	}
}

func (m *memBackend) RecordResult(_ context.Context, r SMM2Result) (bool, error) {
	m.result = r
	return true, nil
}

func TestSMM2SinglePlay(t *testing.T) {
	e, mem, _ := courseEnv()
	b, _ := hex.DecodeString("012e0000007b0000000000000002000000d914000001000d0000007b000000000000008e005100000100000500000001010000")
	call(t, e, 88, 96, b)
	got := mem.result
	if got.Player != 88 || got.Course != 123 || got.Attempts != 2 || got.ClearMS != 5337 || got.Key == [32]byte{} {
		t.Fatal(got)
	}
	call(t, e, 88, 96, b)
	if mem.result != got {
		t.Fatal("unstable retry key")
	}
	for _, i := range []int{0, 1, 5, 13, 21, 22, 27} {
		b[i] ^= 2
		_, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 96, b)))
		if code != rmc.ResultInvalidArgument {
			t.Errorf("accepted invalid field at %d", i)
		}
		b[i] ^= 2
	}
	// Position data can be absent on a clean clear.
	clear(b[27:40])
	call(t, e, 88, 96, b)
	if mem.result != got {
		t.Fatal("empty position changed the result")
	}
	for i := 17; i < 21; i++ {
		b[i] = 255
	}
	b[21] = 0
	call(t, e, 88, 96, b)
	if mem.result.ClearMS != 0 {
		t.Fatal("exit counted as clear")
	}
}

func TestSMM2InitialLives(t *testing.T) {
	e, _, _ := courseEnv()
	_, status, err := rmc.NewReader(call(t, e, 88, 108, nil)).Struct()
	if err != nil {
		t.Fatal(err)
	}
	n, _ := status.ListHeader()
	if n != 4 {
		t.Fatalf("difficulties %d", n)
	}
	for d, want := range []byte{5, 5, 15, 30} {
		key, _ := status.U8()
		_, entry, err := status.Struct()
		if key != uint8(d) || err != nil || entry.Remaining() != 24 {
			t.Fatalf("entry %d", d)
		}
		for entry.Remaining() > 1 {
			entry.U8()
		}
		if lives, _ := entry.U8(); lives != want {
			t.Fatalf("difficulty %d has %d lives", d, lives)
		}
	}
}

func TestSMM2EndlessRun(t *testing.T) {
	e, mem, _ := courseEnv()
	mem.courses[42] = &SMM2Course{DataID: 42, Owner: 77, Status: SMM2Complete, BodySize: 12}
	c := conn(88)
	send := func(method uint32, params string, valid bool) []byte {
		t.Helper()
		body, err := hex.DecodeString(params)
		if err != nil {
			t.Fatal(err)
		}
		ok, reply, _ := decodeResponse(Dispatch(e, c, request(ProtoDataStore, method, body)))
		if ok != valid {
			t.Fatalf("method %d success=%v", method, ok)
		}
		return reply
	}
	const init = "000100000000"
	const start = "0009000000002a00000000000000"
	const clear = "0011000000002a0000000000000000007e3600000300"
	const skip = "000b000000002a000000000000000201"
	send(109, init, true)
	send(111, clear, false)
	if got := fmt.Sprintf("%x", send(110, start, true)); got != "00050000000500000000" {
		t.Fatal(got)
	}
	if got := fmt.Sprintf("%x", send(110, start, true)); got != "00050000000400000000" {
		t.Fatal(got)
	}
	send(112, skip, true)
	send(110, start, true)
	send(111, clear[:len(clear)-2], false)
	if got := fmt.Sprintf("%x", send(111, clear, true)); got != "00050000000401000000" {
		t.Fatal(got)
	}
	send(111, clear, false)
	if run := e.smm2.runs[c]; run.score != 1 || run.course != 0 {
		t.Fatal(run)
	}
	if rank := send(116, "00", true); string(rank) != "\x00\x00\x00\x00" {
		t.Fatalf("unranked reply %x", rank)
	}
	send(116, "04", false)
	send(113, init, true)
	if len(e.smm2.runs) != 0 {
		t.Fatal("unreleased run")
	}
	send(109, init, true)
	send(114, init, true)
	send(109, init, true)
	e.EndSMM2Run(c)
	if len(e.smm2.runs) != 0 {
		t.Fatal("unreleased session")
	}
}

func (m *memBackend) SetFollow(_ context.Context, a, b uint64, on bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.follows == nil {
		m.follows = make(map[[2]uint64]bool)
	}
	if on {
		m.follows[[2]uint64{a, b}] = true
	} else {
		delete(m.follows, [2]uint64{a, b})
	}
	return nil
}
