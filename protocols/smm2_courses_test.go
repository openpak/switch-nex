package protocols

import (
	"context"
	"encoding/hex"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

type memBackend struct {
	follows  map[[2]uint64]bool
	fetches  map[[2]uint64]bool
	votes    map[[2]uint64]bool
	states   map[[2]uint64]SMM2PlayerCourseState
	comments []*SMM2Comment
	mu       sync.Mutex
	users    map[uint64]*smm2User
	courses  map[uint64]*SMM2Course
	next     uint64
	touched  uint64
	touchErr error
	result   SMM2Result
}

func newMem() *memBackend {
	return &memBackend{
		users:   map[uint64]*smm2User{},
		courses: map[uint64]*SMM2Course{},
		fetches: map[[2]uint64]bool{},
		votes:   map[[2]uint64]bool{},
		states:  map[[2]uint64]SMM2PlayerCourseState{},
		next:    1000000,
	}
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
	call(0x73, nil, "000400000000000000", 0)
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
	call(0x7D, nil, "0003000000000000", 0)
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
	hdrWant := func() string {
		hw := rmc.NewWriter()
		hw.StructOf(0, func(p *rmc.Writer) {
			formList(p, [][2]string{{"X-Rel", "1"}})
			p.U32(uint32(smm2URLTTL / time.Second))
		})
		return fmt.Sprintf("%x", hw.Bytes())
	}()
	for _, test := range []struct {
		method uint32
		req    []byte
		want   string
	}{
		{61, w.Bytes(), "001a0000007b00000000000000000200000000000000000200000000000000"},
		{134, []byte{2}, hdrWant},
		{134, []byte{3}, hdrWant},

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
		// Courses 1 and 5 are published by another maker with non-empty bodies;
		// course 5 has Difficulty=1, tolerated on StartEndlessModeCourse so
		// clear-rate difficulty drift mid-run does not reject an active course.
		wantOK := id == 1 || id == 5
		if ok != wantOK || (!ok && code != rmc.ResultDataStoreNotFound) {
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.result = r
	key := [2]uint64{r.Player, r.Course}
	st := m.states[key]
	st.Played = true
	if r.ClearMS > 0 {
		st.Cleared = true
	}
	m.states[key] = st
	return true, nil
}

func (m *memBackend) RecordFetch(_ context.Context, course, player uint64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cr := m.courses[course]
	if cr != nil && cr.Status == SMM2Complete && cr.Owner != player && player != 0 {
		m.fetches[[2]uint64{player, course}] = true
	}
	return nil
}

func (m *memBackend) Vote(_ context.Context, course, player uint64, liked bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cr := m.courses[course]
	key := [2]uint64{player, course}
	if cr == nil || cr.Status != SMM2Complete || cr.Owner == player || player == 0 || (!m.states[key].Played && !m.fetches[key]) {
		return false, ErrInvalidSMM2Result
	}
	if _, exists := m.votes[key]; exists {
		return false, nil
	}
	m.votes[key] = liked
	st := m.states[key]
	st.Voted = true
	st.Liked = liked
	m.states[key] = st
	if liked {
		cr.Stars++
	}
	return true, nil
}

func (m *memBackend) PlayerCourseStates(_ context.Context, player uint64, courseIDs []uint64) (map[uint64]SMM2PlayerCourseState, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := map[uint64]SMM2PlayerCourseState{}
	for _, id := range courseIDs {
		if st, ok := m.states[[2]uint64{player, id}]; ok {
			out[id] = st
		}
	}
	return out, nil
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

func readCourseInfoStatus(t *testing.T, r *rmc.Reader) (id uint64, stars uint32, playStatus, ratingStatus uint8) {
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
	_, err = c.String()
	must(err)
	_, err = c.U64()
	must(err)
	_, err = c.String()
	must(err)
	_, err = c.String()
	must(err)
	for range 2 {
		_, err = c.U8()
		must(err)
	}
	_, err = c.U64()
	must(err)
	for range 4 {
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
	readMap := func() map[uint8]uint32 {
		n, err := c.ListHeader()
		must(err)
		out := map[uint8]uint32{}
		for range n {
			k, err := c.U8()
			must(err)
			v, err := c.U32()
			must(err)
			out[k] = v
		}
		return out
	}
	_ = readMap()          // play stats
	ratings := readMap()   // ratings
	stars = ratings[0]     // hearts
	_ = readMap()          // unk
	_, _, err = c.Struct() // time stats
	must(err)
	_ = readMap() // comment stats
	playStatus, err = c.U8()
	must(err)
	ratingStatus, err = c.U8()
	must(err)
	multiPlayStatus, err := c.U8()
	must(err)
	multiRatingStatus, err := c.U8()
	must(err)
	if multiPlayStatus != playStatus {
		t.Fatalf("CourseInfo multiPlayStatus=%d, want %d", multiPlayStatus, playStatus)
	}
	if multiRatingStatus != ratingStatus {
		t.Fatalf("CourseInfo multiRatingStatus=%d, want %d", multiRatingStatus, ratingStatus)
	}
	for range 2 {
		_, _, err = c.Struct()
		must(err)
	}
	if c.Remaining() != 0 {
		t.Fatalf("CourseInfo has %d unread bytes", c.Remaining())
	}
	return
}

func makePostPlayResult(version uint8, id uint64, attempts, ms uint32, cleared uint8, replay1, replay2 string) []byte {
	w := rmc.NewWriter()
	w.StructOf(version, func(p *rmc.Writer) {
		p.U64(id)
		p.U32(attempts)
		p.U32(ms)
		p.U8(cleared)
		p.StructOf(0, func(pos *rmc.Writer) {
			pos.U64(0)
			pos.U16(0)
			pos.U16(0)
			pos.U8(0)
		})
		p.String(replay1)
		p.U32(5)
		p.Bool(true)
		if version >= 1 {
			p.String(replay2)
		}
	})
	return w.Bytes()
}

func TestSMM2WorldRecordReplayAndPlayResult(t *testing.T) {
	e, mem, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "WR Track")

	prepRel := func(pid uint64, courseStr string, typ, size uint32) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.String(courseStr)
			p.U32(typ)
			p.U32(size)
			p.U32(0)
			p.U32(0x40)
			p.EmptyList()
		})
		return w.Bytes()
	}

	// Non-owner player uploads WR replay blocks (types 6 and 12) before PostPlayResult.
	var objIDs [2]string
	for i, typ := range []uint32{6, 12} {
		r := rmc.NewReader(call(t, e, 88, 0x84, prepRel(88, fmt.Sprint(id), typ, 4096)))
		_, info, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		objID, err := info.String()
		if err != nil || objID == "" || objID == fmt.Sprint(id) {
			t.Fatalf("typ %d: unexpected replay objID %q err=%v", typ, objID, err)
		}
		url, _ := info.String()
		if url != "https://ds.test/nex-smm2/" {
			t.Fatalf("typ %d: url %q", typ, url)
		}
		_, _ = info.ListHeader() // headers
		n, _ := info.ListHeader()
		if n != 2 {
			t.Fatalf("typ %d: form fields %d", typ, n)
		}
		_, f0, _ := info.Struct()
		k, _ := f0.String()
		v, _ := f0.String()
		wantKey := SMM2ReplayKey(id, uint8(typ), objID)
		if k != "key" || v != wantKey {
			t.Fatalf("typ %d: key field %q=%q want %q", typ, k, v, wantKey)
		}
		objIDs[i] = objID
	}
	if len(mem.courses[id].Rel) != 0 {
		t.Fatalf("replay upload mutated course relations: %v", mem.courses[id].Rel)
	}

	// Invalid replay relation requests: bad type, oversized, missing or pending course.
	pending := rmc.NewReader(call(t, e, 77, 0x42, prepareBody("Draft", "", 0, 0)))
	_, pinfo, _ := pending.Struct()
	pendingID, _ := pinfo.U64()
	for _, tc := range []struct {
		body []byte
		want uint32
	}{
		{prepRel(88, fmt.Sprint(id), 0, 100), rmc.ResultDataStoreNotFound},
		{prepRel(88, fmt.Sprint(id), 14, 100), rmc.ResultInvalidArgument},
		{prepRel(88, fmt.Sprint(id), 6, smm2RelationMax+1), rmc.ResultInvalidArgument},
		{prepRel(88, "", 6, 100), rmc.ResultInvalidArgument},
		{prepRel(88, fmt.Sprint(id+999), 6, 100), rmc.ResultDataStoreNotFound},
		{prepRel(88, fmt.Sprint(pendingID), 6, 100), rmc.ResultDataStoreNotFound},
	} {
		_, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 0x84, tc.body)))
		if code != tc.want {
			t.Fatalf("0x84 got %#x want %#x", code, tc.want)
		}
	}

	// WR clear PostPlayResult (v1) with non-empty replay1 and replay2 succeeds and records clear.
	call(t, e, 88, 96, makePostPlayResult(1, id, 3, 4120, 1, objIDs[0], objIDs[1]))
	if mem.result.Course != id || mem.result.Player != 88 || mem.result.Attempts != 3 || mem.result.ClearMS != 4120 {
		t.Fatalf("WR result not recorded: %+v", mem.result)
	}

	// v0 PostPlayResult with non-empty replay1 also succeeds.
	call(t, e, 88, 96, makePostPlayResult(0, id, 1, 3900, 1, objIDs[0], ""))
	if mem.result.ClearMS != 3900 {
		t.Fatalf("v0 WR result not recorded: %+v", mem.result)
	}

	// Pause-menu pre-death PostPlayResult (attempts=0, ms=0xFFFFFFFF, cleared=0 or 2) succeeds without overwriting result.
	prev := mem.result
	for _, cleared := range []uint8{0, 2} {
		call(t, e, 88, 96, makePostPlayResult(1, id, 0, ^uint32(0), cleared, "", ""))
		if mem.result != prev {
			t.Fatalf("pause-menu cleared=%d attempts=0 recorded a play", cleared)
		}
	}
}

func TestSMM2RatingsAndCourseStatus(t *testing.T) {
	e, mem, blobs := courseEnv()
	mem.users[77] = &smm2User{Name: "Maker"}
	id1 := upload(t, e, blobs, 77, "First")
	id2 := upload(t, e, blobs, 77, "Second")

	canRate := func(pid, id uint64) (bool, uint32) {
		t.Helper()
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.U64(id); p.U32(7) })
		r := rmc.NewReader(call(t, e, pid, 61, w.Bytes()))
		_, res, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		gotID, _ := res.U64()
		if gotID != id {
			t.Fatalf("canRate id %d want %d", gotID, id)
		}
		ok, _ := res.Bool()
		reason, _ := res.U32()
		_, _ = res.ListHeader()
		commentOK, _ := res.Bool()
		commentReason, _ := res.U32()
		if !commentOK || commentReason != 0 {
			t.Fatalf("comments unexpectedly disabled: ok=%v reason=%d", commentOK, commentReason)
		}
		return ok, reason
	}

	getStatus := func(pid, id uint64) (stars uint32, play, rating uint8) {
		t.Helper()
		gw := rmc.NewWriter()
		gw.StructOf(0, func(w *rmc.Writer) { w.List(1); w.U64(id); w.U32(0x1FF) })
		r := rmc.NewReader(call(t, e, pid, 0x46, gw.Bytes()))
		n, _ := r.ListHeader()
		if n != 1 {
			t.Fatalf("GetCourses count %d", n)
		}
		_, stars, play, rating = readCourseInfoStatus(t, r)
		return
	}

	ratingBody := func(id uint64, rating, mode, flag uint8) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.U64(id)
			p.U8(rating)
			p.U8(mode)
			p.U8(flag)
		})
		return w.Bytes()
	}

	// Before playing: non-owner can rate, owner cannot; CourseInfo rating_status is 1 (enabled).
	if ok, reason := canRate(88, id1); !ok || reason != 0 {
		t.Fatalf("non-owner canRate=%v reason=%d", ok, reason)
	}
	if ok, reason := canRate(77, id1); ok || reason != 2 {
		t.Fatalf("owner canRate=%v reason=%d", ok, reason)
	}
	if stars, play, rating := getStatus(88, id1); stars != 0 || play != 0 || rating != 1 {
		t.Fatalf("unplayed status stars=%d play=%d rating=%d", stars, play, rating)
	}

	// Download id1 via PrepareGetObject (records fetch, enables pause-menu vote before PostPlayResult).
	dw := rmc.NewWriter()
	dw.StructOf(0, func(w *rmc.Writer) { w.U64(id1) })
	call(t, e, 88, 0x19, dw.Bytes())
	if !mem.fetches[[2]uint64{88, id1}] {
		t.Fatal("PrepareGetObject did not record fetch")
	}

	// Like id1 from Pause Menu before PostPlayResult arrives.
	call(t, e, 88, 104, ratingBody(id1, 1, 0, 1))
	if stars, play, rating := getStatus(88, id1); stars != 1 || play != 0 || rating != 3 {
		t.Fatalf("after pause like: stars=%d play=%d rating=%d", stars, play, rating)
	}
	if ok, reason := canRate(88, id1); ok || reason != 2 {
		t.Fatalf("already-liked canRate=%v reason=%d", ok, reason)
	}
	// Duplicate vote does not double-count or fail.
	call(t, e, 88, 104, ratingBody(id1, 2, 0, 1))
	if mem.courses[id1].Stars != 1 {
		t.Fatalf("stars after duplicate vote = %d", mem.courses[id1].Stars)
	}

	// Clear id1 -> play_status becomes 3 (cleared) while rating_status stays 3 (liked).
	call(t, e, 88, 96, makePostPlayResult(1, id1, 1, 5000, 1, "", ""))
	if stars, play, rating := getStatus(88, id1); stars != 1 || play != 3 || rating != 3 {
		t.Fatalf("after clear: stars=%d play=%d rating=%d", stars, play, rating)
	}

	// Play id2 without clearing -> play_status=2, rating_status=2.
	call(t, e, 88, 96, makePostPlayResult(1, id2, 2, ^uint32(0), 0, "", ""))
	if stars, play, rating := getStatus(88, id2); stars != 0 || play != 2 || rating != 2 {
		t.Fatalf("after attempt: stars=%d play=%d rating=%d", stars, play, rating)
	}

	// Skip (rating=0) does not consume vote.
	call(t, e, 88, 104, ratingBody(id2, 0, 2, 0))
	if ok, _ := canRate(88, id2); !ok {
		t.Fatal("skip consumed rating eligibility")
	}

	// Batch PostRatingInfos (105): skip + boo id2. Stars stay 0 (boos private), rating_status becomes 4.
	bw := rmc.NewWriter()
	bw.List(2)
	bw.Raw(ratingBody(id1, 0, 0, 0))
	bw.Raw(ratingBody(id2, 2, 0, 1))
	call(t, e, 88, 105, bw.Bytes())
	if stars, play, rating := getStatus(88, id2); stars != 0 || play != 2 || rating != 4 {
		t.Fatalf("after boo: stars=%d play=%d rating=%d", stars, play, rating)
	}
	if ok, reason := canRate(88, id2); ok || reason != 2 {
		t.Fatalf("already-booed canRate=%v reason=%d", ok, reason)
	}

	// GetUserOrCourse: course lookup carries status, maker lookup leaves empty CourseInfo at 0,0.
	lw := rmc.NewWriter()
	lw.StructOf(0, func(p *rmc.Writer) { p.String(SMM2CourseCode(id2)); p.U32(1); p.U32(0x1ff) })
	lr := rmc.NewReader(call(t, e, 88, 131, lw.Bytes()))
	_, _, _ = lr.Struct()
	if _, stars, play, rating := readCourseInfoStatus(t, lr); stars != 0 || play != 2 || rating != 4 {
		t.Fatalf("lookup course status: stars=%d play=%d rating=%d", stars, play, rating)
	}
	mw := rmc.NewWriter()
	mw.StructOf(0, func(p *rmc.Writer) { p.String(makerCode(77)); p.U32(1); p.U32(0x1ff) })
	mr := rmc.NewReader(call(t, e, 88, 131, mw.Bytes()))
	_, _, _ = mr.Struct()
	if gotID, _, play, rating := readCourseInfoStatus(t, mr); gotID != 0 || play != 0 || rating != 0 {
		t.Fatalf("lookup maker empty course status: id=%d play=%d rating=%d", gotID, play, rating)
	}

	// Malformed rating requests rejected.
	for _, bad := range [][]byte{
		ratingBody(id1, 3, 0, 0),
		ratingBody(id1, 1, 0, 2),
		ratingBody(0, 1, 0, 0),
	} {
		_, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 104, bad)))
		if code != rmc.ResultInvalidArgument {
			t.Fatalf("104 accepted invalid payload: %#x", code)
		}
	}
	tooMany := rmc.NewWriter()
	tooMany.List(101)
	if _, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, 105, tooMany.Bytes()))); code != rmc.ResultInvalidArgument {
		t.Fatalf("105 accepted >100 items: %#x", code)
	}
}

func TestSMM2UploadClearCheckTime(t *testing.T) {
	e, mem, blobs := courseEnv()
	makeParam := func(name string, clearCheckMS uint32) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			w.String(name)
			w.String("desc")
			w.U32(3) // clear_check_tries (+0x60)
			w.Bool(false)
			w.U8(2)             // style
			w.U8(1)             // theme
			w.U32(5)            // hardcoded constant 5 (+0x68)
			w.U32(0)            // unk_game_version (+0x6c)
			w.U32(3)            // game_version (+0x70)
			w.U32(clearCheckMS) // clear_check_time (+0x74)
			w.QBuffer(make([]byte, 48))
			w.U8(1)
			w.U32(0)
			w.U16(0)
			w.U16(0)
			w.Bool(false)
			w.U32(0x5c000)
			w.U32(0x40)
			w.EmptyList()
		})
		return w.Bytes()
	}

	rawValid := makeParam("Clear Check Course", 42789)
	if ut, ok := ParseSMM2PreparePostCourseRaw(rawValid); !ok || ut != 42789 {
		t.Fatalf("ParseSMM2PreparePostCourseRaw(valid) = (%d, %v), want (42789, true)", ut, ok)
	}
	rawUnset := makeParam("Unset Time", ^uint32(0))
	if ut, ok := ParseSMM2PreparePostCourseRaw(rawUnset); !ok || ut != 0 {
		t.Fatalf("ParseSMM2PreparePostCourseRaw(0xFFFFFFFF) = (%d, %v), want (0, true)", ut, ok)
	}
	if _, ok := ParseSMM2PreparePostCourseRaw([]byte{0, 1}); ok {
		t.Fatal("ParseSMM2PreparePostCourseRaw accepted truncated payload")
	}

	// Upload via 0x42 PreparePostObjectCourse and confirm via 0x1A.
	r := rmc.NewReader(call(t, e, 77, 0x42, rawValid))
	_, info, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	id, _ := info.U64()
	blobs.sizes[SMM2BodyKey(id)] = 0x5c000
	cw := rmc.NewWriter()
	cw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.Bool(true) })
	call(t, e, 77, 0x1A, cw.Bytes())

	if got := mem.courses[id].UploadTimeMS; got != 42789 {
		t.Fatalf("stored UploadTimeMS = %d, want 42789 (must not read +0x68 constant 5)", got)
	}

	// Fetch CourseInfo via GetCourses (0x46) and verify CourseTimeStats.upload_time.
	gw := rmc.NewWriter()
	gw.StructOf(0, func(w *rmc.Writer) {
		w.List(1)
		w.U64(id)
		w.U32(0x1ff)
	})
	gr := rmc.NewReader(call(t, e, 88, 0x46, gw.Bytes()))
	n, _ := gr.ListHeader()
	if n != 1 {
		t.Fatalf("GetCourses returned %d courses, want 1", n)
	}
	_, ci, err := gr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ci.U64()    // data_id
	_, _ = ci.String() // code
	_, _ = ci.U64()    // owner
	_, _ = ci.String() // name
	_, _ = ci.String() // desc
	_, _ = ci.U8()     // style
	_, _ = ci.U8()     // theme
	_, _ = ci.U64()    // upload_time datetime
	_, _ = ci.U8()     // difficulty
	_, _ = ci.U8()     // tag1
	_, _ = ci.U8()     // tag2
	_, _ = ci.U8()     // unk1
	_, _ = ci.U32()    // clear_condition
	_, _ = ci.U16()    // clear_magnitude
	_, _ = ci.U16()    // unk2
	_, _ = ci.QBuffer()
	for range 3 { // play, rating, weekly maps
		m, _ := ci.ListHeader()
		for range m {
			_, _ = ci.U8()
			_, _ = ci.U32()
		}
	}
	_, ts, err := ci.Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ts.U64() // first_clear
	_, _ = ts.U64() // world_record_holder
	_, _ = ts.U32() // world_record
	uploadTime, err := ts.U32()
	if err != nil {
		t.Fatal(err)
	}
	if uploadTime != 42789 {
		t.Fatalf("CourseInfo.CourseTimeStats.upload_time = %d, want 42789", uploadTime)
	}
}

func TestSMM2MultiplayerCourseRatingStatusAndVote(t *testing.T) {
	e, mem, blobs := courseEnv()
	maker := uint64(0x101)
	voter := uint64(0x202)
	id := upload(t, e, blobs, maker, "VS Arena")

	// Unplayed course must advertise multiRatingStatus=1 (rateable in SMM2 v3.0.3 CanRateCourse).
	getStatus := func() (uint32, uint8, uint8) {
		gw := rmc.NewWriter()
		gw.StructOf(0, func(w *rmc.Writer) {
			w.List(1)
			w.U64(id)
			w.U32(0x1ff)
		})
		gr := rmc.NewReader(call(t, e, voter, 0x46, gw.Bytes()))
		if n, _ := gr.ListHeader(); n != 1 {
			t.Fatalf("GetCourses count=%d, want 1", n)
		}
		_, stars, playStatus, ratingStatus := readCourseInfoStatus(t, gr)
		return stars, playStatus, ratingStatus
	}

	if stars, ps, rs := getStatus(); stars != 0 || ps != 0 || rs != 1 {
		t.Fatalf("unplayed status = (stars=%d play=%d rating=%d), want (0, 0, 1)", stars, ps, rs)
	}

	// Normal vote (0) on 0x6A must not mark the course liked or booed.
	vw := rmc.NewWriter()
	vw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(0) })
	call(t, e, voter, 0x6A, vw.Bytes())
	if stars, _, rs := getStatus(); stars != 0 || rs != 1 {
		t.Fatalf("after Normal vote = (stars=%d rating=%d), want (0, 1)", stars, rs)
	}

	// Like (1) on 0x6A (PostRatingInfoBattleModePersonal) records the like and flips ratingStatus to 3.
	vw = rmc.NewWriter()
	vw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(1) })
	call(t, e, voter, 0x6A, vw.Bytes())
	if stars, _, rs := getStatus(); stars != 1 || rs != 3 {
		t.Fatalf("after Like 0x6A = (stars=%d rating=%d), want (1, 3)", stars, rs)
	}

	// Host room tally (0x6B PostRatingInfoBattleModeEntire) with Boo (2) must NOT overwrite host's Like.
	vw = rmc.NewWriter()
	vw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(2) })
	call(t, e, voter, 0x6B, vw.Bytes())
	if stars, _, rs := getStatus(); stars != 1 || rs != 3 {
		t.Fatalf("after Entire 0x6B = (stars=%d rating=%d), want (1, 3) preserved", stars, rs)
	}

	// Another player's Boo (2) on 0x6A marks them booed (ratingStatus=4) without changing stars.
	booer := uint64(0x303)
	vw = rmc.NewWriter()
	vw.StructOf(0, func(w *rmc.Writer) { w.U64(id); w.U8(2) })
	call(t, e, booer, 0x6A, vw.Bytes())
	if mem.courses[id].Stars != 1 {
		t.Fatalf("course stars=%d after Boo, want 1", mem.courses[id].Stars)
	}
	gw := rmc.NewWriter()
	gw.StructOf(0, func(w *rmc.Writer) { w.List(1); w.U64(id); w.U32(0x1ff) })
	gr := rmc.NewReader(call(t, e, booer, 0x46, gw.Bytes()))
	_, _ = gr.ListHeader()
	if _, _, _, rs := readCourseInfoStatus(t, gr); rs != 4 {
		t.Fatalf("booer ratingStatus=%d, want 4", rs)
	}
}

func readCourseTimeStats(t *testing.T, r *rmc.Reader) (firstClear, fastest uint64, recordMS, uploadTimeMS uint32) {
	t.Helper()
	_, ci, err := r.Struct()
	if err != nil {
		t.Fatal(err)
	}
	_, _ = ci.U64()    // data_id
	_, _ = ci.String() // code
	_, _ = ci.U64()    // owner
	_, _ = ci.String() // name
	_, _ = ci.String() // desc
	_, _ = ci.U8()     // style
	_, _ = ci.U8()     // theme
	_, _ = ci.U64()    // upload_time datetime
	_, _ = ci.U8()     // difficulty
	_, _ = ci.U8()     // tag1
	_, _ = ci.U8()     // tag2
	_, _ = ci.U8()     // unk1
	_, _ = ci.U32()    // clear_condition
	_, _ = ci.U16()    // clear_magnitude
	_, _ = ci.U16()    // unk2
	_, _ = ci.QBuffer()
	for range 3 { // play, rating, weekly maps
		m, _ := ci.ListHeader()
		for range m {
			_, _ = ci.U8()
			_, _ = ci.U32()
		}
	}
	_, ts, err := ci.Struct()
	if err != nil {
		t.Fatal(err)
	}
	firstClear, err = ts.U64()
	if err != nil {
		t.Fatal(err)
	}
	fastest, err = ts.U64()
	if err != nil {
		t.Fatal(err)
	}
	recordMS, err = ts.U32()
	if err != nil {
		t.Fatal(err)
	}
	uploadTimeMS, err = ts.U32()
	if err != nil {
		t.Fatal(err)
	}
	if ts.Remaining() != 0 {
		t.Fatalf("CourseTimeStats has %d unread bytes", ts.Remaining())
	}
	return firstClear, fastest, recordMS, uploadTimeMS
}

func TestSMM2CourseTimeStatsSentinel(t *testing.T) {
	e, mem, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "Fresh Level")
	mem.courses[id].UploadTimeMS = 42789

	fetch := func() (uint64, uint64, uint32, uint32) {
		gw := rmc.NewWriter()
		gw.StructOf(0, func(w *rmc.Writer) {
			w.List(1)
			w.U64(id)
			w.U32(0x1ff)
		})
		gr := rmc.NewReader(call(t, e, 88, 0x46, gw.Bytes()))
		if n, _ := gr.ListHeader(); n != 1 {
			t.Fatalf("GetCourses count=%d, want 1", n)
		}
		return readCourseTimeStats(t, gr)
	}

	// Uncleared course must send 0xFFFFFFFF for world_record while keeping upload_time_ms intact.
	fc, wrHolder, wrMS, upMS := fetch()
	if fc != 0 || wrHolder != 0 || wrMS != math.MaxUint32 || upMS != 42789 {
		t.Fatalf("uncleared time_stats = (fc=%d holder=%d wr=%#x up=%d), want (0, 0, 0xffffffff, 42789)", fc, wrHolder, wrMS, upMS)
	}

	// Unknown upload_time_ms stays 0 (not 0xFFFFFFFF), while world_record stays 0xFFFFFFFF.
	mem.courses[id].UploadTimeMS = 0
	_, _, wrMS, upMS = fetch()
	if wrMS != math.MaxUint32 || upMS != 0 {
		t.Fatalf("uncleared zero-upload time_stats = (wr=%#x up=%d), want (0xffffffff, 0)", wrMS, upMS)
	}

	// Cleared course sends its actual world record in milliseconds.
	mem.courses[id].FirstClear = 88
	mem.courses[id].Fastest = 88
	mem.courses[id].RecordMS = 5337
	mem.courses[id].UploadTimeMS = 42789
	fc, wrHolder, wrMS, upMS = fetch()
	if fc != 88 || wrHolder != 88 || wrMS != 5337 || upMS != 42789 {
		t.Fatalf("cleared time_stats = (fc=%d holder=%d wr=%d up=%d), want (88, 88, 5337, 42789)", fc, wrHolder, wrMS, upMS)
	}
}

func TestSMM2EventCoursePersonalBestSentinel(t *testing.T) {
	e, _, _ := courseEnv()
	decodeEventTimes := func(ec SMM2EventCourse) (cleared bool, best1, best2, gold uint32) {
		t.Helper()
		w := rmc.NewWriter()
		writeEventCourseInfo(w, e, ec)
		r := rmc.NewReader(w.Bytes())
		ver, s, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		if ver != 1 {
			t.Fatalf("EventCourseInfo version=%d, want 1", ver)
		}
		_, _ = s.U64()    // data_id
		_, _ = s.String() // name
		_, _ = s.String() // description
		_, _ = s.U8()     // style
		_, _ = s.U8()     // theme
		cleared, err = s.Bool()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.Bool()        // active
		_, _ = s.U64()         // start_time
		_, _, err = s.Struct() // req_get_info
		if err != nil {
			t.Fatal(err)
		}
		n, _ := s.ListHeader() // play stats map
		for range n {
			_, _ = s.U8()
			_, _ = s.U32()
		}
		_, _, err = s.Struct() // UnknownStruct6
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.U8()
		_, _, err = s.Struct() // one-screen thumb
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = s.Struct() // entire thumb
		if err != nil {
			t.Fatal(err)
		}
		_, _ = s.U64() // end_time
		_, _ = s.U8()
		_, _ = s.U32() // clear_condition
		_, _ = s.U16() // clear_magnitude
		_, _ = s.U16()
		best1, err = s.U32()
		if err != nil {
			t.Fatal(err)
		}
		best2, err = s.U32()
		if err != nil {
			t.Fatal(err)
		}
		gold, err = s.U32()
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = s.Struct() // ghost req_get_info
		if err != nil {
			t.Fatal(err)
		}
		if s.Remaining() != 0 {
			t.Fatalf("EventCourseInfo has %d unread bytes", s.Remaining())
		}
		return cleared, best1, best2, gold
	}

	cleared, b1, b2, gold := decodeEventTimes(SMM2EventCourse{DataID: 900001, Name: "Ninji", MedalGoldMS: 15000})
	if cleared || b1 != math.MaxUint32 || b2 != math.MaxUint32 || gold != 15000 {
		t.Fatalf("uncleared event = (cleared=%v b1=%#x b2=%#x gold=%d), want (false, 0xffffffff, 0xffffffff, 15000)", cleared, b1, b2, gold)
	}

	cleared, b1, b2, gold = decodeEventTimes(SMM2EventCourse{DataID: 900001, Name: "Ninji", PersonalBestMS: 14500, MedalGoldMS: 15000})
	if !cleared || b1 != 14500 || b2 != 14500 || gold != 15000 {
		t.Fatalf("cleared event = (cleared=%v b1=%d b2=%d gold=%d), want (true, 14500, 14500, 15000)", cleared, b1, b2, gold)
	}
}

func TestSMM2SuperWorldThumbnailUploadAndValidation(t *testing.T) {
	e, mem, _ := courseEnv()
	id := upload(t, e, &fakeBlobs{sizes: map[string]int64{}}, 77, "World 1-1")

	prepRel := func(ds string, typ, size uint32) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.String(ds)
			p.U32(typ)
			p.U32(size)
			p.U32(0)
			p.U32(0x40)
			p.EmptyList()
		})
		return w.Bytes()
	}

	// SMM2 v3.0.3 (0x14f5940 -> 0x14f5ab4) uploads the 51204-byte (0xc804) Super World
	// thumbnail via PreparePostRelationObject (0x84) with u[0]=15 (0x0f) and ds=<firstCourseID>.
	out := call(t, e, 77, 0x84, prepRel(fmt.Sprint(id), SMM2RelWorldThumbnail, 0xc804))
	_, info, err := rmc.NewReader(out).Struct()
	if err != nil {
		t.Fatalf("decode 0x84 type 15 reply: %v", err)
	}
	objID, err := info.String()
	if err != nil || !strings.HasPrefix(objID, "wm_") || !SMM2ValidWorldThumbnailID(objID) {
		t.Fatalf("type 15 objID=%q err=%v", objID, err)
	}
	if _, err := info.String(); err != nil { // upload URL
		t.Fatalf("upload url: %v", err)
	}
	_, _ = info.ListHeader() // headers
	n, _ := info.ListHeader()
	if n != 2 {
		t.Fatalf("type 15 form fields = %d, want 2", n)
	}
	_, f0, _ := info.Struct()
	k, _ := f0.String()
	v, _ := f0.String()
	wantKey := SMM2WorldThumbnailKey(objID)
	if k != "key" || v != wantKey {
		t.Fatalf("type 15 key field %q=%q want %q", k, v, wantKey)
	}
	if len(mem.courses[id].Rel) != 0 {
		t.Fatalf("Super World thumbnail upload mutated course relations: %v", mem.courses[id].Rel)
	}

	// Legacy type 20 still routes to world/ storage; unauthenticated caller and type 14 fail.
	out20 := call(t, e, 77, 0x84, prepRel("", 20, 4096))
	_, info20, err := rmc.NewReader(out20).Struct()
	if err != nil {
		t.Fatalf("decode 0x84 type 20 reply: %v", err)
	}
	if id20, _ := info20.String(); !strings.HasPrefix(id20, "wm_") {
		t.Fatalf("type 20 objID=%q", id20)
	}
	for _, tc := range []struct {
		pid  uint64
		body []byte
	}{
		{0, prepRel(fmt.Sprint(id), SMM2RelWorldThumbnail, 0xc804)},
		{77, prepRel(fmt.Sprint(id), 14, 0xc804)},
		{77, prepRel(fmt.Sprint(id), SMM2RelWorldThumbnail, smm2RelationMax+1)},
	} {
		if _, _, code := decodeResponse(Dispatch(e, conn(tc.pid), request(ProtoDataStore, 0x84, tc.body))); code != rmc.ResultInvalidArgument {
			t.Fatalf("invalid 0x84 pid=%d got %#x want ResultInvalidArgument", tc.pid, code)
		}
	}

	// RegisterWorldMap (0x9F) accepts the minted wm_ thumbnail ID and rejects path-traversal IDs.
	regWorld := func(thumbID string) []byte {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) {
			p.QBuffer(make([]byte, 0x500))
			p.List(1)
			p.U64(id)
			p.String(thumbID)
			p.U8(1) // worlds (1..8)
			p.U8(0) // planetType (0..7)
			p.U32(3)
		})
		return w.Bytes()
	}
	call(t, e, 77, 0x9F, regWorld(objID))
	for _, bad := range []string{"../course/1.bcd", "wm/evil", "wm.jpg"} {
		if _, _, code := decodeResponse(Dispatch(e, conn(77), request(ProtoDataStore, 0x9F, regWorld(bad)))); code != rmc.ResultInvalidArgument {
			t.Fatalf("0x9F bad thumbID %q got %#x want ResultInvalidArgument", bad, code)
		}
	}
}
