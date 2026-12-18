package mk8dstore

import (
	"encoding/binary"
	"fmt"
	"time"
	"unicode/utf16"

	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/rmc"
)

// Descriptor is what the site shows of a tournament, read best-effort from a
// SimpleSearchObject (NintendoClients wiki, "Matchmake Extension Protocol
// (MK8D)") and packed back into SimpleSearchObject + 0x5a5a metadata when
// publishing official Weekend Cups. A descriptor that does not parse leaves
// the fields empty; the raw blob is always stored.
type Descriptor struct {
	ID                       uint32
	Owner                    uint64
	Name, Description, Code  string
	CommunityID              uint32
	Attributes               []int64
	StartDaytime, EndDaytime uint32
	StartTime, EndTime       uint32
	Start, End               *time.Time
	Revision                 uint8
	Version                  uint32
	IconType                 uint8
	RepeatType               uint32
	GamesetNum               uint32
	RedTeam, BlueTeam        string
	BattleTime, UpdateDate   uint32
}

type tournamentMeta struct {
	Revision   uint8
	Version    uint32
	Name       string
	IconType   uint8
	Desc       string
	RepeatType uint32
	GamesetNum uint32
	RedTeam    string
	BlueTeam   string
	BattleTime uint32
	UpdateDate uint32
}

// maxTournamentMetaBytes is MK8DX's 512-byte buffer limit for the 0x5a5a
// ChunkData metadata inside SimpleSearchObject.Metadata.
const maxTournamentMetaBytes = 0x200

// ParseDescriptor reads the structure contents (no header) of a SimpleSearchObject.
func ParseDescriptor(blob []byte) Descriptor {
	d, _, _ := parseDescriptor(blob)
	return d
}

// trailing is -1 until the complete base structure has been consumed.
func parseDescriptor(blob []byte) (d Descriptor, meta []byte, trailing int) {
	d, meta, _, _, trailing = parseDescriptorSpan(blob)
	return
}

func parseDescriptorSpan(blob []byte) (d Descriptor, meta []byte, codeStart, codeEnd, trailing int) {
	trailing = -1
	d.Attributes = []int64{}
	r := rmc.NewReader(blob)
	var err error
	if d.ID, err = r.U32(); err != nil { // object id
		return
	}
	if d.Owner, err = r.U64(); err != nil { // owner
		return
	}
	n, err := r.ListHeader()
	if err != nil || n > 64 {
		return
	}
	for range n {
		v, err := r.U32()
		if err != nil {
			return
		}
		d.Attributes = append(d.Attributes, int64(v))
	}
	if meta, err = r.QBuffer(); err != nil {
		return
	}
	tm := parseTournamentMeta(meta)
	d.Name, d.Description = tm.Name, tm.Desc
	d.Revision, d.Version, d.IconType = tm.Revision, tm.Version, tm.IconType
	d.RepeatType, d.GamesetNum = tm.RepeatType, tm.GamesetNum
	d.RedTeam, d.BlueTeam = tm.RedTeam, tm.BlueTeam
	d.BattleTime, d.UpdateDate = tm.BattleTime, tm.UpdateDate
	if d.CommunityID, err = r.U32(); err != nil {
		return
	}
	codeStart = len(blob) - r.Remaining()
	if d.Code, err = r.String(); err != nil {
		return
	}
	codeEnd = len(blob) - r.Remaining()
	_, dt, err := r.Struct()
	if err != nil {
		return
	}
	if d.StartDaytime, err = dt.U32(); err != nil {
		return
	}
	if d.EndDaytime, err = dt.U32(); err != nil {
		return
	}
	if d.StartTime, err = dt.U32(); err != nil {
		return
	}
	if d.EndTime, err = dt.U32(); err != nil {
		return
	}
	if v, err := dt.U64(); err == nil {
		d.Start = unpackDateTime(v)
	}
	if v, err := dt.U64(); err == nil {
		d.End = unpackDateTime(v)
		if dt.Remaining() == 0 {
			trailing = r.Remaining()
		}
	}
	return
}

func unpackDateTime(v uint64) *time.Time {
	if v == 0 {
		return nil
	}
	t := switchnex.ParseDateTime(v)
	if t.IsZero() {
		return nil
	}
	return &t
}

func packDateTime(t *time.Time) uint64 {
	if t == nil || t.IsZero() {
		return 0
	}
	return switchnex.MakeDateTime(t.UTC())
}

// EncodeTournamentMetadata packs d's title/rules metadata into MK8DX's 0x5a5a
// little-endian ChunkData format (u16 chunk lengths, u32 fields, UTF-16LE
// strings, terminated by 0xff).
func EncodeTournamentMetadata(d Descriptor) []byte {
	encStr := func(s string) []byte {
		var b []byte
		for _, u := range utf16.Encode([]rune(s)) {
			b = binary.LittleEndian.AppendUint16(b, u)
		}
		return append(b, 0, 0)
	}
	u32 := func(v uint32) []byte {
		return binary.LittleEndian.AppendUint32(nil, v)
	}
	blob := []byte{0x5a, 0x5a}
	chunk := func(id byte, data []byte) {
		blob = append(blob, id)
		blob = binary.LittleEndian.AppendUint16(blob, uint16(len(data)))
		blob = append(blob, data...)
	}
	chunk(0, []byte{d.Revision})
	chunk(1, u32(d.Version))
	chunk(2, encStr(d.Name))
	chunk(3, []byte{d.IconType})
	chunk(4, encStr(d.Description))
	chunk(5, u32(d.RepeatType))
	chunk(6, u32(d.GamesetNum))
	if d.RedTeam != "" {
		chunk(7, encStr(d.RedTeam))
	}
	if d.BlueTeam != "" {
		chunk(8, encStr(d.BlueTeam))
	}
	chunk(9, u32(d.BattleTime))
	chunk(11, u32(d.UpdateDate))
	return append(blob, 0xff)
}

// EncodeSimpleSearchObject builds the wire contents (no outer structure header)
// of a SimpleSearchObject descriptor for id and owner.
func EncodeSimpleSearchObject(id uint32, owner uint64, d Descriptor) []byte {
	w := rmc.NewWriter()
	w.U32(id)
	w.U64(owner)
	attrs := d.Attributes
	if len(attrs) > 64 {
		attrs = attrs[:64]
	}
	w.List(len(attrs))
	for _, a := range attrs {
		w.U32(uint32(a))
	}
	w.QBuffer(EncodeTournamentMetadata(d))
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
	// SimpleSearchObject v1 adds the liveliness rate and its last update.
	w.U32(0)
	w.U64(0)
	return w.Bytes()
}

// Earlier official cups were stored as v1 with only the v0 fields and/or with
// legacy big-endian 0x5a5a metadata. Repair those shapes on read without
// rewriting stored rows or player-created tournaments.
func officialCupBlob(version uint8, blob []byte) []byte {
	d, meta, trailing := parseDescriptor(blob)
	if trailing < 0 {
		return blob
	}
	if version == 1 && trailing == 0 {
		blob = append(blob[:len(blob):len(blob)], make([]byte, 12)...)
		trailing = 12
	}
	if _, ok := parseTournamentMetaOrder(meta, binary.LittleEndian); !ok {
		if _, ok := parseTournamentMetaOrder(meta, binary.BigEndian); ok {
			re := EncodeSimpleSearchObject(d.ID, d.Owner, d)
			// EncodeSimpleSearchObject appends 12 trailing v1 liveliness bytes;
			// keep the exact trailing bytes from blob (including padded zeros).
			tail := blob[len(blob)-trailing:]
			blob = append(re[:len(re)-12], tail...)
		}
	}
	return blob
}

// deterministicPlayerCode derives a 12-digit community code for a
// player-created tournament using prefix 101 so it never collides with
// official cup codes (prefix 901).
func deterministicPlayerCode(id uint32) string {
	return fmt.Sprintf("101%09d", uint64(id)%1_000_000_000)
}

// ensureTournamentCode assigns a deterministic 12-digit community_code when
// blob is a complete SimpleSearchObject with an empty code, splicing the new
// NEX string in place so raw metadata, schedule bytes, and trailing bytes are
// preserved byte-for-byte.
func ensureTournamentCode(id uint32, blob []byte) (Descriptor, []byte) {
	d, _, codeStart, codeEnd, trailing := parseDescriptorSpan(blob)
	if trailing < 0 || d.Code != "" {
		return d, blob
	}
	code := deterministicPlayerCode(id)
	w := rmc.NewWriter()
	w.String(code)
	enc := w.Bytes()
	out := make([]byte, 0, len(blob)-(codeEnd-codeStart)+len(enc))
	out = append(out, blob[:codeStart]...)
	out = append(out, enc...)
	out = append(out, blob[codeEnd:]...)
	d.Code = code
	return d, out
}

// parseMetadata reads the game's 0x5a5a ChunkData metadata blob: little-endian
// on Switch (magic 0x5a5a, then id:u8 size:u16 LE data until id 0xff), with
// chunk 2 the name and chunk 4 the description as UTF-16LE. Falls back to
// big-endian when reading legacy stored official cups. A blob that does not
// parse yields "".
func parseMetadata(data []byte) (name, desc string) {
	tm := parseTournamentMeta(data)
	return tm.Name, tm.Desc
}

func parseTournamentMeta(data []byte) tournamentMeta {
	if tm, ok := parseTournamentMetaOrder(data, binary.LittleEndian); ok {
		return tm
	}
	if tm, ok := parseTournamentMetaOrder(data, binary.BigEndian); ok {
		return tm
	}
	return tournamentMeta{}
}

func parseTournamentMetaOrder(data []byte, order binary.ByteOrder) (tournamentMeta, bool) {
	if len(data) < 3 || data[0] != 0x5a || data[1] != 0x5a {
		return tournamentMeta{}, false
	}
	chunks := map[uint8][]byte{}
	p := 2
	terminated := false
	for p < len(data) {
		id := data[p]
		p++
		if id == 0xff {
			terminated = true
			break
		}
		if p+2 > len(data) {
			return tournamentMeta{}, false
		}
		size := int(order.Uint16(data[p:]))
		p += 2
		if p+size > len(data) {
			return tournamentMeta{}, false
		}
		// Revision (0) and icon (3) are single bytes; checking length == 1
		// distinguishes LE [0x01, 0x00] from legacy BE [0x00, 0x01].
		if (id == 0 || id == 3) && size != 1 {
			return tournamentMeta{}, false
		}
		chunks[id] = data[p : p+size]
		p += size
	}
	if !terminated || p != len(data) {
		return tournamentMeta{}, false
	}
	str := func(b []byte) string {
		u := make([]uint16, 0, len(b)/2)
		for i := 0; i+1 < len(b); i += 2 {
			v := order.Uint16(b[i:])
			if v == 0 {
				break
			}
			u = append(u, v)
		}
		return string(utf16.Decode(u))
	}
	u32 := func(b []byte) uint32 {
		if len(b) >= 4 {
			return order.Uint32(b)
		}
		return 0
	}
	var tm tournamentMeta
	if b := chunks[0]; len(b) == 1 {
		tm.Revision = b[0]
	}
	tm.Version = u32(chunks[1])
	tm.Name = str(chunks[2])
	if b := chunks[3]; len(b) == 1 {
		tm.IconType = b[0]
	}
	tm.Desc = str(chunks[4])
	tm.RepeatType = u32(chunks[5])
	tm.GamesetNum = u32(chunks[6])
	tm.RedTeam = str(chunks[7])
	tm.BlueTeam = str(chunks[8])
	tm.BattleTime = u32(chunks[9])
	tm.UpdateDate = u32(chunks[11])
	return tm, true
}
