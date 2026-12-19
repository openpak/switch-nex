// SPDX-License-Identifier: AGPL-3.0-only

// Splatoon 2's League Battle, X Power, and Event Match methods on Ranking (0x70).
//
// Wire layouts verified directly from Splatoon 2 v5.5.2 (0100F8F0000A2000) main.bin
// RankingProtocolClient (ExtractCallSpecificResults + per-method Add/Extract DDL):
//
//	0x10 (16) UploadLeaguePoint(LeaguePointUploadParam) -> empty
//	0x11 (17) GetLeagueResult(leagueId String, tagId u64) -> LeagueResult
//	0x16 (22) UploadXPower(XPowerUploadParam) -> XPowerRankData
//	0x17 (23) GetXPowerRanking(list<XPowerRankingParam>) -> list<XPowerRanking>
//	0x18 (24) UploadEventMatchResult(EventMatchResult) -> empty
//	0x19 (25) GetEventMatchResult(eventId u32) -> list<EventMatchResult>
//	0x1A (26) AcquireEventMatchRight(EventMatchRightParam) -> empty
//
// State is stored in memory behind s2RankingStore and written through to the score
// store's blob table (persist.go) so League, X Power, and Event Match records survive
// container restarts.
package protocols

import (
	"encoding/json"
	"fmt"
	"log"
	"sort"
	"sync"

	"github.com/openpak/switch-nex/internal/scorestore"
	"github.com/openpak/switch-nex/prudplite"
	"github.com/openpak/switch-nex/redact"
	"github.com/openpak/switch-nex/rmc"
)

const (
	methodRankingS2UploadLeaguePoint      uint32 = 0x10
	methodRankingS2GetLeagueResult        uint32 = 0x11
	methodRankingS2UploadXPower           uint32 = 0x16
	methodRankingS2GetXPowerRanking       uint32 = 0x17
	methodRankingS2UploadEventMatchResult uint32 = 0x18
	methodRankingS2GetEventMatchResult    uint32 = 0x19
	methodRankingS2AcquireEventMatchRight uint32 = 0x1A

	s2MaxLeagues        = 128
	s2MaxLeagueTeams    = 512
	s2MaxLeagueMembers  = 8
	s2MaxXPowerSeasons  = 64
	s2MaxXPowerPlayers  = 2000
	s2MaxXPowerPage     = 500
	s2MaxEventMatches   = 64
	s2MaxEventResults   = 64
	s2MaxEventEntries   = 64
	s2MaxRightPIDs      = 64
	s2MaxRankingString  = 128
	s2MaxRankingAppBuf  = 4096
)

type s2LeagueMember struct {
	PID      uint64 `json:"pid"`
	UniqueID uint64 `json:"unique_id"`
	Param    uint32 `json:"param"`
}

type s2LeagueRecord struct {
	TagID      uint64           `json:"tag_id"`
	LeagueType uint8            `json:"league_type"`
	LeagueID   string           `json:"league_id"`
	Point      uint32           `json:"point"`
	BestPoint  uint32           `json:"best_point"`
	Members    []s2LeagueMember `json:"members"`
	AppBuffer  []byte           `json:"app_buffer,omitempty"`
}

type s2XPowerEntry struct {
	PID       uint64 `json:"pid"`
	UniqueID  uint64 `json:"unique_id"`
	SeasonID  string `json:"season_id"`
	Rule      uint8  `json:"rule"`
	Name      string `json:"name"`
	XPower    uint32 `json:"x_power"`
	BestPower uint32 `json:"best_power"`
	WeaponID  uint32 `json:"weapon_id"`
	Param2    uint32 `json:"param2"`
	AppBuffer []byte `json:"app_buffer,omitempty"`
}

type s2EventEntry struct {
	Name string `json:"name"`
	Data []byte `json:"data,omitempty"`
}

type s2EventResult struct {
	EventID   uint32         `json:"event_id"`
	Flag      uint8          `json:"flag"`
	Entries   []s2EventEntry `json:"entries"`
	Timestamp uint64         `json:"timestamp"`
	Label     string         `json:"label"`
	Uploader  uint64         `json:"uploader"`
}

type s2RankingStore struct {
	mu          sync.Mutex
	leagues     map[string]map[uint64]*s2LeagueRecord // leagueId -> tagId -> record
	xpowers     map[string]map[uint64]*s2XPowerEntry  // "<seasonId>/<rule>" -> pid -> entry
	events      map[uint32][]s2EventResult            // eventId -> results
	eventRights map[uint32]map[uint64]uint8           // eventId -> pid -> flag
}

// LeagueTeamView is the read-only JSON summary of one League Battle team entry.
type LeagueTeamView struct {
	TagID      uint64   `json:"tag_id"`
	LeagueType uint8    `json:"league_type"`
	Rank       uint32   `json:"rank"`
	Point      uint32   `json:"point"`
	BestPoint  uint32   `json:"best_point"`
	Members    int      `json:"members"`
	Players    []string `json:"players,omitempty"`
}

// LeagueBoardView is the read-only JSON summary of one League Battle rotation.
type LeagueBoardView struct {
	LeagueID string           `json:"league_id"`
	Teams    []LeagueTeamView `json:"teams"`
}

// XPowerPlayerView is the read-only JSON summary of one ranked X Power entry.
type XPowerPlayerView struct {
	Subject   string `json:"subject"`
	Name      string `json:"name,omitempty"`
	Rank      uint32 `json:"rank"`
	XPower    uint32 `json:"x_power"`
	BestPower uint32 `json:"best_power"`
	WeaponID  uint32 `json:"weapon_id"`
}

// XPowerBoardView is the read-only JSON summary of one X Rank season/rule board.
type XPowerBoardView struct {
	SeasonID string             `json:"season_id"`
	Rule     uint8              `json:"rule"`
	Players  []XPowerPlayerView `json:"players"`
}

func s2XPowerKey(seasonID string, rule uint8) string {
	return fmt.Sprintf("%s/%d", seasonID, rule)
}

func (s *s2RankingStore) loadLeagueLocked(rec s2LeagueRecord) {
	if s.leagues == nil {
		s.leagues = map[string]map[uint64]*s2LeagueRecord{}
	}
	board := s.leagues[rec.LeagueID]
	if board == nil {
		if len(s.leagues) >= s2MaxLeagues {
			return
		}
		board = map[uint64]*s2LeagueRecord{}
		s.leagues[rec.LeagueID] = board
	}
	if _, exists := board[rec.TagID]; !exists && len(board) >= s2MaxLeagueTeams {
		return
	}
	cp := rec
	board[rec.TagID] = &cp
}

func (s *s2RankingStore) loadXPowerLocked(en s2XPowerEntry) {
	if s.xpowers == nil {
		s.xpowers = map[string]map[uint64]*s2XPowerEntry{}
	}
	k := s2XPowerKey(en.SeasonID, en.Rule)
	board := s.xpowers[k]
	if board == nil {
		if len(s.xpowers) >= s2MaxXPowerSeasons*4 {
			return
		}
		board = map[uint64]*s2XPowerEntry{}
		s.xpowers[k] = board
	}
	if _, exists := board[en.PID]; !exists && len(board) >= s2MaxXPowerPlayers {
		return
	}
	cp := en
	board[en.PID] = &cp
}

func (s *s2RankingStore) loadEventLocked(eventID uint32, res []s2EventResult) {
	if s.events == nil {
		s.events = map[uint32][]s2EventResult{}
	}
	if _, exists := s.events[eventID]; !exists && len(s.events) >= s2MaxEventMatches {
		return
	}
	if len(res) > s2MaxEventResults {
		res = res[len(res)-s2MaxEventResults:]
	}
	s.events[eventID] = append([]s2EventResult(nil), res...)
}

// LeagueViews returns recorded Splatoon 2 League Battle leaderboards, newest league ID first.
// When resolveName is non-nil, resolved player display names are attached per team.
func (e *Env) LeagueViews(resolveName func(uint64) string) []LeagueBoardView {
	e.hydrate()
	st := &e.s2Ranking
	st.mu.Lock()
	defer st.mu.Unlock()
	ids := make([]string, 0, len(st.leagues))
	for id := range st.leagues {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] > ids[j] })
	out := make([]LeagueBoardView, 0, len(ids))
	for _, id := range ids {
		ranked := sortedLeagueRecords(st.leagues[id])
		teams := make([]LeagueTeamView, 0, len(ranked))
		for i, r := range ranked {
			var players []string
			if resolveName != nil && len(r.Members) > 0 {
				seen := map[uint64]bool{}
				for _, m := range r.Members {
					if m.PID == 0 || seen[m.PID] {
						continue
					}
					seen[m.PID] = true
					if name := resolveName(m.PID); name != "" {
						players = append(players, name)
					}
				}
			}
			teams = append(teams, LeagueTeamView{
				TagID:      r.TagID,
				LeagueType: r.LeagueType,
				Rank:       uint32(i + 1),
				Point:      r.Point,
				BestPoint:  r.BestPoint,
				Members:    len(r.Members),
				Players:    players,
			})
		}
		out = append(out, LeagueBoardView{LeagueID: id, Teams: teams})
	}
	return out
}

// XPowerViews returns recorded Splatoon 2 X Rank leaderboards, newest season first.
func (e *Env) XPowerViews() []XPowerBoardView {
	e.hydrate()
	st := &e.s2Ranking
	st.mu.Lock()
	defer st.mu.Unlock()
	type boardRef struct {
		season string
		rule   uint8
		key    string
	}
	var refs []boardRef
	for k, board := range st.xpowers {
		for _, en := range board {
			refs = append(refs, boardRef{season: en.SeasonID, rule: en.Rule, key: k})
			break
		}
	}
	sort.Slice(refs, func(i, j int) bool {
		if refs[i].season != refs[j].season {
			return refs[i].season > refs[j].season
		}
		return refs[i].rule < refs[j].rule
	})
	out := make([]XPowerBoardView, 0, len(refs))
	for _, ref := range refs {
		ranked := sortedXPowerEntries(st.xpowers[ref.key], false)
		players := make([]XPowerPlayerView, 0, len(ranked))
		for i, en := range ranked {
			players = append(players, XPowerPlayerView{
				Subject:   fmt.Sprintf("%016x", en.PID),
				Name:      en.Name,
				Rank:      uint32(i + 1),
				XPower:    en.XPower,
				BestPower: en.BestPower,
				WeaponID:  en.WeaponID,
			})
		}
		out = append(out, XPowerBoardView{SeasonID: ref.season, Rule: ref.rule, Players: players})
	}
	return out
}

func sortedLeagueRecords(board map[uint64]*s2LeagueRecord) []*s2LeagueRecord {
	out := make([]*s2LeagueRecord, 0, len(board))
	for _, rec := range board {
		out = append(out, rec)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].BestPoint != out[j].BestPoint {
			return out[i].BestPoint > out[j].BestPoint
		}
		if out[i].Point != out[j].Point {
			return out[i].Point > out[j].Point
		}
		return out[i].TagID < out[j].TagID
	})
	return out
}

func sortedXPowerEntries(board map[uint64]*s2XPowerEntry, byBest bool) []*s2XPowerEntry {
	out := make([]*s2XPowerEntry, 0, len(board))
	for _, en := range board {
		out = append(out, en)
	}
	sort.Slice(out, func(i, j int) bool {
		pi, pj := out[i].XPower, out[j].XPower
		if byBest {
			pi, pj = out[i].BestPower, out[j].BestPower
		}
		if pi != pj {
			return pi > pj
		}
		return out[i].PID < out[j].PID
	})
	return out
}

func writeLeagueRecord(w *rmc.Writer, rec *s2LeagueRecord) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U64(rec.TagID)
		w.U8(rec.LeagueType)
		w.String(rec.LeagueID)
		w.U32(rec.Point)
		w.List(len(rec.Members))
		for _, m := range rec.Members {
			w.U64(m.PID)
			w.StructOf(0, func(w *rmc.Writer) {
				w.U64(m.UniqueID)
				w.U32(m.Param)
			})
		}
		w.QBuffer(rec.AppBuffer)
	})
}

func writeXPowerRankData(w *rmc.Writer, en *s2XPowerEntry, rank uint32, useBest bool) {
	w.StructOf(0, func(w *rmc.Writer) {
		if en == nil {
			w.U64(0)
			w.U64(0)
			w.U32(0)
			w.U32(0)
			w.String("")
			w.U8(0)
			w.U32(0)
			w.U32(0)
			w.U32(0)
			w.QBuffer(nil)
			return
		}
		pw := en.XPower
		if useBest {
			pw = en.BestPower
		}
		w.U64(en.PID)
		w.U64(en.UniqueID)
		w.U32(rank)
		w.U32(pw)
		w.String(en.Name)
		w.U8(en.Rule)
		w.U32(en.WeaponID)
		w.U32(en.Param2)
		w.U32(0)
		w.QBuffer(en.AppBuffer)
	})
}

func writeEventMatchResult(w *rmc.Writer, ev s2EventResult) {
	w.StructOf(0, func(w *rmc.Writer) {
		w.U32(ev.EventID)
		w.U8(ev.Flag)
		w.List(len(ev.Entries))
		for _, entry := range ev.Entries {
			w.StructOf(0, func(w *rmc.Writer) {
				w.String(entry.Name)
				w.QBuffer(entry.Data)
			})
		}
		w.U64(ev.Timestamp)
		w.String(ev.Label)
	})
}

func rankingSplatoon2Extra(env *Env, c *prudplite.Connection, msg *rmc.RMCMessage) ([]byte, bool) {
	r := rmc.NewReader(msg.Body)
	st := &env.s2Ranking

	switch msg.MethodID {
	case methodRankingS2UploadLeaguePoint:
		_, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		tagID, e1 := in.U64()
		ltype, e2 := in.U8()
		leagueID, e3 := in.String()
		point, e4 := in.U32()
		count, e5 := in.ListHeader()
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil ||
			leagueID == "" || len(leagueID) > s2MaxRankingString || count > s2MaxLeagueMembers {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		members := make([]s2LeagueMember, 0, count)
		for range count {
			mpid, err := in.U64()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			_, min, err := in.Struct()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			uid, e1 := min.U64()
			param, e2 := min.U32()
			if e1 != nil || e2 != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			members = append(members, s2LeagueMember{PID: mpid, UniqueID: uid, Param: param})
		}
		appBuf, err := in.QBuffer()
		if err != nil || len(appBuf) > s2MaxRankingAppBuf {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}

		rec := s2LeagueRecord{
			TagID:      tagID,
			LeagueType: ltype,
			LeagueID:   leagueID,
			Point:      point,
			BestPoint:  point,
			Members:    members,
			AppBuffer:  append([]byte(nil), appBuf...),
		}
		st.mu.Lock()
		if st.leagues != nil && st.leagues[leagueID] != nil {
			if prev := st.leagues[leagueID][tagID]; prev != nil && prev.BestPoint > rec.BestPoint {
				rec.BestPoint = prev.BestPoint
			}
		}
		st.loadLeagueLocked(rec)
		st.mu.Unlock()
		env.keepS2League(rec)
		if env.Scores != nil {
			ctx, cancel := scoreCtx()
			aggBoard := s2LeagueAggregateBoard(ltype)
			seen := map[uint64]bool{}
			submitPID := func(pid uint64) {
				if pid == 0 || seen[pid] {
					return
				}
				seen[pid] = true
				_ = env.Scores.Submit(ctx, env.Name, "league-"+leagueID, pid, int64(rec.BestPoint), scorestore.Desc, false)
				_ = env.Scores.Submit(ctx, env.Name, aggBoard, pid, int64(rec.BestPoint), scorestore.Desc, false)
			}
			for _, m := range rec.Members {
				submitPID(m.PID)
			}
			if c != nil {
				submitPID(c.PID)
			}
			cancel()
		}
		log.Printf("[%s] ranking: pid=%s league=%s tag=%d type=%d point=%d", env.Name, redact.Tag(c.PID), leagueID, tagID, ltype, point)
		return success(msg, nil), true

	case methodRankingS2GetLeagueResult:
		leagueID, e1 := r.String()
		tagID, e2 := r.U64()
		if e1 != nil || e2 != nil || len(leagueID) > s2MaxRankingString {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		st.mu.Lock()
		ranked := sortedLeagueRecords(st.leagues[leagueID])
		var found *s2LeagueRecord
		var rank uint32
		total := uint32(len(ranked))
		for i, rec := range ranked {
			if rec.TagID == tagID {
				cp := *rec
				found = &cp
				rank = uint32(i + 1)
				break
			}
		}
		st.mu.Unlock()
		if found == nil {
			found = &s2LeagueRecord{TagID: tagID, LeagueID: leagueID}
		}
		w := rmc.NewWriter()
		w.StructOf(0, func(w *rmc.Writer) {
			writeLeagueRecord(w, found)
			w.U32(rank)
			w.U32(total)
			w.U32(found.BestPoint)
		})
		return success(msg, w.Bytes()), true

	case methodRankingS2UploadXPower:
		_, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		seasonID, e1 := in.String()
		name, e2 := in.String()
		rule, e3 := in.U8()
		xPower, e4 := in.U32()
		weaponID, e5 := in.U32()
		param2, e6 := in.U32()
		appBuf, e7 := in.QBuffer()
		if e1 != nil || e2 != nil || e3 != nil || e4 != nil || e5 != nil || e6 != nil || e7 != nil ||
			seasonID == "" || len(seasonID) > s2MaxRankingString || len(name) > s2MaxRankingString || len(appBuf) > s2MaxRankingAppBuf {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pid := uint64(0)
		if c != nil {
			pid = c.PID
		}
		en := s2XPowerEntry{
			PID:       pid,
			UniqueID:  pid,
			SeasonID:  seasonID,
			Rule:      rule,
			Name:      name,
			XPower:    xPower,
			BestPower: xPower,
			WeaponID:  weaponID,
			Param2:    param2,
			AppBuffer: append([]byte(nil), appBuf...),
		}
		k := s2XPowerKey(seasonID, rule)
		st.mu.Lock()
		if st.xpowers != nil && st.xpowers[k] != nil {
			if prev := st.xpowers[k][pid]; prev != nil && prev.BestPower > en.BestPower {
				en.BestPower = prev.BestPower
			}
		}
		st.loadXPowerLocked(en)
		ranked := sortedXPowerEntries(st.xpowers[k], false)
		var rank uint32
		for i, item := range ranked {
			if item.PID == pid {
				rank = uint32(i + 1)
				break
			}
		}
		st.mu.Unlock()
		env.keepS2XPower(en)
		if env.Scores != nil && pid != 0 {
			ctx, cancel := scoreCtx()
			_ = env.Scores.Submit(ctx, env.Name, fmt.Sprintf("xpower-%s-%d", seasonID, rule), pid, int64(en.BestPower), scorestore.Desc, false)
			_ = env.Scores.Submit(ctx, env.Name, s2XPowerAggregateBoard(rule), pid, int64(en.BestPower), scorestore.Desc, false)
			cancel()
		}
		log.Printf("[%s] ranking: pid=%s xpower season=%s rule=%d power=%d rank=%d", env.Name, redact.Tag(pid), seasonID, rule, xPower, rank)
		w := rmc.NewWriter()
		writeXPowerRankData(w, &en, rank, false)
		return success(msg, w.Bytes()), true

	case methodRankingS2GetXPowerRanking:
		count, err := r.ListHeader()
		if err != nil || count > 16 {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		type xpReq struct {
			seasonID string
			rule     uint8
			offset   uint32
			length   uint32
		}
		reqs := make([]xpReq, 0, count)
		for range count {
			_, in, err := r.Struct()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			seasonID, e1 := in.String()
			rule, e2 := in.U8()
			offset, e3 := in.U32()
			length, e4 := in.U32()
			if e1 != nil || e2 != nil || e3 != nil || e4 != nil || len(seasonID) > s2MaxRankingString {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			reqs = append(reqs, xpReq{seasonID: seasonID, rule: rule, offset: offset, length: length})
		}
		pid := uint64(0)
		if c != nil {
			pid = c.PID
		}
		w := rmc.NewWriter()
		w.List(len(reqs))
		st.mu.Lock()
		for _, q := range reqs {
			board := st.xpowers[s2XPowerKey(q.seasonID, q.rule)]
			ranked := sortedXPowerEntries(board, false)
			rankedBest := sortedXPowerEntries(board, true)
			total := uint32(len(ranked))

			start := int(q.offset)
			if start > len(ranked) {
				start = len(ranked)
			}
			limit := int(q.length)
			if limit == 0 || limit > s2MaxXPowerPage {
				limit = s2MaxXPowerPage
			}
			end := start + limit
			if end > len(ranked) {
				end = len(ranked)
			}
			page := ranked[start:end]

			var myEntry *s2XPowerEntry
			var myRank, myBestRank uint32
			for i, item := range ranked {
				if item.PID == pid {
					myEntry = item
					myRank = uint32(i + 1)
					break
				}
			}
			for i, item := range rankedBest {
				if item.PID == pid {
					myBestRank = uint32(i + 1)
					break
				}
			}

			w.StructOf(0, func(w *rmc.Writer) {
				w.StructOf(0, func(w *rmc.Writer) {
					w.String(q.seasonID)
					w.U8(q.rule)
					w.U32(q.offset)
					w.U32(q.length)
				})
				w.U8(0)
				w.U32(total)
				w.List(len(page))
				for i, item := range page {
					writeXPowerRankData(w, item, uint32(start+i+1), false)
				}
				writeXPowerRankData(w, myEntry, myRank, false)
				writeXPowerRankData(w, myEntry, myBestRank, true)
			})
		}
		st.mu.Unlock()
		return success(msg, w.Bytes()), true

	case methodRankingS2UploadEventMatchResult:
		_, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		eventID, e1 := in.U32()
		flag, e2 := in.U8()
		n, e3 := in.ListHeader()
		if e1 != nil || e2 != nil || e3 != nil || n > s2MaxEventEntries {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		entries := make([]s2EventEntry, 0, n)
		for range n {
			_, ein, err := in.Struct()
			if err != nil {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			ename, e1 := ein.String()
			edata, e2 := ein.QBuffer()
			if e1 != nil || e2 != nil || len(ename) > s2MaxRankingString || len(edata) > s2MaxRankingAppBuf {
				return errorResp(msg, rmc.ResultInvalidArgument), true
			}
			entries = append(entries, s2EventEntry{Name: ename, Data: append([]byte(nil), edata...)})
		}
		ts, e4 := in.U64()
		label, e5 := in.String()
		if e4 != nil || e5 != nil || len(label) > s2MaxRankingString {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		pid := uint64(0)
		if c != nil {
			pid = c.PID
		}
		if ts == 0 {
			ts = nowDateTime()
		}
		ev := s2EventResult{
			EventID:   eventID,
			Flag:      flag,
			Entries:   entries,
			Timestamp: ts,
			Label:     label,
			Uploader:  pid,
		}
		st.mu.Lock()
		if st.events == nil {
			st.events = map[uint32][]s2EventResult{}
		}
		if _, exists := st.events[eventID]; exists || len(st.events) < s2MaxEventMatches {
			list := append(st.events[eventID], ev)
			if len(list) > s2MaxEventResults {
				list = list[len(list)-s2MaxEventResults:]
			}
			st.events[eventID] = list
			snapshot := append([]s2EventResult(nil), list...)
			st.mu.Unlock()
			env.keepS2Event(eventID, snapshot)
		} else {
			st.mu.Unlock()
		}
		log.Printf("[%s] ranking: pid=%s event-match %d upload flag=%d entries=%d", env.Name, redact.Tag(pid), eventID, flag, len(entries))
		return success(msg, nil), true

	case methodRankingS2GetEventMatchResult:
		eventID, err := r.U32()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		st.mu.Lock()
		results := append([]s2EventResult(nil), st.events[eventID]...)
		st.mu.Unlock()
		w := rmc.NewWriter()
		w.List(len(results))
		for _, ev := range results {
			writeEventMatchResult(w, ev)
		}
		return success(msg, w.Bytes()), true

	case methodRankingS2AcquireEventMatchRight:
		_, in, err := r.Struct()
		if err != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		eventID, e1 := in.U32()
		flag, e2 := in.U8()
		pids, e3 := readU64List(in, s2MaxRightPIDs)
		if e1 != nil || e2 != nil || e3 != nil {
			return errorResp(msg, rmc.ResultInvalidArgument), true
		}
		st.mu.Lock()
		if st.eventRights == nil {
			st.eventRights = map[uint32]map[uint64]uint8{}
		}
		if len(st.eventRights) < s2MaxEventMatches || st.eventRights[eventID] != nil {
			if st.eventRights[eventID] == nil {
				st.eventRights[eventID] = map[uint64]uint8{}
			}
			for _, pid := range pids {
				st.eventRights[eventID][pid] = flag
			}
			if c != nil && c.PID != 0 {
				st.eventRights[eventID][c.PID] = flag
			}
		}
		st.mu.Unlock()
		log.Printf("[%s] ranking: pid=%s event-match %d acquire right flag=%d pids=%d", env.Name, redact.Tag(c.PID), eventID, flag, len(pids))
		return success(msg, nil), true
	}

	return nil, false
}

func (e *Env) keepS2League(rec s2LeagueRecord) {
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	e.putBlob(nsS2League, fmt.Sprintf("%s/%x", rec.LeagueID, rec.TagID), b)
}

func (e *Env) keepS2XPower(en s2XPowerEntry) {
	b, err := json.Marshal(en)
	if err != nil {
		return
	}
	e.putBlob(nsS2XPower, fmt.Sprintf("%s/%d/%x", en.SeasonID, en.Rule, en.PID), b)
}

func (e *Env) keepS2Event(eventID uint32, res []s2EventResult) {
	b, err := json.Marshal(res)
	if err != nil {
		return
	}
	e.putBlob(nsS2Event, fmt.Sprintf("%d", eventID), b)
}

func s2LeagueAggregateBoard(leagueType uint8) string {
	switch leagueType {
	case 0:
		return "league-pair"
	case 1:
		return "league-team"
	default:
		return fmt.Sprintf("league-type-%d", leagueType)
	}
}

func s2XPowerAggregateBoard(rule uint8) string {
	switch rule {
	case 0:
		return "xpower-splat-zones"
	case 1:
		return "xpower-tower-control"
	case 2:
		return "xpower-rainmaker"
	case 3:
		return "xpower-clam-blitz"
	default:
		return fmt.Sprintf("xpower-rule-%d", rule)
	}
}
