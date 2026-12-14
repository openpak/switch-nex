// SPDX-License-Identifier: AGPL-3.0-only
package protocols

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	emit "github.com/openpak/rewards-emit"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

// ARMS Party Crash constants binary-verified in ARMS v5.5.1 (main / arms.elf):
//   - Utility::GetIntegerSettings(2) reads keys 0..9 (key 1 = YYMMDDHHMM u32,
//     key 2 = duration minutes in 1..4320, key 0 = festa id in 1..100) + optional 1070.
//   - DataStore RateObjectWithPosting (0x2B) & GetRating (0x10)/GetRatings (0x11)
//     target dataId = 900000 + FestaID with slots 0..2 and name "FestaScore".
const (
	armsMinFestaID        uint32 = 1
	armsMaxFestaID        uint32 = 100
	armsMaxDurationMin    uint32 = 4320
	armsMaxFighterIndex   uint32 = 14
	armsFestaDataIDOffset uint64 = 900000
	armsFestaSlots               = 3
	armsFestaMaxDelta            = 500
	armsIntSettingsFesta  uint32 = 2
)

// ErrBadArmsFesta marks an invalid ARMS Party Crash definition.
var ErrBadArmsFesta = errors.New("invalid arms party crash definition")

// ArmsFestaDef defines one scheduled ARMS Party Crash event.
type ArmsFestaDef struct {
	ID              uint32    `json:"id"`
	Title           string    `json:"title,omitempty"`
	Start           time.Time `json:"start"`
	DurationMinutes uint32    `json:"duration_minutes"`
	ThemeID         uint32    `json:"theme_id,omitempty"`
	Seed            uint32    `json:"seed,omitempty"`
	FighterA        uint32    `json:"fighter_a"`
	FighterB        uint32    `json:"fighter_b"`
	FighterAName    string    `json:"fighter_a_name,omitempty"`
	FighterBName    string    `json:"fighter_b_name,omitempty"`
	Param7          *uint32   `json:"param7,omitempty"`
	Param8          uint32    `json:"param8,omitempty"`
	Param9          uint32    `json:"param9,omitempty"`
	BonusSalt       uint32    `json:"bonus_salt,omitempty"`
}

// Validate normalizes defaults and checks all ARMS v5.5.1 client bounds.
func (d *ArmsFestaDef) Validate() error {
	d.Title = strings.TrimSpace(d.Title)
	d.FighterAName = strings.TrimSpace(d.FighterAName)
	d.FighterBName = strings.TrimSpace(d.FighterBName)
	if d.ID < armsMinFestaID || d.ID > armsMaxFestaID {
		return fmt.Errorf("%w: id must be in 1..%d", ErrBadArmsFesta, armsMaxFestaID)
	}
	if d.Start.IsZero() {
		return fmt.Errorf("%w: start is required", ErrBadArmsFesta)
	}
	d.Start = d.Start.UTC()
	if y := d.Start.Year(); y < 2000 || y > 2042 {
		return fmt.Errorf("%w: start year %d must be in 2000..2042 for YYMMDDHHMM encoding", ErrBadArmsFesta, y)
	}
	if d.DurationMinutes < 1 || d.DurationMinutes > armsMaxDurationMin {
		return fmt.Errorf("%w: duration_minutes must be in 1..%d", ErrBadArmsFesta, armsMaxDurationMin)
	}
	if d.FighterA > armsMaxFighterIndex || d.FighterB > armsMaxFighterIndex {
		return fmt.Errorf("%w: fighter index must be in 0..%d", ErrBadArmsFesta, armsMaxFighterIndex)
	}
	if d.FighterA == d.FighterB {
		return fmt.Errorf("%w: fighter_a and fighter_b must differ", ErrBadArmsFesta)
	}
	if d.Param7 == nil {
		one := uint32(1)
		d.Param7 = &one
	}
	return nil
}

// End returns the UTC end timestamp of the Party Crash window.
func (d ArmsFestaDef) End() time.Time {
	return d.Start.UTC().Add(time.Duration(d.DurationMinutes) * time.Minute)
}

// IntegerSettings returns the ARMS Utility::GetIntegerSettings(2) key map.
func (d ArmsFestaDef) IntegerSettings() map[uint16]uint32 {
	t := d.Start.UTC()
	startCode := uint32((t.Year()-2000)*100_000_000 + int(t.Month())*1_000_000 + t.Day()*10_000 + t.Hour()*100 + t.Minute())
	p7 := uint32(1)
	if d.Param7 != nil {
		p7 = *d.Param7
	}
	m := map[uint16]uint32{
		0: d.ID,
		1: startCode,
		2: d.DurationMinutes,
		3: d.ThemeID,
		4: d.Seed,
		5: d.FighterA,
		6: d.FighterB,
		7: p7,
		8: d.Param8,
		9: d.Param9,
	}
	if d.BonusSalt != 0 {
		m[1070] = d.BonusSalt
	}
	return m
}

// ArmsSlotSummary is the total points and rating count in one DataStore slot.
type ArmsSlotSummary struct {
	Total int64  `json:"total"`
	Count uint32 `json:"count"`
}

// ArmsFestaView is the JSON status representation of one Party Crash.
type ArmsFestaView struct {
	ID              uint32                           `json:"id"`
	Title           string                           `json:"title"`
	Phase           string                           `json:"phase"`
	Start           time.Time                        `json:"start"`
	End             time.Time                        `json:"end"`
	DurationMinutes uint32                           `json:"duration_minutes"`
	ThemeID         uint32                           `json:"theme_id"`
	Seed            uint32                           `json:"seed"`
	FighterA        uint32                           `json:"fighter_a"`
	FighterB        uint32                           `json:"fighter_b"`
	FighterAName    string                           `json:"fighter_a_name,omitempty"`
	FighterBName    string                           `json:"fighter_b_name,omitempty"`
	Participants    int                              `json:"participants"`
	SlotTotals      [armsFestaSlots]ArmsSlotSummary  `json:"slot_totals"`
	Leader          *int                             `json:"leader"`
	IntegerSettings map[uint16]uint32                `json:"integer_settings"`
}

// ArmsFestaParticipant summarizes one player's Party Crash submissions.
type ArmsFestaParticipant struct {
	Subject     string `json:"subject"`
	Team        uint8  `json:"team"`
	Points      int64  `json:"points"`
	Submissions uint32 `json:"submissions"`
}

type armsPlayerStat struct {
	Team        uint8  `json:"team"`
	Points      int64  `json:"points"`
	Submissions uint32 `json:"submissions"`
}

type armsFestaTally struct {
	slots   [armsFestaSlots]ArmsSlotSummary
	players map[uint64]armsPlayerStat
}

type armsFestaStore struct {
	mu      sync.Mutex
	defs    map[uint32]ArmsFestaDef
	tallies map[uint32]*armsFestaTally
}

func (s *armsFestaStore) tally(id uint32, create bool) *armsFestaTally {
	if s.tallies == nil {
		s.tallies = map[uint32]*armsFestaTally{}
	}
	t := s.tallies[id]
	if t == nil && create {
		t = &armsFestaTally{players: map[uint64]armsPlayerStat{}}
		s.tallies[id] = t
	}
	return t
}

func armsFestaPhase(def ArmsFestaDef, now time.Time) string {
	end := def.End()
	switch {
	case now.Before(def.Start):
		return "scheduled"
	case !now.Before(def.Start) && now.Before(end):
		return "live"
	default:
		return "ended"
	}
}

func buildArmsFestaView(def ArmsFestaDef, tl *armsFestaTally, now time.Time) ArmsFestaView {
	v := ArmsFestaView{
		ID:              def.ID,
		Title:           def.Title,
		Phase:           armsFestaPhase(def, now),
		Start:           def.Start.UTC(),
		End:             def.End().UTC(),
		DurationMinutes: def.DurationMinutes,
		ThemeID:         def.ThemeID,
		Seed:            def.Seed,
		FighterA:        def.FighterA,
		FighterB:        def.FighterB,
		FighterAName:    def.FighterAName,
		FighterBName:    def.FighterBName,
		IntegerSettings: def.IntegerSettings(),
	}
	if v.Title == "" {
		v.Title = fmt.Sprintf("Party Crash #%d", def.ID)
	}
	if tl != nil {
		v.SlotTotals = tl.slots
		v.Participants = len(tl.players)
		a, b := tl.slots[0].Total, tl.slots[1].Total
		if a > b && a > 0 {
			z := 0
			v.Leader = &z
		} else if b > a && b > 0 {
			o := 1
			v.Leader = &o
		}
	}
	return v
}

// ArmsIntegerSettings implements Utility::GetIntegerSettings for ARMS.
// Index 2 serves the currently live or next upcoming Party Crash parameters.
func (e *Env) ArmsIntegerSettings(index uint32) (map[uint16]uint32, uint32) {
	if index != armsIntSettingsFesta {
		return map[uint16]uint32{}, 0
	}
	e.hydrate()
	now := time.Now().UTC()
	st := &e.armsFests
	st.mu.Lock()
	defer st.mu.Unlock()
	var live *ArmsFestaDef
	var upcoming *ArmsFestaDef
	for _, def := range st.defs {
		end := def.End()
		if !end.After(now) {
			continue
		}
		dCopy := def
		if !now.Before(def.Start) {
			if live == nil || def.Start.Before(live.Start) {
				live = &dCopy
			}
		} else if upcoming == nil || def.Start.Before(upcoming.Start) {
			upcoming = &dCopy
		}
	}
	if live != nil {
		return live.IntegerSettings(), 0
	}
	if upcoming != nil {
		return upcoming.IntegerSettings(), 0
	}
	return map[uint16]uint32{}, 0
}

// UpsertArmsFesta validates and stores one Party Crash schedule.
func (e *Env) UpsertArmsFesta(def ArmsFestaDef) (ArmsFestaView, error) {
	if err := def.Validate(); err != nil {
		return ArmsFestaView{}, err
	}
	e.hydrate()
	st := &e.armsFests
	st.mu.Lock()
	if st.defs == nil {
		st.defs = map[uint32]ArmsFestaDef{}
	}
	st.defs[def.ID] = def
	tl := st.tally(def.ID, false)
	view := buildArmsFestaView(def, tl, time.Now().UTC())
	st.mu.Unlock()
	if b, err := json.Marshal(def); err == nil {
		e.putBlob(nsArmsFests, strconv.FormatUint(uint64(def.ID), 10), b)
	}
	return view, nil
}

// DeleteArmsFesta removes a scheduled Party Crash definition.
func (e *Env) DeleteArmsFesta(id uint32) bool {
	e.hydrate()
	st := &e.armsFests
	st.mu.Lock()
	_, ok := st.defs[id]
	if ok {
		delete(st.defs, id)
	}
	st.mu.Unlock()
	if ok {
		e.deleteBlob(nsArmsFests, strconv.FormatUint(uint64(id), 10))
	}
	return ok
}

// ArmsFestaViews returns all known Party Crashes sorted newest/highest ID first.
func (e *Env) ArmsFestaViews() []ArmsFestaView {
	e.hydrate()
	now := time.Now().UTC()
	st := &e.armsFests
	st.mu.Lock()
	defer st.mu.Unlock()
	out := make([]ArmsFestaView, 0, len(st.defs))
	for _, def := range st.defs {
		out = append(out, buildArmsFestaView(def, st.tally(def.ID, false), now))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out
}

// ArmsFestaParticipants lists recorded Party Crash participants for Rewards grants.
func (e *Env) ArmsFestaParticipants(id uint32) []ArmsFestaParticipant {
	e.hydrate()
	st := &e.armsFests
	st.mu.Lock()
	defer st.mu.Unlock()
	tl := st.tally(id, false)
	if tl == nil {
		return []ArmsFestaParticipant{}
	}
	out := make([]ArmsFestaParticipant, 0, len(tl.players))
	for pid, ps := range tl.players {
		out = append(out, ArmsFestaParticipant{
			Subject:     fmt.Sprintf("%016x", pid),
			Team:        ps.Team,
			Points:      ps.Points,
			Submissions: ps.Submissions,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Points != out[j].Points {
			return out[i].Points > out[j].Points
		}
		return out[i].Subject < out[j].Subject
	})
	return out
}

func armsFestaIDFromDataID(dataID uint64) (uint32, bool) {
	if dataID <= armsFestaDataIDOffset || dataID > armsFestaDataIDOffset+uint64(armsMaxFestaID) {
		return 0, false
	}
	return uint32(dataID - armsFestaDataIDOffset), true
}

func (e *Env) applyArmsRating(pid uint64, festaID uint32, slot int8, val int32) (coredatastore.RatingInfo, uint32) {
	if slot < 0 || int(slot) >= armsFestaSlots {
		return coredatastore.RatingInfo{}, rmc.ResultDataStoreInvalidArg
	}
	e.hydrate()
	st := &e.armsFests
	st.mu.Lock()
	tl := st.tally(festaID, true)
	tl.slots[slot].Total += int64(val)
	tl.slots[slot].Count++
	slotSummary := tl.slots[slot]
	allSlots := tl.slots
	var ps armsPlayerStat
	var seq uint32
	if pid != 0 {
		ps = tl.players[pid]
		if slot == 0 || slot == 1 {
			ps.Team = uint8(slot)
		}
		ps.Points += int64(val)
		ps.Submissions++
		seq = ps.Submissions
		tl.players[pid] = ps
	}
	st.mu.Unlock()

	if b, err := json.Marshal(allSlots); err == nil {
		e.putBlob(nsArmsFestSum, strconv.FormatUint(uint64(festaID), 10), b)
	}
	if pid != 0 {
		if b, err := json.Marshal(ps); err == nil {
			e.putBlob(nsArmsFestPlayer, fmt.Sprintf("%d/%x", festaID, pid), b)
		}
		if e.Rewards != nil {
			who := &emit.Identity{Namespace: "switch", Subject: fmt.Sprintf("%016x", pid)}
			e.Rewards.Event(emit.Event{
				ID:     fmt.Sprintf("arms:fest:%d:%d", festaID, pid),
				Metric: "arms_party_crash_joined",
				Player: who,
				Keys:   []string{fmt.Sprintf("arms:%d", festaID)},
			})
			if val > 0 {
				delta := min(int(val), armsFestaMaxDelta)
				e.Rewards.Event(emit.Event{
					ID:     fmt.Sprintf("arms:fest:%d:%d:p%d", festaID, pid, seq),
					Metric: "arms_party_crash_points",
					Player: who,
					Delta:  delta,
				})
			}
		}
	}
	return coredatastore.RatingInfo{TotalValue: slotSummary.Total, Count: slotSummary.Count}, 0
}

func (e *Env) readArmsRatings(festaID uint32) [armsFestaSlots]coredatastore.RatingInfo {
	e.hydrate()
	st := &e.armsFests
	st.mu.Lock()
	defer st.mu.Unlock()
	var out [armsFestaSlots]coredatastore.RatingInfo
	if tl := st.tally(festaID, false); tl != nil {
		for i, s := range tl.slots {
			out[i] = coredatastore.RatingInfo{TotalValue: s.Total, Count: s.Count}
		}
	}
	return out
}

// armsDataStore handles ARMS Party Crash DataStore rating traffic targeting dataId 900001..900100.
func armsDataStore(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	r := rmc.NewReader(msg.Body)
	bad := func() ([]byte, bool) { return errorResp(msg, rmc.ResultDataStoreInvalidArg), true }
	var pid uint64
	if c != nil {
		pid = c.PID
	}

	switch msg.MethodID {
	case 0x0F, 0x2B: // RateObject / RateObjectWithPosting
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return nil, false
		}
		festaID, ok := armsFestaIDFromDataID(target.DataID)
		if !ok {
			return nil, false
		}
		val, err := readCoreRateParam(r)
		if err != nil {
			return bad()
		}
		if msg.MethodID == 0x2B {
			if _, err := readCorePreparePost(r); err != nil {
				return bad()
			}
		}
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		ri, code := env.applyArmsRating(pid, festaID, target.Slot, val)
		if code != 0 {
			return errorResp(msg, code), true
		}
		if !fetch {
			ri = coredatastore.RatingInfo{}
		}
		log.Printf("[%s] arms-festa: rate pid=%s fest=%d slot=%d val=%d", env.Name, redact.Tag(pid), festaID, target.Slot, val)
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, ri)
		return success(msg, w.Bytes()), true

	case 0x28, 0x2C: // RateObjects / RateObjectsWithPosting
		tn, err := r.ListHeader()
		if err != nil || tn == 0 || tn > 100 {
			return nil, false
		}
		targets := make([]coredatastore.RatingTarget, tn)
		hasFesta := false
		for i := range tn {
			t, err := readCoreRatingTarget(r)
			if err != nil {
				return bad()
			}
			if _, ok := armsFestaIDFromDataID(t.DataID); ok {
				hasFesta = true
			}
			targets[i] = t
		}
		if !hasFesta {
			return nil, false
		}
		pn, err := r.ListHeader()
		if err != nil || pn != tn {
			return bad()
		}
		vals := make([]int32, pn)
		for i := range pn {
			v, err := readCoreRateParam(r)
			if err != nil {
				return bad()
			}
			vals[i] = v
		}
		if msg.MethodID == 0x2C {
			ppn, err := r.ListHeader()
			if err != nil || ppn != tn {
				return bad()
			}
			for range ppn {
				if _, err := readCorePreparePost(r); err != nil {
					return bad()
				}
			}
		}
		_, _ = r.Bool() // transactional
		fetch, err := r.Bool()
		if err != nil {
			return bad()
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(targets))
		count := 0
		for i, t := range targets {
			festaID, ok := armsFestaIDFromDataID(t.DataID)
			if !ok {
				results.U32(rmc.ResultDataStoreNotFound | rmc.ErrorCodeBit)
				continue
			}
			ri, code := env.applyArmsRating(pid, festaID, t.Slot, vals[i])
			if code != 0 {
				results.U32(code | rmc.ErrorCodeBit)
				continue
			}
			results.U32(resultSuccess)
			if fetch {
				writeCoreRatingInfo(list, ri)
				count++
			}
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true

	case 0x10: // GetRating(DataStoreRatingTarget, u64 accessPassword)
		target, err := readCoreRatingTarget(r)
		if err != nil {
			return nil, false
		}
		festaID, ok := armsFestaIDFromDataID(target.DataID)
		if !ok {
			return nil, false
		}
		if target.Slot < 0 || int(target.Slot) >= armsFestaSlots {
			return errorResp(msg, rmc.ResultDataStoreInvalidArg), true
		}
		slots := env.readArmsRatings(festaID)
		w := rmc.NewWriter()
		writeCoreRatingInfo(w, slots[target.Slot])
		return success(msg, w.Bytes()), true

	case 0x11: // GetRatings(List<u64> dataIds, u64 accessPassword)
		ids, err := readU64List(r, 100)
		if err != nil || len(ids) == 0 {
			return nil, false
		}
		hasFesta := false
		for _, id := range ids {
			if _, ok := armsFestaIDFromDataID(id); ok {
				hasFesta = true
				break
			}
		}
		if !hasFesta {
			return nil, false
		}
		list, results := rmc.NewWriter(), rmc.NewWriter()
		results.List(len(ids))
		count := 0
		for _, id := range ids {
			festaID, ok := armsFestaIDFromDataID(id)
			if !ok {
				results.U32(rmc.ResultDataStoreNotFound | rmc.ErrorCodeBit)
				continue
			}
			slots := env.readArmsRatings(festaID)
			list.List(armsFestaSlots)
			for slot := range armsFestaSlots {
				list.U8(uint8(slot))
				writeCoreRatingInfo(list, slots[slot])
			}
			results.U32(resultSuccess)
			count++
		}
		w := rmc.NewWriter()
		w.List(count)
		w.Raw(list.Bytes())
		w.Raw(results.Bytes())
		return success(msg, w.Bytes()), true
	}
	return nil, false
}
