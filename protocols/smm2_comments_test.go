package protocols

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/openpak/switch-nex/rmc"
)

func (m *memBackend) CreateComment(_ context.Context, cm SMM2Comment) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cr := m.courses[cm.Course]
	if cr == nil || cr.Status != SMM2Complete || cm.Player == 0 {
		return ErrInvalidSMM2Result
	}
	cm.Created = time.Now()
	cp := cm
	m.comments = append(m.comments, &cp)
	if cm.Status == SMM2CommentComplete {
		cr.Comments++
	}
	return nil
}

func (m *memBackend) CompleteComment(_ context.Context, owner uint64, commentID string, pictureSize uint32) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cm := range m.comments {
		if cm.ID == commentID && cm.Player == owner && (cm.Status == SMM2CommentPending || cm.Status == SMM2CommentComplete) {
			if cm.Status == SMM2CommentPending {
				if cr := m.courses[cm.Course]; cr != nil {
					cr.Comments++
				}
			}
			cm.Status = SMM2CommentComplete
			if pictureSize > 0 {
				cm.PictureSize = pictureSize
			}
			return true, nil
		}
	}
	return false, nil
}

func (m *memBackend) CommentOwnedBy(_ context.Context, commentID string, player uint64) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cm := range m.comments {
		if cm.ID == commentID && cm.Player == player && (cm.Status == SMM2CommentPending || cm.Status == SMM2CommentComplete) {
			return true, nil
		}
	}
	return false, nil
}

func (m *memBackend) DeleteComment(_ context.Context, caller uint64, commentID string) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, cm := range m.comments {
		if cm.ID != commentID || cm.Status == SMM2CommentDeleted {
			continue
		}
		cr := m.courses[cm.Course]
		if cm.Player != caller && (cr == nil || cr.Owner != caller) {
			return false, nil
		}
		if cm.Status == SMM2CommentComplete && cr != nil && cr.Comments > 0 {
			cr.Comments--
		}
		cm.Status = SMM2CommentDeleted
		return true, nil
	}
	return false, nil
}

func (m *memBackend) ListComments(_ context.Context, course uint64, offset, limit int) ([]SMM2Comment, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	cr := m.courses[course]
	if cr == nil || cr.Status != SMM2Complete {
		return nil, true, nil
	}
	var all []SMM2Comment
	for i := len(m.comments) - 1; i >= 0; i-- {
		cm := m.comments[i]
		if cm.Course == course && cm.Status == SMM2CommentComplete {
			all = append(all, *cm)
		}
	}
	if offset >= len(all) {
		return nil, true, nil
	}
	all = all[offset:]
	reachedEnd := len(all) <= limit
	if len(all) > limit {
		all = all[:limit]
	}
	return all, reachedEnd, nil
}

func writeBaseCommentParam(w *rmc.Writer, courseID uint64, ctxByte uint8, x, y uint16, subworld, face uint8, beaten bool) {
	w.StructOf(0, func(p *rmc.Writer) {
		p.U64(courseID)
		p.U8(ctxByte)
		p.U16(x)
		p.U16(y)
		p.U8(subworld)
		p.U8(face)
		p.U16(0)
		p.Bool(beaten)
		p.QBuffer([]byte{1, 2, 3})
		p.Bool(false)
		p.Bool(true)
	})
}

func readCommentInfo(t *testing.T, r *rmc.Reader) (cm SMM2Comment, picURL string, picDataType uint8, picSize uint32, picFilename string) {
	t.Helper()
	v, c, err := r.Struct()
	if err != nil || v != 0 {
		t.Fatalf("CommentInfo struct header err=%v v=%d", err, v)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	cm.Course, err = c.U64()
	must(err)
	cm.ID, err = c.String()
	must(err)
	cm.Context, err = c.U8()
	must(err)
	cm.Kind, err = c.U8()
	must(err)
	cm.Player, err = c.U64()
	must(err)
	cm.X, err = c.U16()
	must(err)
	cm.Y, err = c.U16()
	must(err)
	cm.IsSubworld, err = c.U8()
	must(err)
	cm.ReactionFace, err = c.U8()
	must(err)
	cm.Meta16, err = c.U16()
	must(err)
	cm.HasBeaten, err = c.Bool()
	must(err)
	cm.Flag12, err = c.Bool()
	must(err)
	_, err = c.U64() // DateTime
	must(err)
	cm.CustomData, err = c.QBuffer()
	must(err)
	cm.Text, err = c.String()
	must(err)
	_, pic, err := c.Struct()
	must(err)
	picURL, err = pic.String()
	must(err)
	picDataType, err = pic.U8()
	must(err)
	picSize, err = pic.U32()
	must(err)
	_, err = pic.Buffer()
	must(err)
	picFilename, err = pic.String()
	must(err)
	if pic.Remaining() != 0 {
		t.Fatalf("CommentPictureReqGetInfoWithoutHeaders unread=%d", pic.Remaining())
	}
	cm.StampID, err = c.U16()
	must(err)
	statusByte, err := c.U8()
	must(err)
	if statusByte != 0 {
		t.Fatalf("CommentInfo status byte %d want 0", statusByte)
	}
	if c.Remaining() != 0 {
		t.Fatalf("CommentInfo unread=%d", c.Remaining())
	}
	return
}

func TestSMM2CommentsFlow(t *testing.T) {
	e, mem, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "Comment Stage")

	// CanPostRatingAndComment grants comment permission + limit map for both non-owner and creator.
	for _, pid := range []uint64{77, 88} {
		w := rmc.NewWriter()
		w.StructOf(0, func(p *rmc.Writer) { p.U64(id); p.U32(7) })
		r := rmc.NewReader(call(t, e, pid, 61, w.Bytes()))
		_, res, err := r.Struct()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = res.U64()
		_, _ = res.Bool()
		_, _ = res.U32()
		_, _ = res.ListHeader()
		canComment, _ := res.Bool()
		reason, _ := res.U32()
		n, _ := res.ListHeader()
		if !canComment || reason != 0 || n != 2 {
			t.Fatalf("pid %d: canComment=%v reason=%d limits=%d", pid, canComment, reason, n)
		}
		for i := range 2 {
			k, _ := res.U8()
			v, _ := res.U32()
			if k != uint8(i) || v != smm2MaxPlayerComms {
				t.Fatalf("pid %d: limit[%d]=%d", pid, k, v)
			}
		}
	}

	// 1. PostCommentText (0x5B) by player 88.
	tw := rmc.NewWriter()
	writeBaseCommentParam(tw, id, 1, 120, 48, 0, 2, true)
	tw.StructOf(0, func(s *rmc.Writer) { s.String("Great level!") })
	textID, err := rmc.NewReader(call(t, e, 88, 0x5B, tw.Bytes())).String()
	if err != nil || !SMM2ValidCommentID(textID) {
		t.Fatalf("PostCommentText id=%q err=%v", textID, err)
	}

	// 2. PostCommentStamp (0x5C) by creator 77.
	sw := rmc.NewWriter()
	writeBaseCommentParam(sw, id, 0, 300, 80, 1, 0, false)
	sw.StructOf(0, func(s *rmc.Writer) { s.U16(7) })
	stampID, err := rmc.NewReader(call(t, e, 77, 0x5C, sw.Bytes())).String()
	if err != nil || !SMM2ValidCommentID(stampID) {
		t.Fatalf("PostCommentStamp id=%q err=%v", stampID, err)
	}

	// 3. Picture comment 3-step upload by player 88: 0x58 -> 0x84 (u[0]=0) -> 0x5A (and idempotent 0x59).
	picParam := func() []byte {
		pw := rmc.NewWriter()
		writeBaseCommentParam(pw, id, 1, 400, 96, 0, 1, true)
		pw.StructOf(0, func(s *rmc.Writer) {
			s.U32(4321)
			s.U32(0x40)
			s.EmptyList()
		})
		return pw.Bytes()
	}()
	pr := rmc.NewReader(call(t, e, 88, 0x58, picParam))
	_, pinfo, err := pr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	picID, _ := pinfo.String()
	if !SMM2ValidCommentID(picID) {
		t.Fatalf("PreparePostObjectCommentPicture id=%q", picID)
	}
	purl, _ := pinfo.String()
	if !strings.HasPrefix(purl, "https://ds.test/nex-smm2/") {
		t.Fatalf("picture upload url=%q", purl)
	}
	blobs.sizes[SMM2CommentPictureKey(picID)] = 4321

	// Pending picture comment must NOT appear in SearchComments yet.
	searchBody := func(cid uint64) []byte { w := rmc.NewWriter(); w.U64(cid); return w.Bytes() }
	sr := rmc.NewReader(call(t, e, 88, 0x5F, searchBody(id)))
	if n, _ := sr.ListHeader(); n != 2 {
		t.Fatalf("pending picture leaked into SearchComments: count=%d", n)
	}

	// Step 2: PreparePostRelationObject (0x84) with u[0]=0 and data_id=picID.
	relW := rmc.NewWriter()
	relW.StructOf(0, func(p *rmc.Writer) {
		p.String(picID)
		p.U32(0)
		p.U32(0x1c200)
		p.U32(0)
		p.U32(0x40)
		p.EmptyList()
	})
	relR := rmc.NewReader(call(t, e, 88, 0x84, relW.Bytes()))
	_, relInfo, err := relR.Struct()
	if err != nil {
		t.Fatal(err)
	}
	relID, _ := relInfo.String()
	if relID != picID+"_rel" {
		t.Fatalf("step 2 relID=%q", relID)
	}
	// Stranger cannot upload step-2 relation for someone else's comment.
	if _, _, code := decodeResponse(Dispatch(e, conn(99), request(ProtoDataStore, 0x84, relW.Bytes()))); code != rmc.ResultDataStoreNotFound {
		t.Fatalf("stranger step-2 got %#x", code)
	}

	// Step 3: CompletePostObjectsCommentPicture (0x5A) and idempotent CompletePostObjectCommentPicture (0x59).
	cw := rmc.NewWriter()
	cw.StructOf(0, func(p *rmc.Writer) {
		p.String(picID)
		p.String(relID)
		p.Raw(picParam)
	})
	call(t, e, 88, 0x5A, cw.Bytes())
	c59 := rmc.NewWriter()
	c59.StructOf(0, func(p *rmc.Writer) { p.String(picID); p.Bool(true) })
	call(t, e, 88, 0x59, c59.Bytes())

	if mem.courses[id].Comments != 3 {
		t.Fatalf("course comment count = %d want 3", mem.courses[id].Comments)
	}

	// SearchComments (0x5F) returns all 3 comments newest first: picture, stamp, text.
	sr = rmc.NewReader(call(t, e, 99, 0x5F, searchBody(id)))
	if n, _ := sr.ListHeader(); n != 3 {
		t.Fatalf("SearchComments count=%d want 3", n)
	}
	cmPic, gotURL, dt, sz, fn := readCommentInfo(t, sr)
	if cmPic.ID != picID || cmPic.Kind != SMM2CommentPicture || gotURL != "https://ds.test/get/"+SMM2CommentPictureKey(picID) || dt != 10 || sz != 4321 || fn != picID {
		t.Fatalf("picture comment mismatch: %+v url=%q dt=%d sz=%d fn=%q", cmPic, gotURL, dt, sz, fn)
	}
	cmStamp, stampURL, _, stampSz, _ := readCommentInfo(t, sr)
	if cmStamp.ID != stampID || cmStamp.Kind != SMM2CommentStamp || cmStamp.StampID != 7 || cmStamp.Player != 77 || stampURL != "" || stampSz != 0 {
		t.Fatalf("stamp comment mismatch: %+v", cmStamp)
	}
	cmText, _, _, _, _ := readCommentInfo(t, sr)
	if cmText.ID != textID || cmText.Kind != SMM2CommentText || cmText.Text != "Great level!" || cmText.X != 120 || cmText.Y != 48 || !cmText.HasBeaten {
		t.Fatalf("text comment mismatch: %+v", cmText)
	}
	if sr.Remaining() != 0 {
		t.Fatalf("SearchComments trailing=%d", sr.Remaining())
	}

	// SearchCommentsInOrder (0x5E) paginates with accurate reachedEnd boolean.
	page := func(off, lim uint32) (int, bool) {
		pw := rmc.NewWriter()
		pw.StructOf(0, func(p *rmc.Writer) {
			p.U64(id)
			p.StructOf(0, func(b *rmc.Writer) { b.U32(off); b.U32(lim) })
		})
		r := rmc.NewReader(call(t, e, 99, 0x5E, pw.Bytes()))
		n, err := r.ListHeader()
		if err != nil {
			t.Fatal(err)
		}
		for range n {
			readCommentInfo(t, r)
		}
		end, err := r.Bool()
		if err != nil || r.Remaining() != 0 {
			t.Fatalf("page trailer err=%v rem=%d", err, r.Remaining())
		}
		return int(n), end
	}
	if n, end := page(0, 2); n != 2 || end {
		t.Fatalf("page(0,2) = %d end=%v want 2 false", n, end)
	}
	if n, end := page(2, 2); n != 1 || !end {
		t.Fatalf("page(2,2) = %d end=%v want 1 true", n, end)
	}

	// DeleteComment (0x5D): stranger rejected, author deletes own, course creator deletes another player's.
	delReq := func(cid string) []byte { w := rmc.NewWriter(); w.String(cid); return w.Bytes() }
	if _, _, code := decodeResponse(Dispatch(e, conn(99), request(ProtoDataStore, 0x5D, delReq(textID)))); code != rmc.ResultDataStoreNotFound {
		t.Fatalf("stranger delete got %#x", code)
	}
	call(t, e, 88, 0x5D, delReq(textID)) // author deletes own
	call(t, e, 77, 0x5D, delReq(picID))  // course creator deletes player 88's comment
	if mem.courses[id].Comments != 1 {
		t.Fatalf("course comment count after deletes = %d want 1", mem.courses[id].Comments)
	}

	// GetReqGetInfoHeadersInfo (0x86) supports relation data type 10 (comment pictures)
	// and returns a non-empty short header (<=7 chars) so SMM2 caches the TTL.
	hr := rmc.NewReader(call(t, e, 88, 0x86, []byte{10}))
	_, hinfo, err := hr.Struct()
	if err != nil {
		t.Fatal(err)
	}
	hn, err := hinfo.ListHeader()
	if err != nil || hn != 1 {
		t.Fatalf("0x86 headers len=%d err=%v want 1", hn, err)
	}
	_, kv, err := hinfo.Struct()
	if err != nil {
		t.Fatal(err)
	}
	hk, err := kv.String()
	if err != nil || hk == "" || len(hk) > 7 {
		t.Fatalf("0x86 header key=%q err=%v (must be 1..7 chars)", hk, err)
	}
	hv, err := kv.String()
	if err != nil || hv == "" {
		t.Fatalf("0x86 header val=%q err=%v", hv, err)
	}
	exp, err := hinfo.U32()
	if err != nil || exp != uint32(smm2URLTTL/time.Second) || hinfo.Remaining() != 0 {
		t.Fatalf("0x86 expiration=%d rem=%d err=%v", exp, hinfo.Remaining(), err)
	}
}
