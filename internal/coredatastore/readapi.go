package coredatastore

// Anonymous-viewer read helpers for title web APIs (such as Mario Kart 8 Deluxe's OpenKart
// read API on MK8D_API_ADDR): every read runs with an empty viewer, so only public, completed
// DataStore objects can ever be returned.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/openpak/switch-nex/internal/lb"
	tspb "github.com/openpak/switch-nex/internal/titlestoragepb"
)

// Item is a public DataStore object as a title's web API presents it.
type Item struct {
	ID       uint64
	OwnerPID uint64
	Name     string
	Size     uint64
	DataType uint16
	Slot     *int // persistence slot; nil when not persisted
	Tags     []string
	Info     []byte
	ReferID  uint32
	Created  time.Time
	Updated  time.Time
	GetURL   string
}

// PublicQuery selects public objects.
type PublicQuery struct {
	OwnerPID uint64 // 0: anyone
	DataType int    // < 0: any
	Limit    int
	Offset   int
}

func itemFromObject(o *tspb.Object, m meta) Item {
	it := Item{
		ID:       o.GetId(),
		OwnerPID: m.OwnerPID,
		Name:     m.Name,
		Size:     o.GetSize(),
		DataType: m.DataType,
		Tags:     append([]string(nil), m.Tags...),
		Info:     append([]byte(nil), o.GetInfo()...),
		ReferID:  m.ReferDataID,
		Created:  time.UnixMilli(o.GetCreatedUnixMs()).UTC(),
		Updated:  time.UnixMilli(o.GetUpdatedUnixMs()).UTC(),
		GetURL:   o.GetGetUrl(),
	}
	if !o.GetBlob() {
		it.Size = uint64(m.Size)
	}
	if m.PersistenceSlot != NoPersistenceSlot {
		slot := int(m.PersistenceSlot)
		it.Slot = &slot
	}
	if it.Tags == nil {
		it.Tags = []string{}
	}
	return it
}

// PublicList returns one page of public DataStore objects, newest first, and the unpaged total.
func (s *Store) PublicList(ctx context.Context, q PublicQuery) ([]Item, int, error) {
	filter, _ := json.Marshal(map[string]any{"permission": PermPublic})
	ranges, _ := json.Marshal(map[string]any{"data_type": map[string]any{}})
	req := &tspb.ListObjectsRequest{
		Ref:            s.ref(),
		AllOwners:      true,
		MetaFilterJson: string(filter),
		MetaRangeJson:  string(ranges),
		Sort:           "updated",
		Offset:         uint32(max(q.Offset, 0)),
		Limit:          uint32(max(q.Limit, 0)),
	}
	if q.DataType >= 0 {
		req.Collection = collection(uint16(q.DataType))
	}
	if q.OwnerPID != 0 {
		owner, err := s.IDs.Account(ctx, q.OwnerPID)
		if errors.Is(err, lb.ErrNoLink) {
			return nil, 0, nil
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
	out := make([]Item, 0, len(r.GetObjects()))
	for _, o := range r.GetObjects() {
		if m, ok := decodeMeta(o); ok {
			out = append(out, itemFromObject(o, m))
		}
	}
	return out, int(r.GetHits()), nil
}

// PublicObject returns one public DataStore object; found is false for missing or non-public rows.
func (s *Store) PublicObject(ctx context.Context, id uint64) (Item, bool, error) {
	r, err := s.TS.GetObjectByID(ctx, &tspb.GetObjectByIDRequest{
		Network: s.network(),
		Id:      id,
	})
	if err != nil || !r.GetFound() {
		return Item{}, false, err
	}
	m, ok := decodeMeta(r.GetObject())
	if !ok || m.Permission != PermPublic {
		return Item{}, false, nil
	}
	return itemFromObject(r.GetObject(), m), true, nil
}

// LatestOwnerGhost returns the newest public object id for (ownerPID, dataType), or ok=false.
func (s *Store) LatestOwnerGhost(ctx context.Context, ownerPID uint64, dataType uint16) (uint64, bool, error) {
	items, _, err := s.PublicList(ctx, PublicQuery{OwnerPID: ownerPID, DataType: int(dataType), Limit: 1})
	if err != nil || len(items) == 0 {
		return 0, false, err
	}
	return items[0].ID, true, nil
}

// GhostCounts returns the count of public DataStore objects per data type.
func (s *Store) GhostCounts(ctx context.Context) (map[int64]int, error) {
	out := map[int64]int{}
	q := PublicQuery{DataType: -1, Limit: 1000}
	for page := 0; page < 50; page++ {
		q.Offset = page * q.Limit
		items, total, err := s.PublicList(ctx, q)
		if err != nil {
			return nil, err
		}
		for _, it := range items {
			out[int64(it.DataType)]++
		}
		if len(items) == 0 || q.Offset+len(items) >= total {
			break
		}
	}
	return out, nil
}

// ErrNoBody means the public object exists but has no blob body in title-storage.
var ErrNoBody = errors.New("coredatastore: object has no body")

// PublicBody fetches a public object's body through its presigned GET URL.
func (s *Store) PublicBody(ctx context.Context, id uint64) (io.ReadCloser, error) {
	it, ok, err := s.PublicObject(ctx, id)
	if err != nil {
		return nil, err
	}
	if !ok || it.GetURL == "" {
		return nil, ErrNoBody
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, it.GetURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		return nil, fmt.Errorf("coredatastore: body fetch: HTTP %d", resp.StatusCode)
	}
	return resp.Body, nil
}
