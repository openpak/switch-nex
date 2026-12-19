// SPDX-License-Identifier: AGPL-3.0-only

// Splatoon 2 Annie's Gear Shop ("Anemo", Murch delivery) and PlayLog battle history.
//
// Wire layouts verified directly from Splatoon 2 v5.5.2 (0100F8F0000A2000) main.bin
// (SeqPlazaVender::cAnemoReceiptCheckServerVender / cAnemoReceiptSendToServerVender,
// DataStoreLogicServerClient vt+0x248 and vt+0x250, parser 0x37d400):
//
//	0x73/0x37 GetAnemoOrder() -> Struct(0){ int32 gearKind, int32 gearId, int32 mainSkill, int32 price }
//	          Any negative field (e.g. -1, -1, -1, -1) means no pending SplatNet Gear Shop order.
//	          gearKind: 0 = Shoes, 1 = Clothes, 2 = Head.
//	0x73/0x38 CompleteAnemoOrder(Struct(0){ int32 gearKind, int32 gearId, int32 mainSkill, int32 price }) -> empty
//	          Called by Murch after the player buys the delivered gear; clears the pending order.
package protocols

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

const (
	s2MaxPlayLogHistory = 50
	s2MaxAnemoOrders    = 4096
)

// AnemoOrder is a pending Splatoon 2 SplatNet / Rewards gear order awaiting pickup from Murch.
type AnemoOrder struct {
	GearKind  int32     `json:"gear_kind"`  // 0=Shoes, 1=Clothes, 2=Head
	GearID    int32     `json:"gear_id"`    // GearInfo_<Kind>.byml ID
	MainSkill int32     `json:"main_skill"` // Skill ID (e.g. 0..13, 100..111, 200=BDU DX, 201=MPU)
	Price     int32     `json:"price"`      // In-game gold coins paid to Murch (0 for Rewards redemptions)
	Source    string    `json:"source,omitempty"`
	Label     string    `json:"label,omitempty"`
	OrderedAt time.Time `json:"ordered_at"`
}

// AnemoStatus is a player's current Murch SplatNet Gear Shop order state.
type AnemoStatus struct {
	Pending        *AnemoOrder `json:"pending"`
	CompletedCount int         `json:"completed_count"`
	LastPickedUpAt *time.Time  `json:"last_picked_up_at,omitempty"`
}

// PlayLogEntry records one uploaded Splatoon 2 PlayLog or battle/Salmon Run completion.
type PlayLogEntry struct {
	ID           string    `json:"id"`
	DataID       uint64    `json:"data_id,omitempty"`
	Kind         string    `json:"kind"` // "playlog", "vs", "salmon_run"
	RecordedAt   time.Time `json:"recorded_at"`
	PayloadBytes int       `json:"payload_bytes"`
	Meta         string    `json:"meta,omitempty"`
}

type s2CompanionStore struct {
	mu       sync.Mutex
	anemo    map[uint64]*AnemoStatus
	playlogs map[uint64][]PlayLogEntry
	seq      uint64
}

func (s *s2CompanionStore) loadAnemoLocked(pid uint64, st AnemoStatus) {
	if s.anemo == nil {
		s.anemo = map[uint64]*AnemoStatus{}
	}
	if _, exists := s.anemo[pid]; !exists && len(s.anemo) >= s2MaxAnemoOrders {
		return
	}
	cp := st
	if st.Pending != nil {
		o := *st.Pending
		cp.Pending = &o
	}
	if st.LastPickedUpAt != nil {
		t := *st.LastPickedUpAt
		cp.LastPickedUpAt = &t
	}
	s.anemo[pid] = &cp
}

func (s *s2CompanionStore) loadPlayLogsLocked(pid uint64, list []PlayLogEntry) {
	if s.playlogs == nil {
		s.playlogs = map[uint64][]PlayLogEntry{}
	}
	if len(list) > s2MaxPlayLogHistory {
		list = list[:s2MaxPlayLogHistory]
	}
	s.playlogs[pid] = append([]PlayLogEntry(nil), list...)
}

// S2AnemoStatus returns a player's pending Murch gear order and completion count.
func (e *Env) S2AnemoStatus(pid uint64) AnemoStatus {
	e.hydrate()
	st := &e.s2Companion
	st.mu.Lock()
	defer st.mu.Unlock()
	cur := st.anemo[pid]
	if cur == nil {
		return AnemoStatus{}
	}
	cp := *cur
	if cur.Pending != nil {
		o := *cur.Pending
		cp.Pending = &o
	}
	if cur.LastPickedUpAt != nil {
		t := *cur.LastPickedUpAt
		cp.LastPickedUpAt = &t
	}
	return cp
}

// SetS2AnemoOrder queues a SplatNet / Rewards gear order for Murch delivery in Splatoon 2.
func (e *Env) SetS2AnemoOrder(pid uint64, order AnemoOrder) error {
	if pid == 0 {
		return errors.New("pid is required")
	}
	if order.GearKind < 0 || order.GearKind > 2 {
		return errors.New("gear_kind must be 0 (Shoes), 1 (Clothes), or 2 (Head)")
	}
	if order.GearID < 0 || order.MainSkill < 0 || order.Price < 0 {
		return errors.New("gear_id, main_skill, and price must be non-negative")
	}
	if len(order.Label) > 120 {
		order.Label = order.Label[:120]
	}
	if len(order.Source) > 32 {
		order.Source = order.Source[:32]
	}
	if order.OrderedAt.IsZero() {
		order.OrderedAt = time.Now().UTC()
	}

	e.hydrate()
	st := &e.s2Companion
	st.mu.Lock()
	if st.anemo == nil {
		st.anemo = map[uint64]*AnemoStatus{}
	}
	cur := st.anemo[pid]
	if cur == nil {
		cur = &AnemoStatus{}
		st.anemo[pid] = cur
	}
	cpOrder := order
	cur.Pending = &cpOrder
	snap := *cur
	snap.Pending = &cpOrder
	st.mu.Unlock()

	e.keepS2Anemo(pid, snap)
	log.Printf("[%s] anemo: queued pid=%s kind=%d gear=%d skill=%d price=%d source=%q",
		e.Name, redact.Tag(pid), order.GearKind, order.GearID, order.MainSkill, order.Price, order.Source)
	return nil
}

// CancelS2AnemoOrder clears a player's pending Murch gear order.
func (e *Env) CancelS2AnemoOrder(pid uint64) {
	e.hydrate()
	st := &e.s2Companion
	st.mu.Lock()
	cur := st.anemo[pid]
	if cur == nil || cur.Pending == nil {
		st.mu.Unlock()
		return
	}
	cur.Pending = nil
	snap := *cur
	st.mu.Unlock()
	e.keepS2Anemo(pid, snap)
}

// S2PlayLogs returns a player's most recent recorded PlayLog / battle entries, newest first.
func (e *Env) S2PlayLogs(pid uint64) []PlayLogEntry {
	e.hydrate()
	st := &e.s2Companion
	st.mu.Lock()
	defer st.mu.Unlock()
	list := st.playlogs[pid]
	if len(list) == 0 {
		return []PlayLogEntry{}
	}
	out := make([]PlayLogEntry, len(list))
	copy(out, list)
	return out
}

func s2GetAnemoOrder(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	status := env.S2AnemoStatus(pid)
	w := rmc.NewWriter()
	w.StructOf(0, func(w *rmc.Writer) {
		if status.Pending == nil {
			// Negative fields tell Murch (0x37d454) there is no pending SplatNet order.
			w.U32(0xffffffff)
			w.U32(0xffffffff)
			w.U32(0xffffffff)
			w.U32(0xffffffff)
			return
		}
		o := status.Pending
		w.U32(uint32(o.GearKind))
		w.U32(uint32(o.GearID))
		w.U32(uint32(o.MainSkill))
		w.U32(uint32(o.Price))
	})
	return success(msg, w.Bytes())
}

func s2CompleteAnemoOrder(env *Env, pid uint64, msg *rmc.RMCMessage) []byte {
	r := rmc.NewReader(msg.Body)
	_, in, err := r.Struct()
	if err != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}
	kindU, e1 := in.U32()
	gearU, e2 := in.U32()
	skillU, e3 := in.U32()
	priceU, e4 := in.U32()
	if e1 != nil || e2 != nil || e3 != nil || e4 != nil {
		return errorResp(msg, rmc.ResultDataStoreInvalidArg)
	}

	env.hydrate()
	st := &env.s2Companion
	now := time.Now().UTC()
	st.mu.Lock()
	if st.anemo == nil {
		st.anemo = map[uint64]*AnemoStatus{}
	}
	cur := st.anemo[pid]
	if cur == nil {
		cur = &AnemoStatus{}
		st.anemo[pid] = cur
	}
	hadPending := cur.Pending != nil
	cur.Pending = nil
	if hadPending {
		cur.CompletedCount++
		cur.LastPickedUpAt = &now
	}
	count := cur.CompletedCount
	snap := *cur
	st.mu.Unlock()

	env.keepS2Anemo(pid, snap)
	log.Printf("[%s] anemo: picked up pid=%s kind=%d gear=%d skill=%d price=%d had_pending=%v",
		env.Name, redact.Tag(pid), int32(kindU), int32(gearU), int32(skillU), int32(priceU), hadPending)

	if hadPending && env.Rewards != nil && pid != 0 {
		env.Rewards.Event(emit.Event{
			ID:     fmt.Sprintf("s2:anemo:%016x:%d:%d:%d", pid, count, int32(kindU), int32(gearU)),
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)},
			Metric: "splatoon2_anemo_pickups",
			Delta:  1,
		})
	}
	return success(msg, nil)
}

func recordS2PlayLog(env *Env, pid uint64, kind string, dataID uint64, payloadBytes int, meta string) {
	if pid == 0 {
		return
	}
	env.hydrate()
	st := &env.s2Companion
	now := time.Now().UTC()
	st.mu.Lock()
	if st.playlogs == nil {
		st.playlogs = map[uint64][]PlayLogEntry{}
	}
	st.seq++
	var evID string
	if dataID != 0 {
		evID = fmt.Sprintf("s2:%s:%016x:%d", kind, pid, dataID)
	} else {
		evID = fmt.Sprintf("s2:%s:%016x:%d:%d", kind, pid, now.Unix(), st.seq)
	}
	entry := PlayLogEntry{
		ID:           evID,
		DataID:       dataID,
		Kind:         kind,
		RecordedAt:   now,
		PayloadBytes: payloadBytes,
		Meta:         meta,
	}
	list := append([]PlayLogEntry{entry}, st.playlogs[pid]...)
	if len(list) > s2MaxPlayLogHistory {
		list = list[:s2MaxPlayLogHistory]
	}
	st.playlogs[pid] = list
	snap := append([]PlayLogEntry(nil), list...)
	st.mu.Unlock()

	env.keepS2PlayLogs(pid, snap)
	if env.Rewards != nil {
		env.Rewards.Event(emit.Event{
			ID:     evID,
			Player: &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)},
			Metric: "splatoon2_battles",
			Delta:  1,
		})
	}
}

func (e *Env) keepS2Anemo(pid uint64, st AnemoStatus) {
	b, err := json.Marshal(st)
	if err != nil {
		return
	}
	e.putBlob(nsS2Anemo, fmt.Sprintf("%x", pid), b)
}

func (e *Env) keepS2PlayLogs(pid uint64, list []PlayLogEntry) {
	b, err := json.Marshal(list)
	if err != nil {
		return
	}
	e.putBlob(nsS2PlayLog, fmt.Sprintf("%x", pid), b)
}
