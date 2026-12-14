package protocols

import (
	"context"
	"errors"
	"testing"

	"github.com/openpak/switch-nex/rmc"
)

func (m *memBackend) History(ctx context.Context, kind SMM2History, pid uint64, offset, limit int) ([]SMM2Course, error) {
	if pid != 88 {
		return nil, errors.New("wrong history player")
	}
	courses, _, err := m.Search(ctx, SMM2Query{Offset: offset, Limit: limit})
	return courses, err
}

func TestSMM2History(t *testing.T) {
	e, _, blobs := courseEnv()
	id := upload(t, e, blobs, 77, "Race")
	for _, kind := range []SMM2History{SMM2Liked, SMM2Played, SMM2FirstClear, SMM2BestTime} {
		personal := kind == SMM2Liked || kind == SMM2Played
		query := func(pid uint64, offset uint32) *rmc.Reader {
			w := rmc.NewWriter()
			w.StructOf(0, func(p *rmc.Writer) {
				if personal {
					p.U32(0)
					p.U32(20)
					p.U64(pid)
				} else {
					p.U64(pid)
					p.U32(0)
					p.StructOf(0, func(b *rmc.Writer) { b.U32(offset); b.U32(20) })
				}
			})
			return rmc.NewReader(call(t, e, 88, uint32(kind), w.Bytes()))
		}
		r := query(88, 0)
		if n, err := r.ListHeader(); err != nil || n != 1 {
			t.Fatalf("%d: expected one course", kind)
		}
		if got, _, _, _, _ := readCourseInfo(t, r); got != id {
			t.Fatal("wrong course")
		}
		if !personal {
			if ok, err := r.Bool(); err != nil || !ok {
				t.Fatal("missing record trailer")
			}
		}
		if r.Remaining() != 0 {
			t.Fatal("unexpected response data")
		}
		if personal {
			if n, err := query(99, 0).ListHeader(); n != 0 || err != nil {
				t.Fatal("leaked personal history")
			}
		} else if n, err := query(88, 1).ListHeader(); n != 0 || err != nil {
			t.Fatal("offset ignored")
		}
		if _, _, code := decodeResponse(Dispatch(e, conn(88), request(ProtoDataStore, uint32(kind), nil))); code != rmc.ResultInvalidArgument {
			t.Fatalf("invalid request %#x", code)
		}
	}
}
