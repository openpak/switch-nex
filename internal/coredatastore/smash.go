package coredatastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
)

// SSBU Shared Content DataStore data types and constants.
const (
	SmashDataTypeMii    uint16 = 0
	SmashDataTypeSpirit uint16 = 1
	SmashDataTypeReplay uint16 = 2
	SmashDataTypeStage  uint16 = 3
	SmashDataTypeVideo  uint16 = 4
	SmashHotDataType    uint16 = 0xFFFF

	shareCodeAlphabet = "0123456789ABCDEFGHJKLMNPQRSTUVWXYZ"
	shareCodeLen      = 8
	shareRatingSlot   = int32(0)
)

// SmashCategoryName returns the stable category slug for a Shared Content data type.
func SmashCategoryName(dataType uint16) string {
	switch dataType {
	case SmashDataTypeMii:
		return "mii"
	case SmashDataTypeSpirit:
		return "spirit"
	case SmashDataTypeReplay:
		return "replay"
	case SmashDataTypeStage:
		return "stage"
	case SmashDataTypeVideo:
		return "video"
	default:
		return "unknown"
	}
}

// SmashCategoryLabel returns the display label used for activity subjects.
func SmashCategoryLabel(dataType uint16) string {
	switch dataType {
	case SmashDataTypeMii:
		return "Mii Fighter"
	case SmashDataTypeSpirit:
		return "Spirit Team"
	case SmashDataTypeReplay:
		return "Replay"
	case SmashDataTypeStage:
		return "Stage"
	case SmashDataTypeVideo:
		return "Video"
	default:
		return "Shared Content"
	}
}

// ShareCode formats a DataStore data ID into SSBU's 8-character base-34 Content ID
// (digits and capitals excluding I and O).
func ShareCode(id uint64) string {
	var out [shareCodeLen]byte
	base := uint64(len(shareCodeAlphabet))
	n := id
	for i := shareCodeLen - 1; i >= 0; i-- {
		out[i] = shareCodeAlphabet[n%base]
		n /= base
	}
	return string(out[:])
}

// ParseShareCode normalizes and decodes an 8-character SSBU Content ID back into its data ID.
func ParseShareCode(code string) (uint64, bool) {
	cleaned := strings.ReplaceAll(strings.TrimSpace(code), "-", "")
	cleaned = strings.ReplaceAll(cleaned, " ", "")
	cleaned = strings.ToUpper(cleaned)
	if len(cleaned) != shareCodeLen {
		return 0, false
	}
	base := uint64(len(shareCodeAlphabet))
	var id uint64
	for i := 0; i < len(cleaned); i++ {
		idx := strings.IndexByte(shareCodeAlphabet, cleaned[i])
		if idx < 0 {
			return 0, false
		}
		id = id*base + uint64(idx)
	}
	return id, true
}

// SmashShareMeta holds the Shared Content descriptor decoded from SSBU DataStore method 0x3E.
type SmashShareMeta struct {
	Kind           uint8          `json:"kind"`
	B1             uint8          `json:"b1"`
	B2             uint8          `json:"b2"`
	PosterNickname string         `json:"poster_nickname"`
	Extra1         string         `json:"extra1,omitempty"`
	Extra2         string         `json:"extra2,omitempty"`
	Fighters       []uint8        `json:"fighters,omitempty"`
	Flag           uint8          `json:"flag"`
	Attributes     map[string]any `json:"attrs,omitempty"`
	U1             uint32         `json:"u1,omitempty"`
	U2             uint32         `json:"u2,omitempty"`
}

// SmashSharedItem is one published SSBU Shared Content record in title-storage.
type SmashSharedItem struct {
	Meta         MetaInfo
	ShareCode    string
	Share        SmashShareMeta
	Likes        uint32
	GetURL       string
	HasBody      bool
	OwnerAccount string
}

// SmashPublicQuery filters public Shared Content listings for the read API.
type SmashPublicQuery struct {
	DataType     int // < 0 selects every Shared Content data type
	OwnerPID     uint64
	Sort         string // "newest" (default), "hot", "updated"
	UpdatedSince time.Time
	Offset       int
	Limit        int
}

type smashMetaEnvelope struct {
	Shared    bool            `json:"shared"`
	ShareCode string          `json:"share_code"`
	Share     *SmashShareMeta `json:"share"`
}

func smashLikePolicy() *tspb.RatingPolicy {
	rMin := int64(0)
	rMax := int64(1)
	return &tspb.RatingPolicy{
		InitialValue:      0,
		Lock:              "none",
		RangeMin:          &rMin,
		RangeMax:          &rMax,
		Modifiable:        true,
		DisableSelfRating: false,
	}
}

func smashLikesFromObject(o *tspb.Object) uint32 {
	for _, rt := range o.GetRatings() {
		if rt.GetSlot() == shareRatingSlot && rt.GetTotal() > 0 {
			if rt.GetTotal() > int64(^uint32(0)) {
				return ^uint32(0)
			}
			return uint32(rt.GetTotal())
		}
	}
	return 0
}

func decodeSmashSharedItem(o *tspb.Object) (SmashSharedItem, bool) {
	m, ok := decodeMeta(o)
	if !ok {
		return SmashSharedItem{}, false
	}
	var env smashMetaEnvelope
	if json.Unmarshal([]byte(o.GetMetaJson()), &env) != nil || !env.Shared || env.Share == nil {
		return SmashSharedItem{}, false
	}
	code := env.ShareCode
	if code == "" {
		code = ShareCode(o.GetId())
	}
	mi := metaInfo(o, m)
	if mi.Tags == nil {
		mi.Tags = []string{}
	}
	share := *env.Share
	if share.Fighters == nil {
		share.Fighters = []uint8{}
	}
	if share.Attributes == nil {
		share.Attributes = map[string]any{}
	}
	return SmashSharedItem{
		Meta:         mi,
		ShareCode:    code,
		Share:        share,
		Likes:        smashLikesFromObject(o),
		GetURL:       o.GetGetUrl(),
		HasBody:      o.GetBlob() && o.GetSize() > 0,
		OwnerAccount: o.GetOwner(),
	}, true
}

// CompleteSmashShare completes a prepared Shared Content upload, marks it published with
// its Content ID and share descriptor in title-storage, and initializes rating slot 0 for Yeahs.
func (s *Store) CompleteSmashShare(caller uint64, post PreparePostParam, dataID uint64, isSuccess bool, desc SmashShareMeta) (SmashSharedItem, *Error) {
	if !isSuccess {
		return SmashSharedItem{}, notFound("upload failed")
	}
	if de := s.CompletePost(caller, dataID, true); de != nil {
		return SmashSharedItem{}, de
	}
	ctx, cancel := s.ctx()
	defer cancel()
	writer, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return SmashSharedItem{}, nexErr(err)
	}

	code := ShareCode(dataID)
	tags := post.Tags
	if tags == nil {
		tags = []string{}
	}
	merge := map[string]any{
		"shared":             true,
		"share_code":         code,
		"share":              desc,
		"name":               post.Name,
		"tags":               tags,
		"permission":         post.Permission.Permission,
		"recipient_pids":     post.Permission.RecipientIDs,
		"del_permission":     post.DelPermission.Permission,
		"del_recipient_pids": post.DelPermission.RecipientIDs,
		"period":             post.Period,
		"flag":               post.Flag,
		"refer_data_id":      post.ReferDataID,
	}
	mergeJSON, err := json.Marshal(merge)
	if err != nil {
		return SmashSharedItem{}, nexErr(err)
	}

	vis, withFriends := visibility(post.Permission.Permission)
	recipients, err := s.accounts(ctx, post.Permission.RecipientIDs)
	if err != nil {
		return SmashSharedItem{}, nexErr(err)
	}
	c := collection(post.DataType)
	req := &tspb.UpdateObjectMetaRequest{
		Network:                  s.network(),
		Id:                       dataID,
		Writer:                   writer,
		Setter:                   strconv.FormatUint(caller, 10),
		MetaMergeJson:            string(mergeJSON),
		Collection:               &c,
		Visibility:               vis,
		Recipients:               recipients,
		RecipientsIncludeFriends: withFriends,
	}
	if len(post.MetaBinary) > 0 && len(post.MetaBinary) <= 4096 {
		req.Info = post.MetaBinary
	}

	up, err := s.TS.UpdateObjectMeta(ctx, req)
	if err != nil {
		return SmashSharedItem{}, nexErr(err)
	}
	if !up.GetFound() {
		return SmashSharedItem{}, notFound("no such object")
	}
	if _, err := s.TS.InitRating(ctx, &tspb.InitRatingRequest{
		Network: s.network(),
		Id:      dataID,
		Writer:  writer,
		Slot:    shareRatingSlot,
		Policy:  smashLikePolicy(),
	}); err != nil {
		return SmashSharedItem{}, nexErr(err)
	}
	item, ok := decodeSmashSharedItem(up.GetObject())
	if !ok {
		return SmashSharedItem{}, notFound("invalid share metadata")
	}
	item.OwnerAccount = writer
	return item, nil
}

// ListSmashShared returns one page of public SSBU Shared Content for the in-game browser.
func (s *Store) ListSmashShared(caller uint64, dataType uint16, hot bool, offset, limit uint32) ([]SmashSharedItem, uint32, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return nil, 0, nexErr(err)
	}
	if limit == 0 || limit > searchLimit {
		limit = searchLimit
	}
	filter, _ := json.Marshal(map[string]any{"shared": true})
	sortBy := "created"
	if hot || dataType == SmashHotDataType {
		sortBy = "rating:0"
	}
	req := &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		Viewer:         viewer,
		AllOwners:      true,
		MetaFilterJson: string(filter),
		Sort:           sortBy,
		Ascending:      false,
		Offset:         offset,
		Limit:          limit,
		IncludeRatings: true,
	}
	if dataType != SmashHotDataType {
		req.Collection = collection(dataType)
	}
	r, err := s.TS.ListObjects(ctx, req)
	if err != nil {
		return nil, 0, nexErr(err)
	}
	out := make([]SmashSharedItem, 0, len(r.GetObjects()))
	for _, o := range r.GetObjects() {
		if item, ok := decodeSmashSharedItem(o); ok {
			out = append(out, item)
		}
	}
	return out, r.GetHits(), nil
}

// SetSmashLike toggles the caller's slot-0 Yeah on a Shared Content item. Missing items
// (deleted before buffered client actions flush) return nil rather than failing the batch.
func (s *Store) SetSmashLike(caller uint64, dataID uint64, liked bool) *Error {
	if dataID == 0 {
		return nil
	}
	ctx, cancel := s.ctx()
	defer cancel()
	rater, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	val := int64(0)
	if liked {
		val = 1
	}
	r, err := s.TS.RateObject(ctx, &tspb.RateObjectRequest{
		Network: s.network(),
		Id:      dataID,
		Slot:    shareRatingSlot,
		Rater:   rater,
		Value:   val,
		Policy:  smashLikePolicy(),
	})
	if err != nil {
		return nexErr(err)
	}
	if !r.GetFound() {
		return nil
	}
	return nil
}

// PublicSmashList returns public Shared Content items for OpenSmash's internal read API.
// Every read runs with an empty viewer so only public, completed objects are visible.
func (s *Store) PublicSmashList(ctx context.Context, q SmashPublicQuery) ([]SmashSharedItem, int, error) {
	filter, _ := json.Marshal(map[string]any{"shared": true})
	lim := min(max(q.Limit, 1), 200)
	if q.Limit == 0 {
		lim = 50
	}
	req := &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		AllOwners:      true,
		MetaFilterJson: string(filter),
		Sort:           "created",
		Ascending:      false,
		Offset:         uint32(max(q.Offset, 0)),
		Limit:          uint32(lim),
		IncludeRatings: true,
	}
	switch q.Sort {
	case "hot":
		req.Sort = "rating:0"
		req.Ascending = false
	case "updated":
		req.Sort = "updated"
		req.Ascending = true
	}
	if q.DataType >= 0 {
		req.Collection = collection(uint16(q.DataType))
	}
	if !q.UpdatedSince.IsZero() {
		req.UpdatedAfterMs = q.UpdatedSince.UTC().UnixMilli()
	}
	if q.OwnerPID != 0 {
		owner, err := s.IDs.Account(ctx, q.OwnerPID)
		if errors.Is(err, lb.ErrNoLink) {
			return []SmashSharedItem{}, 0, nil
		}
		if err != nil {
			return nil, 0, err
		}
		req.AllOwners = false
		req.Owners = []string{owner}
	}
	r, err := s.TS.ListObjects(ctx, req)
	if err != nil {
		return nil, 0, err
	}
	out := make([]SmashSharedItem, 0, len(r.GetObjects()))
	for _, o := range r.GetObjects() {
		if item, ok := decodeSmashSharedItem(o); ok {
			out = append(out, item)
		}
	}
	return out, int(r.GetHits()), nil
}

// PublicSmashByCode resolves one public Shared Content item by its 8-char Content ID.
func (s *Store) PublicSmashByCode(ctx context.Context, code string) (SmashSharedItem, bool, error) {
	id, ok := ParseShareCode(code)
	if !ok {
		return SmashSharedItem{}, false, nil
	}
	r, err := s.TS.GetObjectByID(ctx, &tspb.GetObjectByIDRequest{
		Network:        s.network(),
		Id:             id,
		IncludeRatings: true,
	})
	if err != nil || !r.GetFound() {
		return SmashSharedItem{}, false, err
	}
	item, ok := decodeSmashSharedItem(r.GetObject())
	if !ok || r.GetObject().GetVisibility() != tspb.Visibility_VISIBILITY_PUBLIC || item.Meta.Permission.Permission != PermPublic {
		return SmashSharedItem{}, false, nil
	}
	return item, true, nil
}

// PublicSmashBody fetches one public Shared Content item and opens its payload stream.
func (s *Store) PublicSmashBody(ctx context.Context, code string) (SmashSharedItem, io.ReadCloser, error) {
	item, ok, err := s.PublicSmashByCode(ctx, code)
	if err != nil {
		return SmashSharedItem{}, nil, err
	}
	if !ok || item.GetURL == "" {
		return item, nil, ErrNoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, item.GetURL, nil)
	if err != nil {
		return item, nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return item, nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return item, nil, fmt.Errorf("coredatastore: body fetch: HTTP %d", resp.StatusCode)
	}
	return item, resp.Body, nil
}
