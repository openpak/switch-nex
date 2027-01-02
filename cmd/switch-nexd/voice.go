package main

// The voice-chat lookup. OpenPak's voice chat runs in the phone app, never on
// the console (as Nintendo's did), and a player's voice room is the gathering
// they are playing in. Only this process knows gatherings, and only nx-baas
// knows accounts, so the proven login joins the two: identity.go remembers the
// account behind every proven NEX PID, and this answers the website's
//
//	GET /internal/voice/gathering?account_id=<core account id>
//	X-Internal-Key: <NX_INTERNAL_KEY>
//	-> 200 {"title","gid","participants":[{"pid","account_id","nickname"}]}
//	-> 404 when the account is in no gathering on any title served here
//
// on every title's healthz port (no port of its own: the answer covers the
// whole process, so any one of them will do). A participant who logged in on
// an unproven name has an empty account_id: they play, but nobody can say who
// they are, so they cannot be let into a voice room.

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"

	"github.com/openpak/switch-nex/protocols"
)

// member is an account as the voice room shows it.
type member struct {
	AccountID string `json:"account_id"`
	Nickname  string `json:"nickname"`
}

type voiceIndex struct {
	ids *identity

	mu        sync.Mutex
	envs      []*protocols.Env
	bootOnce  sync.Once
	bootNonce [16]byte
}

// publicRoomID derives an opaque, non-joinable room token scoped to this process
// lifetime so downstream aggregators can detect newly created public lobbies
// without ever exposing raw gathering IDs outside staff-inspect.
func (v *voiceIndex) publicRoomID(title string, gid uint32) string {
	if gid == 0 || v.ids == nil || v.ids.key == "" {
		return ""
	}
	v.bootOnce.Do(func() {
		_, _ = rand.Read(v.bootNonce[:])
	})
	mac := hmac.New(sha256.New, []byte(v.ids.key))
	mac.Write([]byte("public-room-id-v1:"))
	mac.Write(v.bootNonce[:])
	mac.Write([]byte(title))
	mac.Write([]byte{0})
	var buf [4]byte
	binary.BigEndian.PutUint32(buf[:], gid)
	mac.Write(buf[:])
	return hex.EncodeToString(mac.Sum(nil)[:12])
}

func (v *voiceIndex) add(e *protocols.Env) {
	v.mu.Lock()
	v.envs = append(v.envs, e)
	v.mu.Unlock()
}

type voiceParticipant struct {
	PID uint64 `json:"pid"`
	member
}

func (v *voiceIndex) gathering(w http.ResponseWriter, r *http.Request) {
	if !v.ids.enabled() || v.ids.key == "" {
		http.Error(w, "identity is not configured", http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(v.ids.key)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	account := r.URL.Query().Get("account_id")
	if account == "" {
		http.Error(w, "account_id required", http.StatusBadRequest)
		return
	}
	// One account can own several consoles; each logs in under its own PID.
	var pids []uint64
	v.ids.members.Range(func(k, val any) bool {
		if val.(member).AccountID == account {
			pids = append(pids, k.(uint64))
		}
		return true
	})
	v.mu.Lock()
	envs := append([]*protocols.Env(nil), v.envs...)
	v.mu.Unlock()
	for _, e := range envs {
		for _, pid := range pids {
			g, ok := e.GatheringOf(pid)
			if !ok {
				continue
			}
			out := struct {
				Title        string             `json:"title"`
				GID          uint32             `json:"gid"`
				Participants []voiceParticipant `json:"participants"`
			}{Title: e.Name, GID: g.GID, Participants: make([]voiceParticipant, 0, len(g.Participants))}
			for _, p := range g.Participants {
				m, _ := v.ids.members.Load(p)
				who, _ := m.(member)
				out.Participants = append(out.Participants, voiceParticipant{PID: p, member: who})
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(out)
			return
		}
	}
	http.Error(w, "not in a gathering", http.StatusNotFound)
}

func (v *voiceIndex) staffIdentity(pid uint64) string {
	value, _ := v.ids.members.Load(pid)
	if who, ok := value.(member); ok && who.AccountID != "" {
		return who.AccountID
	}
	return fmt.Sprintf("pid:%d", pid)
}

// lobbies limits invite material and raw identifiers to internal staff inspection.
func (v *voiceIndex) lobbies(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !v.ids.enabled() || v.ids.key == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(v.ids.key)) != 1 {
		http.Error(w, "unauthorized", 401)
		return
	}
	v.mu.Lock()
	envs := append([]*protocols.Env(nil), v.envs...)
	v.mu.Unlock()
	type room struct {
		ID          string   `json:"id,omitempty"`
		Mode        string   `json:"mode,omitempty"`
		Private     bool     `json:"private,omitempty"`
		Capacity    uint16   `json:"capacity"`
		Players     []string `json:"players"`
		GID         uint32   `json:"gid,omitempty"`
		Host        string   `json:"host,omitempty"`
		Open        *bool    `json:"open,omitempty"`
		Code        string   `json:"code,omitempty"`
		HasPassword bool     `json:"has_password,omitempty"`
		Password    string   `json:"password,omitempty"`
		GameMode    uint32   `json:"game_mode,omitempty"`
		Policy      uint32   `json:"policy,omitempty"`
		Description string   `json:"description,omitempty"`
	}
	games := map[string][]room{}
	for _, env := range envs {
		if env.Name == "" {
			continue
		}
		games[env.Name] = []room{}
		scope := r.Header.Get("X-Community-Scope")
		if scope == "staff-inspect" {
			for _, g := range env.StaffDirectory() {
				open := g.Open
				row := room{
					Private: g.Private, Capacity: g.Capacity, GID: g.GID,
					Open: &open, Code: g.CodeWord, HasPassword: g.HasPassword,
					Password: g.Password, GameMode: g.GameMode, Policy: g.Policy,
					Description: g.Description,
				}
				if g.HostPID != 0 {
					row.Host = v.staffIdentity(g.HostPID)
				}
				for _, pid := range g.Participants {
					row.Players = append(row.Players, v.staffIdentity(pid))
				}
				games[env.Name] = append(games[env.Name], row)
			}
			continue
		}
		counts := scope == "pilot-counts"
		var views []protocols.GatheringView
		var proofs [][]string
		challenge, err := hex.DecodeString(r.Header.Get("X-Room-Challenge"))
		if counts && err == nil && len(challenge) == 32 {
			views, proofs = env.FriendDirectory(func(pid uint64) string {
				value, _ := v.ids.members.Load(pid)
				who, _ := value.(member)
				if who.AccountID == "" {
					return ""
				}
				mac := hmac.New(sha256.New, []byte(v.ids.key))
				mac.Write([]byte("room-friend-v1"))
				mac.Write(challenge)
				mac.Write([]byte(who.AccountID))
				return hex.EncodeToString(mac.Sum(nil))
			})
		} else {
			views = env.DirectoryLobbies(counts)
		}
		for _, g := range views {
			row := room{Capacity: g.Capacity, Private: g.Private}
			if !g.Private && g.GID != 0 {
				row.ID = v.publicRoomID(env.Name, g.GID)
				row.Mode = g.Mode
			}
			for _, pid := range g.Participants {
				if g.Private {
					row.Players = append(row.Players, "")
					continue
				}
				value, _ := v.ids.members.Load(pid)
				who, _ := value.(member)
				row.Players = append(row.Players, who.AccountID)
			}
			if g.Private && len(proofs) > 0 {
				row.Players = proofs[0]
				proofs = proofs[1:]
			}
			games[env.Name] = append(games[env.Name], row)
			if len(games[env.Name]) == 100 {
				break
			}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(games)
}
