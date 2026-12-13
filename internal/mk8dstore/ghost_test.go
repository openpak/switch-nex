package mk8dstore

import (
	"encoding/binary"
	"testing"
)

func TestReplayBoards(t *testing.T) {
	seen := map[int]bool{}
	b := make([]byte, headerSize)
	b[0x384], b[0x385] = 2, 14
	binary.LittleEndian.PutUint16(b[0x386:], 729)
	for _, start := range []int{16, 75} {
		for track := start; track < start+48; track++ {
			for cc := 2; cc <= 3; cc++ {
				b[60], b[460] = byte(cc), byte(track)
				v := decodeReplay(b)
				if seen[v.board] || v.board < 0 || v.board >= 192 || v.ms != 134729 || (track == 105 && v.board != 188+cc-2) {
					t.Fatal(track, cc, v)
				}
				seen[v.board] = true
			}
		}
	}
	for _, i := range []int{60, 460, 0x385} {
		old := b[i]
		b[i] = 255
		if decodeReplay(b).board != unassigned {
			t.Fatal(i)
		}
		b[i] = old
	}
	if decodeReplay(b[:200]).board != unassigned {
		t.Fatal("short header")
	}
}
