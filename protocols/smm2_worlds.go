package protocols

import (
	"context"
	"errors"
	"fmt"
	"strings"

	emit "github.com/openpak/rewards-emit"
	switchnex "github.com/openpak/switch-nex"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/rmc"
)

// SMM2ValidWorldThumbnailID reports whether id is a safe Super World thumbnail
// object ID (such as "wm_<16 hex>" minted by PreparePostRelationObject type 15).
func SMM2ValidWorldThumbnailID(id string) bool {
	if len(id) == 0 || len(id) > 64 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		ok := c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func writeSMM2WorldMapInfo(w *rmc.Writer, env *Env, wm SMM2WorldMap) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(wm.ID)
		w.U64(wm.Owner)
		w.QBuffer(wm.MapData)
		w.StructOf(0, func(t *rmc.Writer) {
			url := ""
			fn := ""
			sz := wm.ThumbnailSize
			if wm.ThumbnailID != "" && env.SMM2Blobs != nil {
				url = env.SMM2Blobs.GetURL(SMM2WorldThumbnailKey(wm.ThumbnailID), smm2URLTTL)
				fn = wm.ThumbnailID + ".jpg"
			}
			t.String(url)
			t.U8(2) // thumbnail data type
			t.U32(sz)
			t.Buffer(nil)
			t.String(fn)
		})
		w.U8(wm.Worlds)
		w.U8(wm.Levels)
		w.U8(wm.PlanetType)
		w.U64(switchnex.MakeDateTime(wm.Created))
		w.List(len(wm.CourseIDs))
		for _, cid := range wm.CourseIDs {
			w.U64(cid)
		}
		u8u32Map(w, wm.NinjiCounts[0], wm.NinjiCounts[1])
		w.U32(wm.Unk5)
		w.U8(0)
		w.U8(0)
	})
}

func writeSMM2WorldProgressInfo(w *rmc.Writer, p SMM2WorldProgress) {
	// Verified from SMM2 3.0.3 @ 0x5f7450:
	// Struct(v0) { string id, u8 b1, u8 b2, u8 b3, u32 u32_1, u8 b4, u8 b5, u8 b6, u64 u64_1, u64 u64_2, qbuffer data, u32 u32_2 }
	w.StructOf(0, func(w *rmc.Writer) {
		w.String(p.WorldID)
		w.U8(p.B1)
		w.U8(p.B2)
		w.U8(p.B3)
		w.U32(p.U32_1)
		w.U8(p.B4)
		w.U8(p.B5)
		w.U8(p.B6)
		w.U64(p.U64_1)
		w.U64(p.U64_2)
		w.QBuffer(p.ProgressData)
		w.U32(p.U32_2)
	})
}

func smm2WorldMethods(ctx context.Context, env *Env, c *prudplite.Connection, msg *rmc.RMCMessage, r *rmc.Reader) ([]byte, bool) {
	full, hasFull := env.SMM2.(SMM2FullBackend)
	switch msg.MethodID {
	case 0x9F: // 159 RegisterWorldMap(RegisterWorldMapParam) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		mapData, err := p.QBuffer()
		if err != nil || len(mapData) > 64<<10 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		courseIDs, err := readPIDList(p)
		if err != nil || len(courseIDs) == 0 || len(courseIDs) > 40 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		thumbID, err := p.String()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		worlds, err := p.U8()
		if err != nil || worlds == 0 || worlds > 8 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		planetType, err := p.U8()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		unk5, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		thumbID = strings.TrimSpace(thumbID)
		if thumbID != "" && !SMM2ValidWorldThumbnailID(thumbID) {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if !hasFull {
			return success(msg, nil), true
		}
		var thumbSize uint32
		if thumbID != "" && env.SMM2Blobs != nil {
			if sz, ok := env.SMM2Blobs.Size(SMM2WorldThumbnailKey(thumbID)); ok && sz > 0 {
				thumbSize = uint32(sz)
			}
		}
		wm := SMM2WorldMap{
			Owner:         c.PID,
			MapData:       mapData,
			CourseIDs:     courseIDs,
			ThumbnailID:   thumbID,
			ThumbnailSize: thumbSize,
			Worlds:        worlds,
			Levels:        uint8(len(courseIDs)),
			PlanetType:    planetType,
			Unk5:          unk5,
		}
		wid, err := full.RegisterWorldMap(ctx, wm)
		if err != nil {
			if errors.Is(err, ErrInvalidSMM2Result) {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			return errorResp(msg, rmc.ResultSystemError), true
		}
		env.Rewards.Event(emit.Event{
			ID:     fmt.Sprintf("smm2:world-pub:%d:%s", c.PID, wid),
			Metric: "smm2_super_worlds_published",
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
			Keys:   []string{wid},
		})
		return success(msg, nil), true

	case 0xA0: // 160 GetWorldMap(GetWorldMapParam{list<string> ids, u32 option}) -> (List<WorldMapInfo>, List<Result>)
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		n, err := p.ListHeader()
		if err != nil || n > 100 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		ids := make([]string, 0, n)
		for range n {
			id, err := p.String()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			ids = append(ids, id)
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var got map[string]SMM2WorldMap
		if hasFull {
			got, err = full.GetWorldMaps(ctx, ids)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		mapsW, resW := rmc.NewWriter(), rmc.NewWriter()
		resW.List(len(ids))
		found := 0
		for _, id := range ids {
			wm, ok := got[id]
			if !ok {
				resW.U32(resultNotFoundInList)
				continue
			}
			writeSMM2WorldMapInfo(mapsW, env, wm)
			resW.U32(resultSuccess)
			found++
		}
		w := rmc.NewWriter()
		w.List(found)
		w.Raw(mapsW.Bytes())
		w.Raw(resW.Bytes())
		return success(msg, w.Bytes()), true

	case 0xA1: // 161 SearchWorldMapPlayedBy(SearchWorldMapPlayedByParam{u32 option, u32 count}) -> List<WorldMapInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if _, err := p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var wms []SMM2WorldMap
		if hasFull && c.PID != 0 && count > 0 {
			wms, err = full.SearchWorldMapsPlayedBy(ctx, c.PID, 0, int(min(count, 100)))
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.List(len(wms))
		for _, wm := range wms {
			writeSMM2WorldMapInfo(w, env, wm)
		}
		return success(msg, w.Bytes()), true

	case 0xA2: // 162 SearchWorldMapPickUp(SearchWorldMapPickUpParam{u32 count}) -> List<WorldMapInfo>
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		count, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var wms []SMM2WorldMap
		if hasFull && count > 0 {
			wms, err = full.SearchWorldMapsPickUp(ctx, c.PID, int(min(count, 100)))
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		w := rmc.NewWriter()
		w.List(len(wms))
		for _, wm := range wms {
			writeSMM2WorldMapInfo(w, env, wm)
		}
		return success(msg, w.Bytes()), true

	case 0xA3: // 163 GetWorldMapProgress(GetWorldMapProgressParam{string id}) -> WorldMapProgressInfo
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		wid, err := p.String()
		if err != nil || wid == "" {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		prog := SMM2WorldProgress{WorldID: wid, Player: c.PID}
		if hasFull && c.PID != 0 {
			got, ok, err := full.GetWorldProgress(ctx, c.PID, wid)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if !ok {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
			prog = got
		}
		w := rmc.NewWriter()
		writeSMM2WorldProgressInfo(w, prog)
		return success(msg, w.Bytes()), true

	case 0xA4: // 164 DeleteWorldMap() -> empty
		if r.Remaining() != 0 || c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull {
			ok, err := full.DeleteWorldMap(ctx, c.PID)
			if err != nil {
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if !ok {
				return errorResp(msg, rmc.ResultDataStoreNotFound), true
			}
		}
		return success(msg, nil), true

	case 0xA5: // 165 InitializeWorldMapProgress(InitializeWorldMapProgressParam{string id, u32 lives}) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		wid, err := p.String()
		if err != nil || wid == "" {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		lives, err := p.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if hasFull {
			if err := full.InitWorldProgress(ctx, c.PID, wid, lives); err != nil {
				if errors.Is(err, ErrInvalidSMM2Result) {
					return errorResp(msg, rmc.ResultDataStoreNotFound), true
				}
				return errorResp(msg, rmc.ResultSystemError), true
			}
		}
		return success(msg, nil), true

	case 0xA6: // 166 UpdateWorldMapProgress(UpdateWorldMapProgressParam) -> empty
		if c.PID == 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		_, p, err := r.Struct()
		if err != nil || r.Remaining() != 0 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		var wp SMM2WorldProgress
		wp.Player = c.PID
		if wp.WorldID, err = p.String(); err != nil || wp.WorldID == "" {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.U64_1, err = p.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.U64_2, err = p.U64(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B1, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B2, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B3, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B4, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B5, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.B6, err = p.U8(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.U32_1, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.U32_2, err = p.U32(); err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		if wp.ProgressData, err = p.QBuffer(); err != nil || len(wp.ProgressData) > 64<<10 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		// B1 == 2 indicates Super World cleared state in SMM2 3.0.3.
		wp.Cleared = wp.B1 == 2
		if hasFull {
			newlyCleared, err := full.UpdateWorldProgress(ctx, wp)
			if err != nil {
				if errors.Is(err, ErrInvalidSMM2Result) {
					return errorResp(msg, rmc.ResultDataStoreNotFound), true
				}
				return errorResp(msg, rmc.ResultSystemError), true
			}
			if newlyCleared {
				env.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("smm2:world-clear:%d:%s", c.PID, wp.WorldID),
					Metric: "smm2_super_worlds_cleared",
					Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", c.PID)},
					Keys:   []string{wp.WorldID},
				})
			}
		}
		return success(msg, nil), true
	}
	return nil, false
}
