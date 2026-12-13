package mk8dstore

import (
	"context"
	"encoding/binary"
	"io"
	"sync"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/protocols"
)

// Outside the 192 ranking categories. Never mistake an unknown replay for Mario Circuit.
const unassigned = 65535
const headerSize = 0x388

type replay struct {
	board int
	ms    int64
}

// RaceInfo and RaceTime layouts: Dinostraw/MK8Leaderboards wiki, Ghost Data (Deluxe).
// Ranking categories: kinnay/NintendoClients wiki, Mario Kart 8 Deluxe.
func decodeReplay(b []byte) replay {
	unknown := replay{board: unassigned}
	if len(b) < headerSize {
		return unknown
	}
	u := binary.LittleEndian.Uint32
	cc, track := int(u(b[0x3c:])), int(u(b[0x1cc:]))
	if cc != 2 && cc != 3 {
		return unknown
	}
	var board int
	switch {
	case track >= 16 && track <= 63:
		board = track - 16 + 64*(cc-2)
	case track >= 75 && track <= 106:
		board = 128 + 2*(track-75) + cc - 2
	case track >= 107 && track <= 114:
		board = 48 + 2*(track-107) + cc - 2
	case track >= 115 && track <= 122:
		board = 112 + 2*(track-115) + cc - 2
	default:
		return unknown
	}
	m, s, ms := int(b[0x384]), int(b[0x385]), int(binary.LittleEndian.Uint16(b[0x386:]))
	total := (m*60+s)*1000 + ms
	if m >= 5 || s >= 60 || ms >= 1000 || total == 0 {
		return unknown
	}
	return replay{board, int64(total)}
}

type version struct {
	id, owner uint64
	updated   time.Time
	size      uint32
}
type replayCache struct {
	sync.Mutex
	entries map[version]replay
}

// Cache only decoded fields. Always recheck visibility through the public object APIs.
func (a *API) classify(ctx context.Context, o protocols.MK8DObject) replay {
	if a.CoreDS == nil && a.Blobs == nil {
		// Legacy metadata-only installations have no replay header.
		if o.DataType != 0 && o.DataType < 192 {
			return replay{board: int(o.DataType)}
		}
		return replay{board: unassigned}
	}
	k := version{o.DataID, o.Owner, o.Updated, o.Size}
	a.cache.Lock()
	cached, hit := a.cache.entries[k]
	a.cache.Unlock()
	if hit {
		return cached
	}
	if ctx.Err() != nil {
		return replay{board: unassigned}
	}
	var data []byte
	if a.CoreDS != nil {
		rc, err := a.CoreDS.PublicBody(ctx, o.DataID)
		if err != nil {
			return replay{board: unassigned}
		}
		defer rc.Close()
		data, err = io.ReadAll(io.LimitReader(rc, headerSize))
		if err != nil {
			return replay{board: unassigned}
		}
	} else {
		var ok bool
		data, ok = a.Blobs.Fetch(protocols.MK8DObjectKey(o.DataID), headerSize)
		if !ok {
			return replay{board: unassigned}
		}
	}
	v := decodeReplay(data)
	a.cache.Lock()
	defer a.cache.Unlock()
	if a.cache.entries == nil || len(a.cache.entries) >= 100000 {
		a.cache.entries = make(map[version]replay)
	}
	a.cache.entries[k] = v
	return v
}

// Filter by decoded board before applying the caller's offset and limit.
func (a *API) walkPublic(ctx context.Context, visit func(protocols.MK8DObject, replay)) error {
	const batch = 100
	for offset := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		var objects []protocols.MK8DObject
		var total int
		var err error
		if a.CoreDS != nil {
			var list []coredatastore.Item
			list, total, err = a.CoreDS.PublicList(ctx, coredatastore.PublicQuery{DataType: -1, Limit: batch, Offset: offset})
			for _, it := range list {
				objects = append(objects, coreItemToObject(it))
			}
		} else {
			objects, total, err = a.Store.SearchObjects(ctx, protocols.MK8DSearch{Limit: batch, Offset: offset})
		}
		if err != nil {
			return err
		}
		for _, o := range objects {
			visit(o, a.classify(ctx, o))
		}
		offset += len(objects)
		if len(objects) == 0 || offset >= total {
			return ctx.Err()
		}
	}
}
