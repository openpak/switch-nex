package mk8dstore

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf16"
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
	for _, bad := range [][]byte{nil, {1, 2, 3}, {0x5a, 0x5a, 2, 0xFF, 0xFF}} {
		if n, d := parseMetadata(bad); n != "" || d != "" {
			t.Fatalf("garbage parsed: %q %q", n, d)
		}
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

func TestOfficialCupV1Tail(t *testing.T) {
	blob := EncodeSimpleSearchObject(7, 1, Descriptor{Name: "Cup"})
	if _, n := parseDescriptor(blob); n != 12 {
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
