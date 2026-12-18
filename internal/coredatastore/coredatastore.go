// Package coredatastore is the Switch NEX DataStore (0x73) adapter over OpenPak's core
// title-storage service (v0.7.0: blob tier, recipients, search/filters, ratings, metadata-only
// updates) with 64-bit Switch PID <-> account resolution via the account core Links service.
//
// Mapping (title = the switch-nex title slug, network = "switch", per network):
//
//   - data id          -> object id (stable, assigned by PrepareUpload / PutObject)
//   - owner PID        -> owner account (account core Links, namespace "switch", "%016x");
//     the 64-bit PID is kept in meta_json so reads need no reverse lookup
//   - data type        -> collection (decimal) and meta_json.data_type
//   - meta binary      -> info
//   - name, period, status, flag, tags, refer_data_id, persistence_slot, permissions with
//     their recipient PIDs, size, rating_init -> meta_json (echoed on wire)
//   - permission 0/1/2/3/4 -> visibility public/friends/recipients/private/recipients+friends,
//     recipients = RecipientIDs mapped to accounts (unlinked PIDs are omitted)
//   - body             -> blob tier: PrepareUpload(post_form) / CompleteUpload, get_url on reads
//   - ratings          -> InitRating / RateObject / GetRatings / ResetRatings / include_ratings
//   - ChangeMeta       -> UpdateObjectMeta (keeps the body and the ratings)
//   - SearchObject     -> ListObjects
//
// No pending rows: every DataStore write returns a data id or presigned URL the console uses
// immediately, so a write the core cannot accept (no account link, core down) returns a NEX
// DataStore/Core error to the console rather than writing local state.
package coredatastore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
	"github.com/openpak/switch-nex/rmc"
)

// NoPersistenceSlot is the NEX persistence slot meaning "not persisted".
const NoPersistenceSlot uint16 = 0xFFFF

// searchLimit caps one SearchObject page.
const searchLimit uint32 = 100

// NEX DataStore permission constants.
const (
	PermPublic          uint8 = 0
	PermFriend          uint8 = 1
	PermSpecified       uint8 = 2
	PermPrivate         uint8 = 3
	PermSpecifiedFriend uint8 = 4
)

// NEX DataStore data flags.
const (
	DataFlagNeedReview uint32 = 0x1
)

// NEX DataStore data statuses.
const (
	DataStatusNone     uint8 = 0
	DataStatusPending  uint8 = 2
	DataStatusRejected uint8 = 5
)

// NEX DataStore modification flags (ChangeMeta).
const (
	ModFlagName             uint32 = 0x1
	ModFlagAccessPermission uint32 = 0x2
	ModFlagUpdatePermission uint32 = 0x4
	ModFlagPeriod           uint32 = 0x8
	ModFlagMetaBinary       uint32 = 0x10
	ModFlagTags             uint32 = 0x20
	ModFlagUpdatedTime      uint32 = 0x40
	ModFlagDataType         uint32 = 0x80
	ModFlagReferredCount    uint32 = 0x100
	ModFlagStatus           uint32 = 0x200
)

// NEX DataStore result option flags (GetMeta / SearchObject).
const (
	ResultFlagTags         uint8 = 0x1
	ResultFlagRatings      uint8 = 0x2
	ResultFlagMetaBinary   uint8 = 0x4
	ResultFlagPermittedIDs uint8 = 0x8
)

// NEX DataStore rating flags / lock types.
const (
	RatingFlagModifiable        uint8 = 0x4
	RatingFlagRoundMinus        uint8 = 0x8
	RatingFlagDisableSelfRating uint8 = 0x10

	RatingInternalUseRangeMin uint8 = 0x2
	RatingInternalUseRangeMax uint8 = 0x4

	RatingLockNone      uint8 = 0
	RatingLockInterval  uint8 = 1
	RatingLockPeriod    uint8 = 2
	RatingLockPermanent uint8 = 3
)

// NEX DataStore SearchTarget (SearchType) constants.
const (
	SearchTypePublic                     uint8 = 1
	SearchTypeSendFriend                 uint8 = 2
	SearchTypeSendSpecified              uint8 = 3
	SearchTypeSendSpecifiedFriend        uint8 = 4
	SearchTypeSend                       uint8 = 5
	SearchTypeFriend                     uint8 = 6
	SearchTypeReceivedSpecified          uint8 = 7
	SearchTypeReceived                   uint8 = 8
	SearchTypePrivate                    uint8 = 9
	SearchTypeOwn                        uint8 = 10
	SearchTypePublicExcludeOwnAndFriends uint8 = 11
	SearchTypeOwnPending                 uint8 = 12
	SearchTypeOwnRejected                uint8 = 13
	SearchTypeOwnAll                     uint8 = 14
)

// NEX DataStore OwnerType (SearchTarget) constants.
const (
	OwnerTypeAnybody                 uint8 = 0
	OwnerTypeFriend                  uint8 = 1
	OwnerTypeAnybodyExcludeSpecified uint8 = 2
)

// NEX DataStore SearchSortColumn and SearchSortOrder constants.
const (
	SortColDataID        uint8 = 0
	SortColSize          uint8 = 1
	SortColName          uint8 = 2
	SortColDataType      uint8 = 3
	SortColReferredCount uint8 = 4
	SortColCreatedTime   uint8 = 5
	SortColUpdatedTime   uint8 = 6
	SortColRating0       uint8 = 64
	SortColRating15      uint8 = 79
	SortColRatingAvg0    uint8 = 96
	SortColRatingAvg15   uint8 = 111

	SortOrderAsc  uint8 = 0
	SortOrderDesc uint8 = 1
)

// NEX DataStore SearchResult total count types.
const (
	TotalCountExact    uint8 = 0
	TotalCountMinimum  uint8 = 1
	TotalCountDisabled uint8 = 3
)

// Config is a title's identity in title-storage.
type Config struct {
	Title    string // neutral title key (e.g. "mario-kart-8-deluxe")
	NativeID string // native id on Network (defaults to Title)
	Name     string // display name (defaults to Title)
	Network  string // defaults to "switch"
	// MaxObjectBytes raises the title's per-object cap in title-storage (0 keeps the service default, 4 MiB).
	MaxObjectBytes uint32
	// QuotaBytes raises the per-account quota in title-storage (0 keeps the service default, 32 MiB).
	QuotaBytes uint64
}

// Store is the core-backed DataStore of one Switch NEX title.
type Store struct {
	updates updateSessions
	Cfg     Config
	TS      tspb.TitleStorageClient
	IDs     lb.Identity
	// Friends returns a player's friend PIDs (used for SearchTypePublicExcludeOwnAndFriends and
	// friend DelPermission checks). Nil means no friends known.
	Friends func(pid uint64) []uint64
	// Timeout bounds every core call (default 3 s).
	Timeout time.Duration
}

// Error is a NEX result code returned by a DataStore operation.
type Error struct {
	Code uint32
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func (s *Store) network() string {
	if s.Cfg.Network != "" {
		return s.Cfg.Network
	}
	return lb.Network
}

func (s *Store) nativeID() string {
	if s.Cfg.NativeID != "" {
		return s.Cfg.NativeID
	}
	return s.Cfg.Title
}

func (s *Store) displayName() string {
	if s.Cfg.Name != "" {
		return s.Cfg.Name
	}
	return s.Cfg.Title
}

func (s *Store) ref() *tspb.TitleRef {
	return &tspb.TitleRef{Network: s.network(), Title: s.nativeID()}
}

func (s *Store) ctx() (context.Context, context.CancelFunc) {
	t := s.Timeout
	if t == 0 {
		t = 3 * time.Second
	}
	return context.WithTimeout(context.Background(), t)
}

// Register maps the title in title-storage and configures it as per-network (cross_network=false).
// Safe to call on every startup.
func (s *Store) Register(ctx context.Context) error {
	if _, err := s.TS.MapTitle(ctx, &tspb.MapTitleRequest{
		Title:    s.Cfg.Title,
		Name:     s.displayName(),
		Network:  s.network(),
		NativeId: s.nativeID(),
	}); err != nil {
		return fmt.Errorf("title-storage MapTitle: %w", err)
	}
	if _, err := s.TS.UpsertTitle(ctx, &tspb.UpsertTitleRequest{
		Title:          s.Cfg.Title,
		Name:           s.displayName(),
		CrossNetwork:   tspb.Tristate_TRISTATE_FALSE,
		QuotaBytes:     s.Cfg.QuotaBytes,
		MaxObjectBytes: s.Cfg.MaxObjectBytes,
	}); err != nil {
		return fmt.Errorf("title-storage UpsertTitle: %w", err)
	}
	return nil
}

// ---- domain types ----

// Permission is a NEX DataStorePermission.
type Permission struct {
	Permission   uint8
	RecipientIDs []uint64
}

// PersistenceTarget identifies an object by owner PID and slot.
type PersistenceTarget struct {
	OwnerID uint64
	Slot    uint16
}

// PersistenceInfo is a NEX DataStorePersistenceInfo.
type PersistenceInfo struct {
	OwnerID uint64
	Slot    uint16
	DataID  uint64
}

// RatingInit is one NEX DataStoreRatingInitParamWithSlot.
type RatingInit struct {
	Slot         int8  `json:"slot"`
	Flag         uint8 `json:"flag"`
	InternalFlag uint8 `json:"internal_flag"`
	LockType     uint8 `json:"lock_type"`
	InitialValue int64 `json:"initial_value"`
	RangeMin     int32 `json:"range_min"`
	RangeMax     int32 `json:"range_max"`
	PeriodHour   int8  `json:"period_hour"`
	PeriodDay    int16 `json:"period_duration"`
}

// RatingTarget identifies an object and rating slot.
type RatingTarget struct {
	DataID uint64
	Slot   int8
}

// RatingInfo is a NEX DataStoreRatingInfo.
type RatingInfo struct {
	TotalValue   int64
	Count        uint32
	InitialValue int64
}

// RatingInfoWithSlot is a NEX DataStoreRatingInfoWithSlot.
type RatingInfoWithSlot struct {
	Slot   int8
	Rating RatingInfo
}

// RatingLog is a NEX DataStoreRatingLog.
type RatingLog struct {
	IsRated            bool
	PID                uint64
	RatingValue        int32
	LockExpirationTime time.Time
}

// PreparePostParam is a decoded NEX DataStorePreparePostParam.
type PreparePostParam struct {
	Size            uint32
	Name            string
	DataType        uint16
	MetaBinary      []byte
	Permission      Permission
	DelPermission   Permission
	Flag            uint32
	Period          uint16
	ReferDataID     uint32
	Tags            []string
	RatingInit      []RatingInit
	PersistenceSlot uint16 // NoPersistenceSlot (0xFFFF) when not persisted
}

// ReqPostInfo is a NEX DataStoreReqPostInfo.
type ReqPostInfo struct {
	DataID     uint64
	URL        string
	FormFields [][2]string // sorted key/value pairs
}

// PrepareGetParam is a decoded NEX DataStorePrepareGetParam.
type PrepareGetParam struct {
	DataID            uint64
	PersistenceTarget PersistenceTarget
}

// ReqGetInfo is a NEX DataStoreReqGetInfo.
type ReqGetInfo struct {
	DataID uint64
	URL    string
	Size   uint32
}

// GetMetaParam is a decoded NEX DataStoreGetMetaParam.
type GetMetaParam struct {
	DataID            uint64
	PersistenceTarget PersistenceTarget
	ResultOption      uint8
}

// ChangeMetaParam is a decoded NEX DataStoreChangeMetaParam.
type ChangeMetaParam struct {
	DataID            uint64
	ModifiesFlag      uint32
	Name              string
	Permission        Permission
	DelPermission     Permission
	Period            uint16
	MetaBinary        []byte
	Tags              []string
	DataType          uint16
	Status            uint8
	PersistenceTarget PersistenceTarget
}

// SearchParam is a decoded NEX DataStoreSearchParam.
type SearchParam struct {
	SearchTarget           uint8
	OwnerIDs               []uint64
	OwnerType              uint8
	DataType               uint16
	DataTypes              []uint16
	CreatedAfter           time.Time
	CreatedBefore          time.Time
	UpdatedAfter           time.Time
	UpdatedBefore          time.Time
	ReferDataID            uint32
	Tags                   []string
	ResultOrderColumn      uint8
	ResultOrder            uint8
	Offset                 uint32
	Limit                  uint32
	ResultOption           uint8
	MinimalRatingFrequency uint32
	HasTotalCountFlag      bool
	TotalCountEnabled      bool
}

// MetaInfo is a NEX DataStoreMetaInfo ready to encode on the wire.
type MetaInfo struct {
	DataID        uint64
	OwnerID       uint64
	Size          uint32
	Name          string
	DataType      uint16
	MetaBinary    []byte
	Permission    Permission
	DelPermission Permission
	CreatedTime   time.Time
	UpdatedTime   time.Time
	Period        uint16
	Status        uint8
	ReferredCnt   uint32
	ReferDataID   uint32
	Flag          uint32
	ReferredTime  time.Time
	ExpireTime    time.Time
	Tags          []string
	Ratings       []RatingInfoWithSlot
}

// FilterByResultOption zeroes fields omitted by resultOption.
func (m *MetaInfo) FilterByResultOption(opt uint8) {
	if opt&ResultFlagTags == 0 {
		m.Tags = nil
	}
	if opt&ResultFlagRatings == 0 {
		m.Ratings = nil
	}
	if opt&ResultFlagMetaBinary == 0 {
		m.MetaBinary = nil
	}
	if opt&ResultFlagPermittedIDs == 0 {
		m.Permission.RecipientIDs = nil
		m.DelPermission.RecipientIDs = nil
	}
}

// ---- metadata JSON ----

// meta is stored in title-storage meta_json. Keys a search filters on are always present:
// data_type (distinguishes DataStore objects from other objects of the title), permission,
// refer_data_id, tags and persistence_slot.
type meta struct {
	DataType        uint16       `json:"data_type"`
	Name            string       `json:"name"`
	OwnerPID        uint64       `json:"owner_pid"`
	Size            uint32       `json:"size"`
	Permission      uint8        `json:"permission"`
	RecipientPIDs   []uint64     `json:"recipient_pids,omitempty"`
	DelPermission   uint8        `json:"del_permission"`
	DelRecipients   []uint64     `json:"del_recipient_pids,omitempty"`
	Period          uint16       `json:"period"`
	Status          uint8        `json:"status"`
	ReferDataID     uint32       `json:"refer_data_id"`
	Flag            uint32       `json:"flag"`
	Tags            []string     `json:"tags"`
	PersistenceSlot uint16       `json:"persistence_slot"` // 65535 = none
	RatingInit      []RatingInit `json:"rating_init,omitempty"`
}

func metaFromPost(owner uint64, p PreparePostParam) meta {
	m := meta{
		DataType:        p.DataType,
		Name:            p.Name,
		OwnerPID:        owner,
		Size:            p.Size,
		Permission:      p.Permission.Permission,
		RecipientPIDs:   append([]uint64(nil), p.Permission.RecipientIDs...),
		DelPermission:   p.DelPermission.Permission,
		DelRecipients:   append([]uint64(nil), p.DelPermission.RecipientIDs...),
		Period:          p.Period,
		ReferDataID:     p.ReferDataID,
		Flag:            p.Flag,
		Tags:            append([]string(nil), p.Tags...),
		PersistenceSlot: p.PersistenceSlot,
		RatingInit:      append([]RatingInit(nil), p.RatingInit...),
	}
	if p.Flag&DataFlagNeedReview != 0 {
		m.Status = DataStatusPending
	}
	return m
}

func (m meta) json() string {
	if m.Tags == nil {
		m.Tags = []string{}
	}
	b, _ := json.Marshal(m)
	return string(b)
}

func decodeMeta(o *tspb.Object) (meta, bool) {
	var raw map[string]json.RawMessage
	if json.Unmarshal([]byte(o.GetMetaJson()), &raw) != nil {
		return meta{}, false
	}
	if _, ok := raw["data_type"]; !ok {
		return meta{}, false
	}
	var m meta
	if json.Unmarshal([]byte(o.GetMetaJson()), &m) != nil {
		return meta{}, false
	}
	return m, true
}

func (r RatingInit) policy() *tspb.RatingPolicy {
	p := &tspb.RatingPolicy{
		InitialValue:      r.InitialValue,
		Modifiable:        r.Flag&RatingFlagModifiable != 0,
		RoundMinus:        r.Flag&RatingFlagRoundMinus != 0,
		DisableSelfRating: r.Flag&RatingFlagDisableSelfRating != 0,
	}
	switch r.LockType {
	case RatingLockInterval:
		p.Lock = "interval"
		p.IntervalSeconds = uint32(r.PeriodDay)
	case RatingLockPeriod:
		p.Lock = "period"
		p.PeriodDay = int32(r.PeriodDay)
		p.PeriodHour = int32(r.PeriodHour)
	case RatingLockPermanent:
		p.Lock = "permanent"
	default:
		p.Lock = "none"
	}
	if r.InternalFlag&RatingInternalUseRangeMin != 0 {
		v := int64(r.RangeMin)
		p.RangeMin = &v
	}
	if r.InternalFlag&RatingInternalUseRangeMax != 0 {
		v := int64(r.RangeMax)
		p.RangeMax = &v
	}
	return p
}

func visibility(p uint8) (tspb.Visibility, bool) {
	switch p {
	case PermPublic:
		return tspb.Visibility_VISIBILITY_PUBLIC, false
	case PermFriend:
		return tspb.Visibility_VISIBILITY_FRIENDS, false
	case PermSpecified:
		return tspb.Visibility_VISIBILITY_RECIPIENTS, false
	case PermSpecifiedFriend:
		return tspb.Visibility_VISIBILITY_RECIPIENTS, true
	default:
		return tspb.Visibility_VISIBILITY_PRIVATE, false
	}
}

func collection(dataType uint16) string { return strconv.FormatUint(uint64(dataType), 10) }

// ---- identity helpers ----

func (s *Store) accounts(ctx context.Context, pids []uint64) ([]string, error) {
	out := make([]string, 0, len(pids))
	for _, p := range pids {
		a, err := s.IDs.Account(ctx, p)
		if errors.Is(err, lb.ErrNoLink) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, nil
}

func (s *Store) viewer(ctx context.Context, pid uint64) (string, error) {
	a, err := s.IDs.Account(ctx, pid)
	if errors.Is(err, lb.ErrNoLink) {
		return "", nil
	}
	return a, err
}

func (s *Store) friendAccounts(ctx context.Context, caller uint64) ([]string, error) {
	if s.Friends == nil {
		return nil, nil
	}
	return s.accounts(ctx, s.Friends(caller))
}

// ---- errors ----

func nexErr(err error) *Error {
	if err == nil {
		return nil
	}
	if errors.Is(err, lb.ErrNoLink) {
		return &Error{Code: rmc.ResultDataStorePermDenied, Msg: "no OpenPak account link"}
	}
	var de *Error
	if errors.As(err, &de) {
		return de
	}
	switch status.Code(err) {
	case codes.NotFound:
		return &Error{Code: rmc.ResultDataStoreNotFound, Msg: err.Error()}
	case codes.InvalidArgument, codes.AlreadyExists:
		return &Error{Code: rmc.ResultDataStoreInvalidArg, Msg: err.Error()}
	case codes.PermissionDenied:
		return &Error{Code: rmc.ResultDataStorePermDenied, Msg: err.Error()}
	case codes.ResourceExhausted:
		return &Error{Code: rmc.ResultDataStoreOverCapacity, Msg: err.Error()}
	case codes.FailedPrecondition:
		return &Error{Code: rmc.ResultDataStoreOpNotAllowed, Msg: err.Error()}
	}
	log.Printf("core datastore: %v", err)
	return &Error{Code: rmc.ResultSystemError, Msg: err.Error()}
}

func notFound(what string) *Error {
	return &Error{Code: rmc.ResultDataStoreNotFound, Msg: what}
}

// ---- conversions ----

func ratingInfo(r *tspb.Rating) RatingInfo {
	return RatingInfo{
		TotalValue:   r.GetTotal(),
		Count:        r.GetCount(),
		InitialValue: r.GetInitialValue(),
	}
}

func metaInfo(o *tspb.Object, m meta) MetaInfo {
	size := m.Size
	if o.GetBlob() {
		size = uint32(o.GetSize())
	}
	created := time.UnixMilli(o.GetCreatedUnixMs()).UTC()
	updated := time.UnixMilli(o.GetUpdatedUnixMs()).UTC()
	var expire time.Time
	if m.Period == 0 {
		expire = created.AddDate(100, 0, 0)
	} else {
		expire = created.AddDate(0, 0, int(m.Period))
	}
	ratings := make([]RatingInfoWithSlot, 0, len(o.GetRatings()))
	for _, r := range o.GetRatings() {
		ratings = append(ratings, RatingInfoWithSlot{
			Slot:   int8(r.GetSlot()),
			Rating: ratingInfo(r),
		})
	}
	return MetaInfo{
		DataID:        o.GetId(),
		OwnerID:       m.OwnerPID,
		Size:          size,
		Name:          m.Name,
		DataType:      m.DataType,
		MetaBinary:    append([]byte(nil), o.GetInfo()...),
		Permission:    Permission{Permission: m.Permission, RecipientIDs: append([]uint64(nil), m.RecipientPIDs...)},
		DelPermission: Permission{Permission: m.DelPermission, RecipientIDs: append([]uint64(nil), m.DelRecipients...)},
		CreatedTime:   created,
		UpdatedTime:   updated,
		Period:        m.Period,
		Status:        m.Status,
		ReferredCnt:   0,
		ReferDataID:   m.ReferDataID,
		Flag:          m.Flag,
		ReferredTime:  updated,
		ExpireTime:    expire,
		Tags:          append([]string(nil), m.Tags...),
		Ratings:       ratings,
	}
}

// ---- internal lookups ----

func (s *Store) object(ctx context.Context, viewer string, id uint64) (*tspb.Object, meta, *Error) {
	r, err := s.TS.GetObjectByID(ctx, &tspb.GetObjectByIDRequest{
		Network:        s.network(),
		Viewer:         viewer,
		Id:             id,
		IncludeRatings: true,
	})
	if err != nil {
		return nil, meta{}, nexErr(err)
	}
	if !r.GetFound() {
		return nil, meta{}, notFound("no such object")
	}
	m, ok := decodeMeta(r.GetObject())
	if !ok {
		return nil, meta{}, notFound("no such object")
	}
	return r.GetObject(), m, nil
}

func (s *Store) persistent(ctx context.Context, viewer string, t PersistenceTarget) (*tspb.Object, meta, *Error) {
	owner, err := s.IDs.Account(ctx, t.OwnerID)
	if errors.Is(err, lb.ErrNoLink) {
		return nil, meta{}, notFound("no such object")
	}
	if err != nil {
		return nil, meta{}, nexErr(err)
	}
	filter, _ := json.Marshal(map[string]any{"persistence_slot": t.Slot})
	r, err := s.TS.ListObjects(ctx, &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		Viewer:         viewer,
		Owners:         []string{owner},
		MetaFilterJson: string(filter),
		Sort:           "updated",
		Limit:          1,
		IncludeRatings: true,
	})
	if err != nil {
		return nil, meta{}, nexErr(err)
	}
	for _, o := range r.GetObjects() {
		if m, ok := decodeMeta(o); ok {
			return o, m, nil
		}
	}
	return nil, meta{}, notFound("no such object")
}

func (s *Store) retire(ctx context.Context, owner string, slot uint16, deleteObj bool) error {
	filter, _ := json.Marshal(map[string]any{"persistence_slot": slot})
	r, err := s.TS.ListObjects(ctx, &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		Viewer:         owner,
		Owners:         []string{owner},
		MetaFilterJson: string(filter),
		Limit:          100,
	})
	if err != nil {
		return err
	}
	for _, o := range r.GetObjects() {
		if _, ok := decodeMeta(o); !ok {
			continue
		}
		if deleteObj {
			if _, err := s.TS.DeleteObjects(ctx, &tspb.DeleteObjectsRequest{
				Ref:        s.ref(),
				Owner:      owner,
				Writer:     owner,
				Collection: o.GetCollection(),
				Names:      []string{o.GetName()},
			}); err != nil {
				return err
			}
		} else {
			merge, _ := json.Marshal(map[string]any{"persistence_slot": NoPersistenceSlot})
			if _, err := s.TS.UpdateObjectMeta(ctx, &tspb.UpdateObjectMetaRequest{
				Network:       s.network(),
				Id:            o.GetId(),
				Writer:        owner,
				MetaMergeJson: string(merge),
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Store) initRatings(ctx context.Context, writer string, id uint64, m meta) error {
	for _, r := range m.RatingInit {
		if _, err := s.TS.InitRating(ctx, &tspb.InitRatingRequest{
			Network: s.network(),
			Id:      id,
			Writer:  writer,
			Slot:    int32(r.Slot),
			Policy:  r.policy(),
		}); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) mayModify(caller uint64, m meta) *Error {
	if caller == m.OwnerPID {
		return nil
	}
	isFriend := func() bool {
		if s.Friends == nil {
			return false
		}
		for _, f := range s.Friends(m.OwnerPID) {
			if f == caller {
				return true
			}
		}
		return false
	}
	isRecipient := func() bool {
		for _, r := range m.DelRecipients {
			if r == caller {
				return true
			}
		}
		return false
	}
	switch m.DelPermission {
	case PermPublic:
		return nil
	case PermFriend:
		if isFriend() {
			return nil
		}
	case PermSpecified:
		if isRecipient() {
			return nil
		}
	case PermSpecifiedFriend:
		if isRecipient() || isFriend() {
			return nil
		}
	}
	return &Error{Code: rmc.ResultDataStorePermDenied, Msg: "not allowed to change this object"}
}

// ---- reads ----

// GetMeta resolves one DataStoreGetMetaParam by data id or persistence target.
func (s *Store) GetMeta(caller uint64, p GetMetaParam) (MetaInfo, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return MetaInfo{}, nexErr(err)
	}
	var (
		o  *tspb.Object
		m  meta
		de *Error
	)
	if p.DataID == 0 {
		o, m, de = s.persistent(ctx, viewer, p.PersistenceTarget)
	} else {
		o, m, de = s.object(ctx, viewer, p.DataID)
	}
	if de != nil {
		return MetaInfo{}, de
	}
	mi := metaInfo(o, m)
	mi.FilterByResultOption(p.ResultOption)
	return mi, nil
}

// GetMetas resolves each id with the shared ResultOption.
func (s *Store) GetMetas(caller uint64, ids []uint64, p GetMetaParam) ([]MetaInfo, []*Error) {
	out := make([]MetaInfo, len(ids))
	errs := make([]*Error, len(ids))
	for i, id := range ids {
		q := p
		q.DataID = id
		out[i], errs[i] = s.GetMeta(caller, q)
	}
	return out, errs
}

// PrepareGet resolves an object and returns its presigned GET URL and size.
func (s *Store) PrepareGet(caller uint64, p PrepareGetParam) (ReqGetInfo, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return ReqGetInfo{}, nexErr(err)
	}
	var (
		o  *tspb.Object
		de *Error
	)
	if p.DataID == 0 {
		o, _, de = s.persistent(ctx, viewer, p.PersistenceTarget)
	} else {
		o, _, de = s.object(ctx, viewer, p.DataID)
	}
	if de != nil {
		return ReqGetInfo{}, de
	}
	if o.GetGetUrl() == "" {
		return ReqGetInfo{}, notFound("object has no body")
	}
	return ReqGetInfo{
		DataID: o.GetId(),
		URL:    o.GetGetUrl(),
		Size:   uint32(o.GetSize()),
	}, nil
}

// GetPersistenceInfo returns the live object in an owner's persistence slot.
func (s *Store) GetPersistenceInfo(caller uint64, ownerPID uint64, slot uint16) (PersistenceInfo, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return PersistenceInfo{}, nexErr(err)
	}
	o, _, de := s.persistent(ctx, viewer, PersistenceTarget{OwnerID: ownerPID, Slot: slot})
	if de != nil {
		return PersistenceInfo{}, de
	}
	return PersistenceInfo{OwnerID: ownerPID, Slot: slot, DataID: o.GetId()}, nil
}

// ---- writes ----

// PreparePost reserves an object in title-storage and returns the presigned S3 POST form.
func (s *Store) PreparePost(caller uint64, p PreparePostParam) (ReqPostInfo, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	owner, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return ReqPostInfo{}, nexErr(err)
	}
	m := metaFromPost(caller, p)
	if m.PersistenceSlot != NoPersistenceSlot {
		if err := s.retire(ctx, owner, m.PersistenceSlot, true); err != nil {
			return ReqPostInfo{}, nexErr(err)
		}
	}
	vis, withFriends := visibility(m.Permission)
	recipients, err := s.accounts(ctx, m.RecipientPIDs)
	if err != nil {
		return ReqPostInfo{}, nexErr(err)
	}
	r, err := s.TS.PrepareUpload(ctx, &tspb.PrepareUploadRequest{
		Ref:                      s.ref(),
		Owner:                    owner,
		Writer:                   owner,
		Setter:                   strconv.FormatUint(caller, 10),
		Collection:               collection(m.DataType),
		Size:                     uint64(p.Size),
		Info:                     p.MetaBinary,
		MetaJson:                 m.json(),
		Visibility:               vis,
		PostForm:                 true,
		Recipients:               recipients,
		RecipientsIncludeFriends: withFriends,
	})
	if err != nil {
		return ReqPostInfo{}, nexErr(err)
	}
	return uploadFormInfo(r), nil
}

func uploadFormInfo(r *tspb.PrepareUploadResponse) ReqPostInfo {
	keys := make([]string, 0, len(r.GetFormFields()))
	for k := range r.GetFormFields() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fields := make([][2]string, 0, len(keys))
	for _, k := range keys {
		fields = append(fields, [2]string{k, r.GetFormFields()[k]})
	}
	return ReqPostInfo{
		DataID:     r.GetId(),
		URL:        r.GetPutUrl(),
		FormFields: fields,
	}
}

// CompletePost finishes a prepared blob upload and creates any requested rating slots.
// A failed upload (isSuccess=false) needs nothing: pending uploads expire in title-storage.
func (s *Store) CompletePost(caller uint64, dataID uint64, isSuccess bool) *Error {
	if !isSuccess {
		return nil
	}
	// An update must present its version, even if a caller sends the
	// ordinary post completion method for the same object.
	u := &s.updates
	lock := &u.locks[dataID%32]
	lock.Lock()
	defer lock.Unlock()
	u.mu.Lock()
	_, updating := u.pending[dataID]
	u.mu.Unlock()
	if updating {
		return &Error{Code: rmc.ResultDataStoreInvalidArg, Msg: "update version required"}
	}
	ctx, cancel := s.ctx()
	defer cancel()
	writer, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	r, err := s.TS.CompleteUpload(ctx, &tspb.CompleteUploadRequest{
		Id:     dataID,
		Writer: writer,
	})
	if err != nil {
		return nexErr(err)
	}
	if m, ok := decodeMeta(r.GetObject()); ok {
		return nexErr(s.initRatings(ctx, writer, r.GetObject().GetId(), m))
	}
	return nil
}

// PostMetaBinary creates an object with no body, visible immediately, and returns its data id.
func (s *Store) PostMetaBinary(caller uint64, p PreparePostParam) (uint64, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	owner, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return 0, nexErr(err)
	}
	m := metaFromPost(caller, p)
	m.Size = 0
	if m.PersistenceSlot != NoPersistenceSlot {
		if err := s.retire(ctx, owner, m.PersistenceSlot, true); err != nil {
			return 0, nexErr(err)
		}
	}
	vis, withFriends := visibility(m.Permission)
	recipients, err := s.accounts(ctx, m.RecipientPIDs)
	if err != nil {
		return 0, nexErr(err)
	}
	r, err := s.TS.PutObject(ctx, &tspb.PutObjectRequest{
		Ref:                      s.ref(),
		Owner:                    owner,
		Writer:                   owner,
		Setter:                   strconv.FormatUint(caller, 10),
		Collection:               collection(m.DataType),
		Info:                     p.MetaBinary,
		MetaJson:                 m.json(),
		Visibility:               vis,
		Recipients:               recipients,
		RecipientsIncludeFriends: withFriends,
	})
	if err != nil {
		return 0, nexErr(err)
	}
	id := r.GetObject().GetId()
	return id, nexErr(s.initRatings(ctx, owner, id, m))
}

// ChangeMeta updates an object's metadata in place without touching its body or ratings.
func (s *Store) ChangeMeta(caller uint64, p ChangeMetaParam) *Error {
	ctx, cancel := s.ctx()
	defer cancel()
	writer, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	var (
		o  *tspb.Object
		m  meta
		de *Error
	)
	if p.DataID == 0 {
		o, m, de = s.persistent(ctx, writer, p.PersistenceTarget)
	} else {
		o, m, de = s.object(ctx, writer, p.DataID)
	}
	if de != nil {
		return de
	}
	if de := s.mayModify(caller, m); de != nil {
		return de
	}
	f := p.ModifiesFlag
	req := &tspb.UpdateObjectMetaRequest{
		Network: s.network(),
		Id:      o.GetId(),
		Writer:  writer,
		Setter:  strconv.FormatUint(caller, 10),
	}
	merge := map[string]any{}
	if f&ModFlagName != 0 {
		merge["name"] = p.Name
	}
	if f&ModFlagAccessPermission != 0 {
		merge["permission"] = p.Permission.Permission
		merge["recipient_pids"] = p.Permission.RecipientIDs
		vis, withFriends := visibility(p.Permission.Permission)
		recipients, err := s.accounts(ctx, p.Permission.RecipientIDs)
		if err != nil {
			return nexErr(err)
		}
		req.Visibility = vis
		req.Recipients = recipients
		req.RecipientsIncludeFriends = withFriends
	}
	if f&ModFlagUpdatePermission != 0 {
		merge["del_permission"] = p.DelPermission.Permission
		merge["del_recipient_pids"] = p.DelPermission.RecipientIDs
	}
	if f&ModFlagPeriod != 0 {
		merge["period"] = p.Period
	}
	if f&ModFlagMetaBinary != 0 {
		info := p.MetaBinary
		if info == nil {
			info = []byte{}
		}
		req.Info = info
	}
	if f&ModFlagTags != 0 {
		tags := p.Tags
		if tags == nil {
			tags = []string{}
		}
		merge["tags"] = tags
	}
	if f&ModFlagDataType != 0 {
		merge["data_type"] = p.DataType
		c := collection(p.DataType)
		req.Collection = &c
	}
	if f&ModFlagStatus != 0 {
		merge["status"] = p.Status
	}
	if len(merge) == 0 && req.Info == nil && req.Collection == nil && req.Visibility == tspb.Visibility_VISIBILITY_UNSPECIFIED {
		return nil
	}
	if len(merge) > 0 {
		b, _ := json.Marshal(merge)
		req.MetaMergeJson = string(b)
	}
	r, err := s.TS.UpdateObjectMeta(ctx, req)
	if err != nil {
		return nexErr(err)
	}
	if !r.GetFound() {
		return notFound("no such object")
	}
	return nil
}

// Delete removes one DataStore object if the caller is allowed to modify it.
func (s *Store) Delete(caller uint64, dataID uint64) *Error {
	ctx, cancel := s.ctx()
	defer cancel()
	writer, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	o, m, de := s.object(ctx, writer, dataID)
	if de != nil {
		return de
	}
	if de := s.mayModify(caller, m); de != nil {
		return de
	}
	r, err := s.TS.DeleteObjects(ctx, &tspb.DeleteObjectsRequest{
		Ref:        s.ref(),
		Owner:      o.GetOwner(),
		Writer:     writer,
		Collection: o.GetCollection(),
		Names:      []string{o.GetName()},
	})
	if err != nil {
		return nexErr(err)
	}
	if r.GetDeleted() == 0 {
		return notFound("no such object")
	}
	return nil
}

// Perpetuate assigns an existing object to one of the caller's persistence slots.
func (s *Store) Perpetuate(caller uint64, slot uint16, dataID uint64, deleteLast bool) *Error {
	if slot == NoPersistenceSlot {
		return &Error{Code: rmc.ResultDataStoreInvalidArg, Msg: "invalid persistence slot"}
	}
	ctx, cancel := s.ctx()
	defer cancel()
	owner, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	o, m, de := s.object(ctx, owner, dataID)
	if de != nil {
		return de
	}
	if de := s.mayModify(caller, m); de != nil {
		return de
	}
	if err := s.retire(ctx, owner, slot, deleteLast); err != nil {
		return nexErr(err)
	}
	merge, _ := json.Marshal(map[string]any{"persistence_slot": slot})
	r, err := s.TS.UpdateObjectMeta(ctx, &tspb.UpdateObjectMetaRequest{
		Network:       s.network(),
		Id:            o.GetId(),
		Writer:        owner,
		Setter:        strconv.FormatUint(caller, 10),
		MetaMergeJson: string(merge),
	})
	if err != nil {
		return nexErr(err)
	}
	if !r.GetFound() {
		return notFound("no such object")
	}
	return nil
}

// Unperpetuate removes the caller's object from a persistence slot (deleting it if deleteLast).
func (s *Store) Unperpetuate(caller uint64, slot uint16, deleteLast bool) *Error {
	ctx, cancel := s.ctx()
	defer cancel()
	owner, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	if err := s.retire(ctx, owner, slot, deleteLast); err != nil {
		return nexErr(err)
	}
	return nil
}

// Touch verifies the object exists and is visible to the caller.
func (s *Store) Touch(caller uint64, dataID uint64) *Error {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	_, _, de := s.object(ctx, viewer, dataID)
	return de
}

// ---- ratings ----

// Rate records a rating on a target slot. The slot's policy from meta_json travels along so a
// slot whose InitRating never ran is created on first rate.
func (s *Store) Rate(caller uint64, target RatingTarget, value int32) (RatingInfo, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	rater, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return RatingInfo{}, nexErr(err)
	}
	_, m, de := s.object(ctx, rater, target.DataID)
	if de != nil {
		return RatingInfo{}, de
	}
	req := &tspb.RateObjectRequest{
		Network: s.network(),
		Id:      target.DataID,
		Slot:    int32(target.Slot),
		Rater:   rater,
		Value:   int64(value),
	}
	for _, ri := range m.RatingInit {
		if ri.Slot == target.Slot {
			req.Policy = ri.policy()
		}
	}
	r, err := s.TS.RateObject(ctx, req)
	if err != nil {
		if status.Code(err) == codes.PermissionDenied {
			return RatingInfo{}, &Error{Code: rmc.ResultDataStoreOpNotAllowed, Msg: err.Error()}
		}
		return RatingInfo{}, nexErr(err)
	}
	if !r.GetFound() {
		return RatingInfo{}, notFound("no such object")
	}
	if r.GetLocked() {
		return RatingInfo{}, &Error{Code: rmc.ResultDataStoreOpNotAllowed, Msg: "rating locked"}
	}
	return ratingInfo(r.GetRating()), nil
}

// GetRating returns a single rating slot for an object.
func (s *Store) GetRating(caller uint64, target RatingTarget) (RatingInfo, *Error) {
	info, _, de := s.GetRatingWithLog(caller, target)
	return info, de
}

// GetRatingWithLog returns a rating slot along with the caller's own rating log entry.
func (s *Store) GetRatingWithLog(caller uint64, target RatingTarget) (RatingInfo, RatingLog, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return RatingInfo{}, RatingLog{}, nexErr(err)
	}
	if _, _, de := s.object(ctx, viewer, target.DataID); de != nil {
		return RatingInfo{}, RatingLog{}, de
	}
	r, err := s.TS.GetRatings(ctx, &tspb.GetRatingsRequest{
		Network: s.network(),
		Viewer:  viewer,
		Ids:     []uint64{target.DataID},
		Slots:   []int32{int32(target.Slot)},
		Rater:   viewer,
	})
	if err != nil {
		return RatingInfo{}, RatingLog{}, nexErr(err)
	}
	for _, rt := range r.GetRatings() {
		if rt.GetId() == target.DataID && int8(rt.GetSlot()) == target.Slot {
			rl := RatingLog{
				IsRated:     rt.GetRated(),
				RatingValue: int32(rt.GetRaterValue()),
			}
			if rt.GetRated() {
				rl.PID = caller
			}
			switch ms := rt.GetLockExpiresUnixMs(); {
			case ms < 0:
				rl.LockExpirationTime = time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC)
			case ms > 0:
				rl.LockExpirationTime = time.UnixMilli(ms).UTC()
			}
			return ratingInfo(rt), rl, nil
		}
	}
	return RatingInfo{}, RatingLog{}, notFound("no such rating slot")
}

// GetRatings returns all rating slots per object id, along with per-id errors.
func (s *Store) GetRatings(caller uint64, ids []uint64) ([][]RatingInfoWithSlot, []*Error) {
	out := make([][]RatingInfoWithSlot, len(ids))
	errs := make([]*Error, len(ids))
	if len(ids) == 0 {
		return out, errs
	}
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		de := nexErr(err)
		for i := range errs {
			errs[i] = de
		}
		return out, errs
	}
	r, err := s.TS.GetRatings(ctx, &tspb.GetRatingsRequest{
		Network: s.network(),
		Viewer:  viewer,
		Ids:     ids,
	})
	if err != nil {
		de := nexErr(err)
		for i := range errs {
			errs[i] = de
		}
		return out, errs
	}
	byID := map[uint64][]RatingInfoWithSlot{}
	for _, rt := range r.GetRatings() {
		byID[rt.GetId()] = append(byID[rt.GetId()], RatingInfoWithSlot{
			Slot:   int8(rt.GetSlot()),
			Rating: ratingInfo(rt),
		})
	}
	for i, id := range ids {
		if rs, ok := byID[id]; ok {
			out[i] = rs
			continue
		}
		// Distinguish "object exists with no ratings" from "object not found / not visible".
		if _, _, de := s.object(ctx, viewer, id); de != nil {
			errs[i] = de
		}
	}
	return out, errs
}

// ResetRating clears one rating slot on an object if the caller is allowed to modify it.
func (s *Store) ResetRating(caller uint64, target RatingTarget) *Error {
	return s.resetSlots(caller, target.DataID, []int32{int32(target.Slot)})
}

// ResetRatings clears all rating slots on each object.
func (s *Store) ResetRatings(caller uint64, ids []uint64) []*Error {
	errs := make([]*Error, len(ids))
	for i, id := range ids {
		errs[i] = s.resetSlots(caller, id, nil)
	}
	return errs
}

func (s *Store) resetSlots(caller uint64, dataID uint64, slots []int32) *Error {
	ctx, cancel := s.ctx()
	defer cancel()
	writer, err := s.IDs.Account(ctx, caller)
	if err != nil {
		return nexErr(err)
	}
	_, m, de := s.object(ctx, writer, dataID)
	if de != nil {
		return de
	}
	if de := s.mayModify(caller, m); de != nil {
		return de
	}
	_, err = s.TS.ResetRatings(ctx, &tspb.ResetRatingsRequest{
		Network: s.network(),
		Id:      dataID,
		Writer:  writer,
		Slots:   slots,
	})
	return nexErr(err)
}

// ---- search ----

func (s *Store) searchRequest(ctx context.Context, caller uint64, viewer string, p SearchParam) (*tspb.ListObjectsRequest, bool, error) {
	req := &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		Viewer:         viewer,
		IncludeRatings: true,
	}
	filter := map[string]any{}
	ranges := map[string]any{"data_type": map[string]any{}}

	self := func() bool {
		if viewer == "" {
			return false
		}
		req.Owners = []string{viewer}
		return true
	}
	scope := "all"
	switch p.SearchTarget {
	case SearchTypePublic:
		filter["permission"] = PermPublic
	case SearchTypeOwn, SearchTypeOwnAll, SearchTypePrivate,
		SearchTypeOwnPending, SearchTypeOwnRejected, SearchTypeSend,
		SearchTypeSendFriend, SearchTypeSendSpecified, SearchTypeSendSpecifiedFriend:
		if !self() {
			return nil, true, nil
		}
		scope = "self"
	case SearchTypeFriend:
		scope = "friends"
	case SearchTypeReceived, SearchTypeReceivedSpecified:
		if viewer == "" {
			return nil, true, nil
		}
		req.Received = true
	case SearchTypePublicExcludeOwnAndFriends:
		filter["permission"] = PermPublic
		ex, err := s.friendAccounts(ctx, caller)
		if err != nil {
			return nil, false, err
		}
		if viewer != "" {
			ex = append(ex, viewer)
		}
		req.ExcludeOwners = ex
	}

	switch p.OwnerType {
	case OwnerTypeFriend:
		if scope == "all" {
			scope = "friends"
		}
	case OwnerTypeAnybodyExcludeSpecified:
		ex, err := s.accounts(ctx, p.OwnerIDs)
		if err != nil {
			return nil, false, err
		}
		req.ExcludeOwners = append(req.ExcludeOwners, ex...)
	default:
		if len(p.OwnerIDs) > 0 && scope == "all" {
			owners, err := s.accounts(ctx, p.OwnerIDs)
			if err != nil {
				return nil, false, err
			}
			if len(owners) == 0 {
				return nil, true, nil
			}
			req.Owners = owners
			scope = "owners"
		}
	}

	switch scope {
	case "friends":
		if viewer == "" {
			return nil, true, nil
		}
		req.FriendsOfViewer = true
	case "all":
		req.AllOwners = true
	}

	if len(p.DataTypes) > 0 {
		for _, dt := range p.DataTypes {
			req.Collections = append(req.Collections, collection(dt))
		}
	} else if p.DataType != 0 && p.DataType != 0xFFFF {
		req.Collection = collection(p.DataType)
	}
	if p.ReferDataID != 0 {
		filter["refer_data_id"] = p.ReferDataID
	}
	if len(p.Tags) > 0 {
		filter["tags"] = p.Tags
	}
	ms := func(t time.Time) int64 {
		// nn::nex::DateTime uses 0 and 9999-12-31 23:59:59 (DateTime::Never /
		// Future) as "no bound" sentinels in DataStoreSearchParam (e.g. ACNH
		// 3.0 Slumber Island slot lookup).
		if t.IsZero() || t.Year() >= 9999 {
			return 0
		}
		return t.UTC().UnixMilli()
	}
	req.CreatedAfterMs = ms(p.CreatedAfter)
	req.CreatedBeforeMs = ms(p.CreatedBefore)
	req.UpdatedAfterMs = ms(p.UpdatedAfter)
	req.UpdatedBeforeMs = ms(p.UpdatedBefore)

	col := p.ResultOrderColumn
	switch {
	case col == SortColSize:
		req.Sort = "size"
	case col == SortColCreatedTime:
		req.Sort = "created"
	case col == SortColUpdatedTime:
		req.Sort = "updated"
	case col >= SortColRating0 && col <= SortColRating15:
		req.Sort = fmt.Sprintf("rating:%d", col-SortColRating0)
	case col >= SortColRatingAvg0 && col <= SortColRatingAvg15:
		req.Sort = fmt.Sprintf("rating_avg:%d", col-SortColRatingAvg0)
	default:
		req.Sort = "id"
	}
	if len(req.Sort) > 6 && req.Sort[:6] == "rating" {
		req.MinRatingCount = p.MinimalRatingFrequency
	}
	req.Ascending = p.ResultOrder != SortOrderDesc
	limit := p.Limit
	if limit == 0 || limit > searchLimit {
		limit = searchLimit
	}
	req.Offset = p.Offset
	req.Limit = limit

	if len(filter) > 0 {
		b, _ := json.Marshal(filter)
		req.MetaFilterJson = string(b)
	}
	b, _ := json.Marshal(ranges)
	req.MetaRangeJson = string(b)
	return req, false, nil
}

// Search answers SearchObject / SearchObjectLight: the page of objects and the unpaged total.
func (s *Store) Search(caller uint64, p SearchParam) ([]MetaInfo, uint32, *Error) {
	ctx, cancel := s.ctx()
	defer cancel()
	viewer, err := s.viewer(ctx, caller)
	if err != nil {
		return nil, 0, nexErr(err)
	}
	req, empty, err := s.searchRequest(ctx, caller, viewer, p)
	if err != nil {
		return nil, 0, nexErr(err)
	}
	if empty {
		return nil, 0, nil
	}
	r, err := s.TS.ListObjects(ctx, req)
	if err != nil {
		return nil, 0, nexErr(err)
	}
	out := make([]MetaInfo, 0, len(r.GetObjects()))
	for _, o := range r.GetObjects() {
		m, ok := decodeMeta(o)
		if !ok {
			continue
		}
		mi := metaInfo(o, m)
		mi.FilterByResultOption(p.ResultOption)
		out = append(out, mi)
	}
	return out, r.GetHits(), nil
}
