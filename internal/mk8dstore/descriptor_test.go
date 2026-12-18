package mk8dstore

import (
	"bytes"
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/openpak/switch-nex/rmc"
)

func chunk(id uint8, data []byte) []byte {
	return append([]byte{id, byte(len(data) >> 8), byte(len(data))}, data...)
}

func utf16be(s string) []byte {
	var b []byte
	for _, u := range utf16.Encode([]rune(s)) {
		b = binary.BigEndian.AppendUint16(b, u)
	}
	return b
}

func TestParseMetadataNameAndDescription(t *testing.T) {
	meta := []byte{0x5a, 0x5a}
	meta = append(meta, chunk(2, utf16be("Mushroom Cup Cup"))...)
	meta = append(meta, chunk(4, utf16be("race fast"))...)
	meta = append(meta, 255)
	name, desc := parseMetadata(meta)
	if name != "Mushroom Cup Cup" || desc != "race fast" {
		t.Fatalf("%q %q", name, desc)
	}
	for _, bad := range [][]byte{
		nil,
		{1, 2, 3},
		{0x5a, 0x5a, 2, 0xFF, 0xFF},
		append(append([]byte(nil), meta...), 0x00), // trailing garbage after 0xff
		meta[:len(meta)-1],                         // missing 0xff terminator
		{0x5a, 0x5a, 0, 2, 0, 1, 2, 0xff},          // revision chunk len != 1 (LE)
		{0x5a, 0x5a, 3, 0, 2, 1, 2, 0xff},          // icon chunk len != 1 (BE)
	} {
		if n, d := parseMetadata(bad); n != "" || d != "" {
			t.Fatalf("garbage parsed (%x): %q %q", bad, n, d)
		}
	}
}

func TestEncodeTournamentMetadataLittleEndian(t *testing.T) {
	d := Descriptor{
		Revision:    1,
		Version:     0x01020304,
		Name:        "Hi",
		IconType:    7,
		Description: "Ok",
		RepeatType:  0x11223344,
		GamesetNum:  12,
		BattleTime:  180,
		UpdateDate:  20261219,
	}
	meta := EncodeTournamentMetadata(d)
	if len(meta) < 3 || meta[0] != 0x5a || meta[1] != 0x5a || meta[len(meta)-1] != 0xff {
		t.Fatalf("bad framing: %x", meta)
	}
	// Chunk 0 (revision): id=0, len=1 LE [01 00], val=01.
	if !bytes.Equal(meta[2:6], []byte{0x00, 0x01, 0x00, 0x01}) {
		t.Fatalf("chunk 0 = %x, want 00010001", meta[2:6])
	}
	// Chunk 2 (name): id=2, len=6 LE [06 00], UTF-16LE "Hi\0".
	if !bytes.Equal(meta[6:15], []byte{0x02, 0x06, 0x00, 'H', 0x00, 'i', 0x00, 0x00, 0x00}) {
		t.Fatalf("chunk 2 = %x, want 020600480069000000", meta[6:15])
	}
	// Verify exact chunk order (0, 2, 4, 5, 6, 7, 8, 3, 9, 10, 11, 1) and empty 7/8/10.
	var ids []byte
	for p := 2; p < len(meta)-1; {
		id := meta[p]
		sz := int(binary.LittleEndian.Uint16(meta[p+1:]))
		ids = append(ids, id)
		if (id == 7 || id == 8 || id == 10) && !bytes.Equal(meta[p+3:p+3+sz], []byte{0x00, 0x00}) {
			t.Fatalf("chunk %d = %x, want 0000", id, meta[p+3:p+3+sz])
		}
		if id == 1 && !bytes.Equal(meta[p:p+7], []byte{0x01, 0x04, 0x00, 0x04, 0x03, 0x02, 0x01}) {
			t.Fatalf("chunk 1 = %x, want 01040004030201", meta[p:p+7])
		}
		p += 3 + sz
	}
	wantIDs := []byte{0, 2, 4, 5, 6, 7, 8, 3, 9, 10, 11, 1}
	if !bytes.Equal(ids, wantIDs) {
		t.Fatalf("chunk order = %v, want %v", ids, wantIDs)
	}
	if _, ok := parseTournamentMetaOrder(meta, binary.LittleEndian); !ok {
		t.Fatal("LE metadata rejected by LE parser")
	}
	if _, ok := parseTournamentMetaOrder(meta, binary.BigEndian); ok {
		t.Fatal("LE metadata accepted by BE parser")
	}
}

func TestParseDescriptorGarbage(t *testing.T) {
	if d := ParseDescriptor([]byte{1, 2}); d.Name != "" || d.Attributes == nil {
		t.Fatalf("%+v", d)
	}
}

func TestEncodeAndParseTournamentDescriptorRoundTrip(t *testing.T) {
	start := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	in := Descriptor{
		Name:         "Weekend Cup DX",
		Description:  "150cc All Items",
		Code:         "123456789012",
		CommunityID:  987654321,
		Attributes:   []int64{1, 0, 0, 1, 2},
		StartDaytime: 60120,
		EndDaytime:   72340,
		StartTime:    1000,
		EndTime:      2200,
		Start:        &start,
		End:          &end,
		Revision:     1,
		Version:      2,
		IconType:     5,
		RepeatType:   1,
		GamesetNum:   12,
		RedTeam:      "Fire",
		BlueTeam:     "Ice",
		BattleTime:   180,
		UpdateDate:   20261219,
	}
	blob := EncodeSimpleSearchObject(77, 1, in)
	got := ParseDescriptor(blob)
	if got.ID != 77 || got.Owner != 1 || got.Name != in.Name || got.Description != in.Description ||
		got.Code != in.Code || got.CommunityID != in.CommunityID || len(got.Attributes) != 5 ||
		got.StartDaytime != in.StartDaytime || got.EndDaytime != in.EndDaytime ||
		got.StartTime != in.StartTime || got.EndTime != in.EndTime ||
		got.Revision != in.Revision || got.Version != in.Version || got.UpdateDate != in.UpdateDate ||
		got.IconType != in.IconType || got.RepeatType != in.RepeatType || got.GamesetNum != in.GamesetNum ||
		got.RedTeam != in.RedTeam || got.BlueTeam != in.BlueTeam || got.BattleTime != in.BattleTime ||
		got.Start == nil || !got.Start.Equal(start) || got.End == nil || !got.End.Equal(end) {
		t.Fatalf("round-trip mismatch: %+v", got)
	}
}

// The body endpoint streams the ghost from object storage; here S3 is a stub.
func TestBlobsFetch(t *testing.T) {
	s3 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/nex-mk8d/ghost/") || r.URL.Query().Get("X-Amz-Signature") == "" {
			http.Error(w, "no", 403)
			return
		}
		w.Write([]byte("ghost-bytes"))
	}))
	defer s3.Close()
	b := NewBlobs(S3Config{Endpoint: s3.URL, PublicURL: "http://pub", Bucket: "nex-mk8d", Access: "a", Secret: "s"})
	if got, ok := b.Fetch("ghost/1.bin", 1<<20); !ok || string(got) != "ghost-bytes" {
		t.Fatalf("%q %v", got, ok)
	}
	if got, _ := b.Fetch("ghost/1.bin", 5); string(got) != "ghost" {
		t.Fatalf("limit not applied: %q", got)
	}
}

func encodeTournamentMetadataBE(d Descriptor) []byte {
	encStr := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.BigEndian.AppendUint16(b, u)
		}
		return append(b, 0, 0)
	}
	u32 := func(v uint32) []byte {
		return binary.BigEndian.AppendUint32(nil, v)
	}
	blob := []byte{0x5a, 0x5a}
	add := func(id byte, data []byte) {
		blob = append(blob, id)
		blob = binary.BigEndian.AppendUint16(blob, uint16(len(data)))
		blob = append(blob, data...)
	}
	add(0, []byte{d.Revision})
	add(1, u32(d.Version))
	add(2, encStr(d.Name))
	add(3, []byte{d.IconType})
	add(4, encStr(d.Description))
	add(5, u32(d.RepeatType))
	add(6, u32(d.GamesetNum))
	if d.RedTeam != "" {
		add(7, encStr(d.RedTeam))
	}
	if d.BlueTeam != "" {
		add(8, encStr(d.BlueTeam))
	}
	add(9, u32(d.BattleTime))
	add(11, u32(d.UpdateDate))
	return append(blob, 0xff)
}

func encodeSimpleSearchObjectBE(id uint32, owner uint64, d Descriptor, tail []byte) []byte {
	w := rmc.NewWriter()
	w.U32(id)
	w.U64(owner)
	w.List(len(d.Attributes))
	for _, a := range d.Attributes {
		w.U32(uint32(a))
	}
	w.QBuffer(encodeTournamentMetadataBE(d))
	w.U32(d.CommunityID)
	w.String(d.Code)
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(d.StartDaytime)
		w.U32(d.EndDaytime)
		w.U32(d.StartTime)
		w.U32(d.EndTime)
		w.U64(packDateTime(d.Start))
		w.U64(packDateTime(d.End))
	})
	return append(w.Bytes(), tail...)
}

func TestOfficialCupV1Tail(t *testing.T) {
	blob := EncodeSimpleSearchObject(7, 1, Descriptor{Name: "Cup"})
	if _, _, n := parseDescriptor(blob); n != 12 {
		t.Fatalf("v1 trailing bytes = %d", n)
	}
	legacy := blob[:len(blob)-12]
	if string(officialCupBlob(1, legacy)) != string(blob) {
		t.Fatal("missing v1 fields")
	}
	blob[len(blob)-1] = 7
	for _, b := range [][]byte{blob, legacy[:len(legacy)-1], blob[:len(blob)-1]} {
		if string(officialCupBlob(1, b)) != string(b) {
			t.Fatal("changed unrelated payload")
		}
	}
	if len(officialCupBlob(0, legacy)) != len(legacy) {
		t.Fatal("changed v0")
	}
}

func TestOfficialCupBlobRepairsLegacyBEMetadata(t *testing.T) {
	start := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	in := Descriptor{
		Name:         "Weekend Cup DX",
		Description:  "150cc All Items",
		Code:         "901110897879",
		CommunityID:  987654321,
		Attributes:   []int64{1, 0, 0, 1, 2},
		StartDaytime: 60120,
		EndDaytime:   72340,
		StartTime:    1000,
		EndTime:      2200,
		Start:        &start,
		End:          &end,
		Revision:     1,
		Version:      2,
		IconType:     5,
		RepeatType:   1,
		GamesetNum:   12,
		RedTeam:      "Fire",
		BlueTeam:     "Ice",
		BattleTime:   180,
		UpdateDate:   20261219,
	}
	liveliness := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}

	// v1 with non-zero liveliness and legacy BE metadata.
	beV1 := encodeSimpleSearchObjectBE(900001, 42, in, liveliness)
	repaired := officialCupBlob(1, beV1)
	got, meta, trailing := parseDescriptor(repaired)
	if trailing != 12 {
		t.Fatalf("repaired v1 trailing = %d, want 12", trailing)
	}
	if _, ok := parseTournamentMetaOrder(meta, binary.LittleEndian); !ok {
		t.Fatal("repaired metadata is not valid LE")
	}
	if !bytes.Equal(repaired[len(repaired)-12:], liveliness) {
		t.Fatalf("liveliness = %x, want %x", repaired[len(repaired)-12:], liveliness)
	}
	if got.ID != 900001 || got.Owner != 42 || got.Name != in.Name || got.Description != in.Description ||
		got.Code != in.Code || got.CommunityID != in.CommunityID || len(got.Attributes) != len(in.Attributes) ||
		got.StartDaytime != in.StartDaytime || got.EndDaytime != in.EndDaytime ||
		got.StartTime != in.StartTime || got.EndTime != in.EndTime ||
		got.Revision != in.Revision || got.Version != in.Version || got.IconType != in.IconType ||
		got.RepeatType != in.RepeatType || got.GamesetNum != in.GamesetNum ||
		got.RedTeam != in.RedTeam || got.BlueTeam != in.BlueTeam ||
		got.BattleTime != in.BattleTime || got.UpdateDate != in.UpdateDate ||
		got.Start == nil || !got.Start.Equal(start) || got.End == nil || !got.End.Equal(end) {
		t.Fatalf("repaired descriptor mismatch: %+v", got)
	}

	// v1 missing trailing liveliness bytes + legacy BE metadata.
	beV1Short := encodeSimpleSearchObjectBE(900002, 1, in, nil)
	repairedShort := officialCupBlob(1, beV1Short)
	wantShort := EncodeSimpleSearchObject(900002, 1, in)
	if !bytes.Equal(repairedShort, wantShort) {
		t.Fatalf("repaired short v1 mismatch: len %d vs %d", len(repairedShort), len(wantShort))
	}

	// v0 without tail + legacy BE metadata keeps v0 length (no liveliness appended).
	repairedV0 := officialCupBlob(0, beV1Short)
	if _, metaV0, n := parseDescriptor(repairedV0); n != 0 {
		t.Fatalf("repaired v0 trailing = %d, want 0", n)
	} else if _, ok := parseTournamentMetaOrder(metaV0, binary.LittleEndian); !ok {
		t.Fatal("repaired v0 metadata is not valid LE")
	}
}

func TestEncodeTournamentMetadataPreservesZeroVersion(t *testing.T) {
	meta := EncodeTournamentMetadata(Descriptor{Revision: 0x6a, Version: 0, Name: "A"})
	if !bytes.Equal(meta[2:6], []byte{0x00, 0x01, 0x00, 0x6a}) {
		t.Fatalf("chunk 0 = %x, want 0001006a", meta[2:6])
	}
	if !bytes.Equal(meta[len(meta)-8:len(meta)-1], []byte{0x01, 0x04, 0x00, 0x00, 0x00, 0x00, 0x00}) {
		t.Fatalf("chunk 1 = %x, want 01040000000000", meta[len(meta)-8:len(meta)-1])
	}
	tm, ok := parseTournamentMetaOrder(meta, binary.LittleEndian)
	if !ok || tm.Revision != 0x6a || tm.Version != 0 || tm.Name != "A" {
		t.Fatalf("parsed=%+v ok=%v", tm, ok)
	}
}

func TestEnsureTournamentCodeSplicesAndPreservesRawBytes(t *testing.T) {
	// Include an unknown chunk (0x0f) in raw metadata to prove it is never re-encoded.
	rawMeta := append([]byte{0x5a, 0x5a},
		0x00, 0x01, 0x00, 0x6a,
		0x0f, 0x03, 0x00, 0xde, 0xad, 0xbe,
		0xff,
	)
	tail := []byte{0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99, 0xaa, 0xbb, 0xcc}
	build := func(writeCode func(*rmc.Writer)) []byte {
		w := rmc.NewWriter()
		w.U32(42)
		w.U64(9001)
		w.List(3)
		w.U32(1)
		w.U32(3)
		w.U32(1)
		w.QBuffer(rawMeta)
		w.U32(777)
		writeCode(w)
		w.StructOf(0, func(w *rmc.Writer) {
			w.U32(0)
			w.U32(395616)
			w.U32(0)
			w.U32(4800)
			w.U64(uint64(2026)<<26 | 12<<22 | 18<<17)
			w.U64(uint64(2026)<<26 | 12<<22 | 20<<17)
		})
		return append(w.Bytes(), tail...)
	}

	for _, tc := range []struct {
		name      string
		writeCode func(*rmc.Writer)
	}{
		{"empty_nul", func(w *rmc.Writer) { w.String("") }},
		{"empty_zero", func(w *rmc.Writer) { w.StringEmptyZero("") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			orig := build(tc.writeCode)
			snap := append([]byte(nil), orig...)
			d, out := ensureTournamentCode(42, orig)
			if !bytes.Equal(orig, snap) {
				t.Fatal("input slice was mutated")
			}
			if d.Code != "101000000042" || !is12Digits(d.Code) || strings.HasPrefix(d.Code, "901") {
				t.Fatalf("code = %q, want 101000000042", d.Code)
			}
			got, gotMeta, trailing := parseDescriptor(out)
			if got.ID != 42 || got.Owner != 9001 || got.CommunityID != 777 || got.Code != "101000000042" {
				t.Fatalf("parsed descriptor = %+v", got)
			}
			if got.EndDaytime != 395616 || got.EndTime != 4800 || len(got.Attributes) != 3 {
				t.Fatalf("schedule/attrs = %+v", got)
			}
			if !bytes.Equal(gotMeta, rawMeta) {
				t.Fatalf("meta = %x, want %x", gotMeta, rawMeta)
			}
			if trailing != len(tail) || !bytes.Equal(out[len(out)-trailing:], tail) {
				t.Fatalf("trailing = %d (%x), want %x", trailing, out[len(out)-trailing:], tail)
			}
		})
	}

	// Non-empty code stays untouched.
	existing := build(func(w *rmc.Writer) { w.String("901123456789") })
	if d, out := ensureTournamentCode(42, existing); d.Code != "901123456789" || !bytes.Equal(out, existing) {
		t.Fatalf("existing code changed: %q", d.Code)
	}

	// Truncated or opaque payloads stay untouched.
	for _, bad := range [][]byte{[]byte("t"), existing[:12], existing[:len(existing)-16]} {
		if _, out := ensureTournamentCode(42, bad); !bytes.Equal(out, bad) {
			t.Fatalf("truncated blob (%d bytes) modified", len(bad))
		}
	}
}
