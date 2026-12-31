package protocols

// Durable copies of the state the answers to the game are built from: the Ranking2 boards and
// common data, the generic Ranking common data and the Splatoon 2 Splatfest votes and tallies.
// They live in the score store's blob table (Postgres when SWITCH_NEX_DATABASE_URL is set), are
// written through when they change and loaded once, on the first request that needs them, so a
// restart does not wipe what players see in game.

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
)

const (
	nsR2Board  = "r2board"  // key "<category>/<pid>" -> nexUniqueID, misc u64, score u32
	nsR2Common = "r2common" // key "<pid>" -> JSON
	nsRkBoard  = "rkboard"  // key "<category>/<pid>" -> JSON rkEntry
	nsRkCommon = "rkcommon" // key "<pid>" -> raw blob
	nsFestVote = "festvote" // key "<festival>/<pid>" -> team u8
	nsFestSum  = "festsum"  // key "<festival>" -> 3 x u64 team scores
	nsNotif          = "notif"            // key "<type>/<pid>" -> JSON notificationEvent (what a player last published)
	nsTourn          = "tourn"            // key "<id>/<owner pid>" -> JSON tournament (the non-MK8D in-memory store)
	nsTournSeq       = "tournseq"         // key "next" -> u32, the highest tournament id ever handed out
	nsArmsFests      = "arms_fests"       // key "<id>" -> JSON ArmsFestaDef
	nsArmsFestSum    = "arms_fest_sum"    // key "<id>" -> JSON [3]ArmsSlotSummary
	nsArmsFestPlayer = "arms_fest_player" // key "<id>/<pid>" -> JSON armsPlayerStat
	nsT99EventPlayer   = "t99_event_player"   // key "<eventID>/<pid>" -> JSON t99PlayerStat
	nsSMB35EventPlayer = "smb35_event_player" // key "<boardID>/<pid>" -> JSON smb35PlayerStat
	nsS2League       = "s2_league"        // key "<leagueId>/<tagHex>" -> JSON s2LeagueRecord
	nsS2XPower       = "s2_xpower"        // key "<seasonId>/<rule>/<pidHex>" -> JSON s2XPowerEntry
	nsS2Event        = "s2_event"         // key "<eventId>" -> JSON []s2EventResult
	nsS2Anemo        = "s2_anemo"         // key "<pidHex>" -> JSON AnemoStatus
	nsS2PlayLog      = "s2_playlog"       // key "<pidHex>" -> JSON []PlayLogEntry
	nsSMOBufQueue    = "smo_bufq"         // key "<dataId>/<slot>" -> JSON [][]byte
)

func (e *Env) putBlob(ns, k string, v []byte) {
	if e.Scores == nil {
		return
	}
	ctx, cancel := scoreCtx()
	defer cancel()
	if err := e.Scores.PutBlob(ctx, e.Name, ns, k, v); err != nil {
		log.Printf("[%s] persist: %s: %v", e.Name, ns, err)
	}
}

func (e *Env) deleteBlob(ns, k string) {
	if e.Scores == nil {
		return
	}
	ctx, cancel := scoreCtx()
	defer cancel()
	if err := e.Scores.DeleteBlob(ctx, e.Name, ns, k); err != nil {
		log.Printf("[%s] persist: %s: %v", e.Name, ns, err)
	}
}

// hydrate loads the persisted state into the in-memory structures once.
func (e *Env) hydrate() {
	e.persistOnce.Do(func() {
		if e.Scores == nil {
			return
		}
		ctx, cancel := scoreCtx()
		defer cancel()
		n := 0
		if m, err := e.Scores.Blobs(ctx, e.Name, nsR2Board); err == nil {
			for k, v := range m {
				if e.Scores.HasCore() {
					// The core holds the boards: file the old blob as a local row (once) for the importer.
					cat, pidS, ok := strings.Cut(k, "/")
					c, err1 := strconv.ParseUint(cat, 10, 32)
					pid, err2 := strconv.ParseUint(pidS, 16, 64)
					if ok && err1 == nil && err2 == nil && len(v) == 20 {
						if err := e.Scores.SeedPending(ctx, e.Name, BoardRanking2(uint32(c)), pid, int64(binary.BigEndian.Uint32(v[16:])),
							int64(binary.BigEndian.Uint64(v)), int64(binary.BigEndian.Uint64(v[8:]))); err != nil {
							log.Printf("[%s] persist: seed r2board: %v", e.Name, err)
						}
					}
					continue
				}
				cat, pidS, ok := strings.Cut(k, "/")
				pid, err2 := strconv.ParseUint(pidS, 16, 64)
				if !ok || err2 != nil || len(v) != 20 {
					continue
				}
				entry := r2Entry{pid: pid, nexUniqueID: binary.BigEndian.Uint64(v), misc: binary.BigEndian.Uint64(v[8:]), score: binary.BigEndian.Uint32(v[16:])}
				if strings.HasPrefix(cat, "r2-") {
					e.r2common.submitBoard(cat, entry)
					n++
					continue
				}
				c, err1 := strconv.ParseUint(cat, 10, 32)
				if err1 != nil {
					continue
				}
				e.r2common.load(uint32(c), entry)
				n++
			}
		} else {
			log.Printf("[%s] persist: load r2board: %v", e.Name, err)
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsR2Common); err == nil {
			for k, v := range m {
				pid, err := strconv.ParseUint(k, 16, 64)
				var j r2CommonJSON
				if err != nil || json.Unmarshal(v, &j) != nil {
					continue
				}
				e.r2common.put(pid, r2Common{userName: j.Name, mii: j.Mii, binaryData: j.Bin})
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsRkBoard); err == nil {
			for _, v := range m {
				var en rkEntry
				if json.Unmarshal(v, &en) == nil && en.PID != 0 {
					e.ranking.loadScoreMem(en)
					n++
				}
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsRkCommon); err == nil {
			for k, v := range m {
				if pid, err := strconv.ParseUint(k, 16, 64); err == nil {
					e.ranking.putMem(pid, v)
					n++
				}
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsFestVote); err == nil {
			for k, v := range m {
				f, pidS, ok := strings.Cut(k, "/")
				id, err1 := strconv.ParseUint(f, 10, 32)
				pid, err2 := strconv.ParseUint(pidS, 16, 64)
				if !ok || err1 != nil || err2 != nil || len(v) != 1 || v[0] >= fest2Teams {
					continue
				}
				e.festivals.mu.Lock()
				if t := e.festivals.tally(uint32(id), true); t != nil {
					t.votes[pid] = v[0]
				}
				e.festivals.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsFestSum); err == nil {
			for k, v := range m {
				id, err := strconv.ParseUint(k, 10, 32)
				if err != nil || len(v) != 8*fest2Teams {
					continue
				}
				e.festivals.mu.Lock()
				if t := e.festivals.tally(uint32(id), true); t != nil {
					for i := range t.scores {
						t.scores[i] = binary.BigEndian.Uint64(v[8*i:])
					}
				}
				e.festivals.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsNotif); err == nil {
			e.friendsMu.Lock()
			if e.notifData == nil {
				e.notifData = map[uint64]map[uint32]notificationEvent{}
			}
			for k, v := range m {
				var ev notificationEvent
				_, pidS, ok := strings.Cut(k, "/")
				pid, err := strconv.ParseUint(pidS, 16, 64)
				if !ok || err != nil || json.Unmarshal(v, &ev) != nil {
					continue
				}
				if e.notifData[pid] == nil {
					e.notifData[pid] = map[uint32]notificationEvent{}
				}
				e.notifData[pid][ev.Type] = ev
				n++
			}
			e.friendsMu.Unlock()
		} else {
			log.Printf("[%s] persist: load notif: %v", e.Name, err)
		}
		e.tournaments.mu.Lock()
		if m, err := e.Scores.Blobs(ctx, e.Name, nsTourn); err == nil {
			if e.tournaments.byID == nil {
				e.tournaments.byID = map[uint32]tournament{}
			}
			for _, v := range m {
				var j tournamentJSON
				if json.Unmarshal(v, &j) != nil {
					continue
				}
				e.tournaments.byID[j.ID] = tournament{id: j.ID, owner: j.Owner, version: j.Version, blob: j.Blob}
				e.tournaments.next = max(e.tournaments.next, j.ID)
				n++
			}
		} else {
			log.Printf("[%s] persist: load tournaments: %v", e.Name, err)
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsTournSeq); err == nil {
			if v := m["next"]; len(v) == 4 {
				e.tournaments.next = max(e.tournaments.next, binary.BigEndian.Uint32(v))
			}
		}
		e.tournaments.mu.Unlock()
		if m, err := e.Scores.Blobs(ctx, e.Name, nsArmsFests); err == nil {
			e.armsFests.mu.Lock()
			if e.armsFests.defs == nil {
				e.armsFests.defs = map[uint32]ArmsFestaDef{}
			}
			for _, v := range m {
				var def ArmsFestaDef
				if json.Unmarshal(v, &def) == nil && def.Validate() == nil {
					e.armsFests.defs[def.ID] = def
					n++
				}
			}
			e.armsFests.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsArmsFestSum); err == nil {
			for k, v := range m {
				id, err1 := strconv.ParseUint(k, 10, 32)
				var slots [armsFestaSlots]ArmsSlotSummary
				if err1 != nil || json.Unmarshal(v, &slots) != nil {
					continue
				}
				e.armsFests.mu.Lock()
				if tl := e.armsFests.tally(uint32(id), true); tl != nil {
					tl.slots = slots
				}
				e.armsFests.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsArmsFestPlayer); err == nil {
			for k, v := range m {
				f, pidS, ok := strings.Cut(k, "/")
				id, err1 := strconv.ParseUint(f, 10, 32)
				pid, err2 := strconv.ParseUint(pidS, 16, 64)
				var ps armsPlayerStat
				if !ok || err1 != nil || err2 != nil || json.Unmarshal(v, &ps) != nil {
					continue
				}
				e.armsFests.mu.Lock()
				if tl := e.armsFests.tally(uint32(id), true); tl != nil {
					tl.players[pid] = ps
				}
				e.armsFests.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsT99EventPlayer); err == nil {
			for k, v := range m {
				evS, pidS, ok := strings.Cut(k, "/")
				evID, err1 := strconv.ParseUint(evS, 10, 32)
				pid, err2 := strconv.ParseUint(pidS, 16, 64)
				var ps t99PlayerStat
				if !ok || err1 != nil || err2 != nil || evID == 0 || json.Unmarshal(v, &ps) != nil {
					continue
				}
				e.t99Events.mu.Lock()
				if e.t99Events.events == nil {
					e.t99Events.events = map[uint32]map[uint64]t99PlayerStat{}
				}
				if e.t99Events.events[uint32(evID)] == nil {
					e.t99Events.events[uint32(evID)] = map[uint64]t99PlayerStat{}
				}
				e.t99Events.events[uint32(evID)][pid] = ps
				e.t99Events.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsSMB35EventPlayer); err == nil {
			for k, v := range m {
				evS, pidS, ok := strings.Cut(k, "/")
				evID, err1 := strconv.ParseUint(evS, 10, 32)
				pid, err2 := strconv.ParseUint(pidS, 16, 64)
				var ps smb35PlayerStat
				if !ok || err1 != nil || err2 != nil || evID == 0 || json.Unmarshal(v, &ps) != nil {
					continue
				}
				e.smb35Events.mu.Lock()
				if e.smb35Events.events == nil {
					e.smb35Events.events = map[uint32]map[uint64]smb35PlayerStat{}
				}
				if e.smb35Events.events[uint32(evID)] == nil {
					e.smb35Events.events[uint32(evID)] = map[uint64]smb35PlayerStat{}
				}
				e.smb35Events.events[uint32(evID)][pid] = ps
				e.smb35Events.mu.Unlock()
				n++
			}
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsS2League); err == nil {
			e.s2Ranking.mu.Lock()
			for _, v := range m {
				var rec s2LeagueRecord
				if json.Unmarshal(v, &rec) == nil && rec.LeagueID != "" {
					e.s2Ranking.loadLeagueLocked(rec)
					n++
				}
			}
			e.s2Ranking.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsS2XPower); err == nil {
			e.s2Ranking.mu.Lock()
			for _, v := range m {
				var en s2XPowerEntry
				if json.Unmarshal(v, &en) == nil && en.SeasonID != "" {
					e.s2Ranking.loadXPowerLocked(en)
					n++
				}
			}
			e.s2Ranking.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsS2Event); err == nil {
			e.s2Ranking.mu.Lock()
			for k, v := range m {
				evID, err1 := strconv.ParseUint(k, 10, 32)
				var res []s2EventResult
				if err1 == nil && json.Unmarshal(v, &res) == nil {
					e.s2Ranking.loadEventLocked(uint32(evID), res)
					n++
				}
			}
			e.s2Ranking.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsS2Anemo); err == nil {
			e.s2Companion.mu.Lock()
			for k, v := range m {
				pid, err1 := strconv.ParseUint(k, 16, 64)
				var st AnemoStatus
				if err1 == nil && json.Unmarshal(v, &st) == nil {
					e.s2Companion.loadAnemoLocked(pid, st)
					n++
				}
			}
			e.s2Companion.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsS2PlayLog); err == nil {
			e.s2Companion.mu.Lock()
			for k, v := range m {
				pid, err1 := strconv.ParseUint(k, 16, 64)
				var list []PlayLogEntry
				if err1 == nil && json.Unmarshal(v, &list) == nil {
					e.s2Companion.loadPlayLogsLocked(pid, list)
					n++
				}
			}
			e.s2Companion.mu.Unlock()
		}
		if m, err := e.Scores.Blobs(ctx, e.Name, nsSMOBufQueue); err == nil {
			e.smoBufs.mu.Lock()
			for k, v := range m {
				idS, slotS, ok := strings.Cut(k, "/")
				id, err1 := strconv.ParseUint(idS, 10, 64)
				slot, err2 := strconv.ParseUint(slotS, 10, 32)
				var bufs [][]byte
				if ok && err1 == nil && err2 == nil && json.Unmarshal(v, &bufs) == nil {
					e.smoBufs.loadLocked(id, uint32(slot), bufs)
					n++
				}
			}
			e.smoBufs.mu.Unlock()
		}
		if n > 0 {
			log.Printf("[%s] persist: restored %d records", e.Name, n)
		}
	})
}

type r2CommonJSON struct {
	Name string `json:"n"`
	Mii  []byte `json:"m"`
	Bin  []byte `json:"b"`
}

func (e *Env) keepR2Board(category uint32, en r2Entry) {
	if e.Scores.HasCore() {
		return
	}
	v := make([]byte, 20)
	binary.BigEndian.PutUint64(v, en.nexUniqueID)
	binary.BigEndian.PutUint64(v[8:], en.misc)
	binary.BigEndian.PutUint32(v[16:], en.score)
	e.putBlob(nsR2Board, fmt.Sprintf("%d/%x", category, en.pid), v)
}

func (e *Env) keepR2NamedBoard(board string, en r2Entry) {
	if e.Scores.HasCore() {
		return
	}
	v := make([]byte, 20)
	binary.BigEndian.PutUint64(v, en.nexUniqueID)
	binary.BigEndian.PutUint64(v[8:], en.misc)
	binary.BigEndian.PutUint32(v[16:], en.score)
	e.putBlob(nsR2Board, fmt.Sprintf("%s/%x", board, en.pid), v)
}

func (e *Env) keepR2Common(pid uint64, c r2Common) {
	b, _ := json.Marshal(r2CommonJSON{Name: c.userName, Mii: c.mii, Bin: c.binaryData})
	e.putBlob(nsR2Common, fmt.Sprintf("%x", pid), b)
}

func (e *Env) keepRkBoard(en rkEntry) {
	b, _ := json.Marshal(en)
	e.putBlob(nsRkBoard, fmt.Sprintf("%d/%x", en.Category, en.PID), b)
}

func (e *Env) keepFestVote(id uint32, pid uint64, team uint8) {
	e.putBlob(nsFestVote, fmt.Sprintf("%d/%x", id, pid), []byte{team})
}

func (e *Env) keepFestSum(id uint32, scores [fest2Teams]uint64) {
	v := make([]byte, 8*fest2Teams)
	for i, s := range scores {
		binary.BigEndian.PutUint64(v[8*i:], s)
	}
	e.putBlob(nsFestSum, strconv.FormatUint(uint64(id), 10), v)
}

func (e *Env) keepNotif(pid uint64, ev notificationEvent) {
	b, _ := json.Marshal(ev)
	e.putBlob(nsNotif, fmt.Sprintf("%d/%x", ev.Type, pid), b)
}

type tournamentJSON struct {
	ID      uint32 `json:"i"`
	Owner   uint64 `json:"o"`
	Version uint8  `json:"v"`
	Blob    []byte `json:"b"`
}

// keepTournament writes a tournament and the id counter, so an id is never handed out twice.
func (e *Env) keepTournament(t tournament) {
	b, _ := json.Marshal(tournamentJSON{ID: t.id, Owner: t.owner, Version: t.version, Blob: t.blob})
	e.putBlob(nsTourn, fmt.Sprintf("%d/%x", t.id, t.owner), b)
	seq := make([]byte, 4)
	binary.BigEndian.PutUint32(seq, t.id)
	e.putBlob(nsTournSeq, "next", seq)
}

func (e *Env) dropTournament(t tournament) {
	e.deleteBlob(nsTourn, fmt.Sprintf("%d/%x", t.id, t.owner))
}
