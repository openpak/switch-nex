package mk8dstore

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/openpak/switch-nex/protocols"
)

// ErrBadCup marks invalid operator-supplied MK8D official Weekend Cup definitions.
var ErrBadCup = errors.New("invalid mk8d official cup definition")

// OfficialCupRequest describes an operator-managed official MK8D Weekend Cup.
type OfficialCupRequest struct {
	ID            *uint32    `json:"id,omitempty"`
	Name          string     `json:"name"`
	Description   string     `json:"description,omitempty"`
	CommunityCode string     `json:"community_code,omitempty"`
	CommunityID   uint32     `json:"community_id,omitempty"`
	Attributes    []int64    `json:"attributes,omitempty"`
	RepeatType    uint32     `json:"repeat_type,omitempty"`
	GamesetNum    uint32     `json:"gameset_num,omitempty"`
	IconType      uint8      `json:"icon_type,omitempty"`
	BattleTime    uint32     `json:"battle_time,omitempty"`
	RedTeam       string     `json:"red_team,omitempty"`
	BlueTeam      string     `json:"blue_team,omitempty"`
	StartDaytime  uint32     `json:"start_daytime,omitempty"`
	StartTime     uint32     `json:"start_time,omitempty"`
	EndDaytime    uint32     `json:"end_daytime,omitempty"`
	EndTime       uint32     `json:"end_time,omitempty"`
	Start         *time.Time `json:"start"`
	End           *time.Time `json:"end"`
}

// CupParticipant describes one player's score entry for Rewards grants.
type CupParticipant struct {
	Subject string    `json:"subject"`
	PID     string    `json:"pid"`
	Score   int64     `json:"score"`
	Team    int       `json:"team"`
	Updated time.Time `json:"updated"`
}

// CupParticipantsResponse is returned by GET /internal/v1/tournaments/{id}/participants.
type CupParticipantsResponse struct {
	Game         string           `json:"game"`
	Namespace    string           `json:"namespace"`
	EventID      uint32           `json:"event_id"`
	Season       int64            `json:"season"`
	Participants []CupParticipant `json:"participants"`
	Unlinked     int              `json:"unlinked"`
}

func defaultMK8DAttributes() []int64 {
	return []int64{1, 3, 1, 1, 1, 1, 1, 1, 3, 1, 1, 0xffffffff, 0xffffffff, 0, 0, 0, 0, 0, 0, 0}
}

func deterministicMK8DCode(id *uint32, name string) string {
	h := fnv.New32a()
	if id != nil && *id > 0 {
		_, _ = h.Write([]byte(fmt.Sprintf("mk8d:%d", *id)))
	} else {
		_, _ = h.Write([]byte("mk8d:" + name))
	}
	return fmt.Sprintf("901%09d", uint64(h.Sum32())%1_000_000_000)
}

func checkCupText(field, s string, minRunes, maxRunes int) error {
	n := utf8.RuneCountInString(s)
	if n < minRunes || n > maxRunes {
		return fmt.Errorf("%s length %d out of range [%d,%d]", field, n, minRunes, maxRunes)
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return fmt.Errorf("%s contains control characters", field)
		}
	}
	return nil
}

func is12Digits(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (r *OfficialCupRequest) normalizeAndValidate() (Descriptor, error) {
	r.Name = strings.TrimSpace(r.Name)
	r.Description = strings.TrimSpace(r.Description)
	r.CommunityCode = strings.TrimSpace(r.CommunityCode)
	r.RedTeam = strings.TrimSpace(r.RedTeam)
	r.BlueTeam = strings.TrimSpace(r.BlueTeam)

	if err := checkCupText("name", r.Name, 1, 20); err != nil {
		return Descriptor{}, fmt.Errorf("%w: %v", ErrBadCup, err)
	}
	if err := checkCupText("description", r.Description, 0, 512); err != nil {
		return Descriptor{}, fmt.Errorf("%w: %v", ErrBadCup, err)
	}
	if err := checkCupText("red_team", r.RedTeam, 0, 12); err != nil {
		return Descriptor{}, fmt.Errorf("%w: %v", ErrBadCup, err)
	}
	if err := checkCupText("blue_team", r.BlueTeam, 0, 12); err != nil {
		return Descriptor{}, fmt.Errorf("%w: %v", ErrBadCup, err)
	}
	if len(r.Attributes) == 0 {
		r.Attributes = defaultMK8DAttributes()
	}
	if len(r.Attributes) != 20 {
		return Descriptor{}, fmt.Errorf("%w: attributes must have 20 elements", ErrBadCup)
	}
	for i, v := range r.Attributes {
		if v < 0 || v > 0xffffffff {
			return Descriptor{}, fmt.Errorf("%w: attribute[%d] out of range", ErrBadCup, i)
		}
	}
	if (r.RedTeam != "" || r.BlueTeam != "") && r.Attributes[3] == 1 {
		r.Attributes = append([]int64(nil), r.Attributes...)
		r.Attributes[3] = 2
	}
	if r.RepeatType == 0 {
		r.RepeatType = 3
	}
	if r.GamesetNum == 0 {
		r.GamesetNum = 5
	}
	if r.BattleTime == 0 {
		r.BattleTime = 4
	}
	if r.RepeatType == 3 {
		if r.EndDaytime == 0 {
			r.EndDaytime = 395616
		}
		if r.EndTime == 0 {
			r.EndTime = 4800
		}
	}
	if r.CommunityCode == "" {
		r.CommunityCode = deterministicMK8DCode(r.ID, r.Name)
	}
	if !is12Digits(r.CommunityCode) {
		return Descriptor{}, fmt.Errorf("%w: community_code must be 12 ASCII digits", ErrBadCup)
	}
	if r.Start == nil || r.End == nil || !r.End.After(*r.Start) {
		return Descriptor{}, fmt.Errorf("%w: start and end are required with end after start", ErrBadCup)
	}
	start := r.Start.UTC()
	end := r.End.UTC()
	r.Start = &start
	r.End = &end
	if r.ID != nil && *r.ID == 0 {
		return Descriptor{}, fmt.Errorf("%w: id must be positive", ErrBadCup)
	}

	d := Descriptor{
		Owner:        1,
		Name:         r.Name,
		Description:  r.Description,
		Code:         r.CommunityCode,
		CommunityID:  r.CommunityID,
		Attributes:   append([]int64(nil), r.Attributes...),
		StartDaytime: r.StartDaytime,
		EndDaytime:   r.EndDaytime,
		StartTime:    r.StartTime,
		EndTime:      r.EndTime,
		Start:        &start,
		End:          &end,
		Revision:     0x6a,
		Version:      0,
		IconType:     r.IconType,
		RepeatType:   r.RepeatType,
		GamesetNum:   r.GamesetNum,
		RedTeam:      r.RedTeam,
		BlueTeam:     r.BlueTeam,
		BattleTime:   r.BattleTime,
	}
	if r.ID != nil {
		d.ID = *r.ID
	}
	meta := EncodeTournamentMetadata(d)
	if len(meta) > maxTournamentMetaBytes {
		return Descriptor{}, fmt.Errorf("%w: metadata exceeds 512 bytes", ErrBadCup)
	}
	if tm, ok := parseTournamentMetaOrder(meta, binary.LittleEndian); !ok || tm.Name != r.Name {
		return Descriptor{}, fmt.Errorf("%w: metadata round-trip failed", ErrBadCup)
	}
	return d, nil
}

func (s *Store) UpsertOfficialCup(ctx context.Context, req OfficialCupRequest) (Descriptor, uint32, error) {
	d, err := req.normalizeAndValidate()
	if err != nil {
		return Descriptor{}, 0, err
	}
	var id int64
	if req.ID != nil && *req.ID > 0 {
		id = int64(*req.ID)
	} else {
		err = s.pool.QueryRow(ctx, `SELECT id FROM mk8d.tournaments WHERE community_code=$1 LIMIT 1`, d.Code).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			err = s.pool.QueryRow(ctx, `SELECT nextval('mk8d.tournament_ids')`).Scan(&id)
		}
		if err != nil {
			return Descriptor{}, 0, err
		}
	}
	d.ID = uint32(id)
	if d.UpdateDate == 0 {
		now := time.Now().UTC()
		d.UpdateDate = uint32((now.Year()%100)*10_000_000 + int(now.Month())*100_000 + now.Day()*1_000 + now.Hour()*10 + now.Minute()/10)
	}
	blob := EncodeSimpleSearchObject(uint32(id), 1, d)
	_, err = s.pool.Exec(ctx, `INSERT INTO mk8d.tournaments (
  id, owner, version, blob, name, description, community_code, community_id, attributes,
  starts, ends, start_daytime, end_daytime, start_time, end_time,
  repeat_type, gameset_num, icon_type, battle_time, red_team, blue_team, official, deleted
) VALUES ($1,1,1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,true,false)
ON CONFLICT (id) DO UPDATE SET
  blob=EXCLUDED.blob, name=EXCLUDED.name, description=EXCLUDED.description,
  community_code=EXCLUDED.community_code, community_id=EXCLUDED.community_id, attributes=EXCLUDED.attributes,
  starts=EXCLUDED.starts, ends=EXCLUDED.ends, start_daytime=EXCLUDED.start_daytime,
  end_daytime=EXCLUDED.end_daytime, start_time=EXCLUDED.start_time, end_time=EXCLUDED.end_time,
  repeat_type=EXCLUDED.repeat_type, gameset_num=EXCLUDED.gameset_num, icon_type=EXCLUDED.icon_type,
  battle_time=EXCLUDED.battle_time, red_team=EXCLUDED.red_team, blue_team=EXCLUDED.blue_team,
  official=true, deleted=false, updated=now()`,
		id, blob, d.Name, d.Description, d.Code, int64(d.CommunityID), d.Attributes,
		d.Start, d.End, int64(d.StartDaytime), int64(d.EndDaytime), int64(d.StartTime), int64(d.EndTime),
		int(d.RepeatType), int(d.GamesetNum), int(d.IconType), int(d.BattleTime), d.RedTeam, d.BlueTeam)
	if err != nil {
		return Descriptor{}, 0, err
	}
	return d, uint32(id), nil
}

func (s *Store) DeleteOfficialCup(ctx context.Context, id uint32) (bool, error) {
	t, err := s.pool.Exec(ctx, `UPDATE mk8d.tournaments SET deleted=true, updated=now() WHERE id=$1 AND official AND NOT deleted`, int64(id))
	return t.RowsAffected() > 0, err
}

func (s *Store) OfficialCupParticipants(ctx context.Context, id uint32, season int64) (CupParticipantsResponse, error) {
	if s.Core == nil {
		return CupParticipantsResponse{}, errNoCore
	}
	cur, ok, err := s.currentSeason(ctx, id)
	if err != nil {
		return CupParticipantsResponse{}, err
	}
	if !ok {
		return CupParticipantsResponse{}, errNotFound
	}
	if season == 0 {
		season = cur
	}
	ss, unlinked, err := s.Core.SeasonParticipants(ctx, id, uint32(season))
	if err != nil {
		return CupParticipantsResponse{}, err
	}
	parts := make([]CupParticipant, 0, len(ss))
	for _, sc := range ss {
		parts = append(parts, CupParticipant{
			Subject: fmt.Sprintf("%016x", sc.PID),
			PID:     strconv.FormatUint(sc.PID, 10),
			Score:   displayCompetitionScore(int64(sc.Score)),
			Team:    int(sc.TeamID),
			Updated: sc.Updated,
		})
	}
	return CupParticipantsResponse{
		Game:         "mk8d",
		Namespace:    "switch",
		EventID:      id,
		Season:       season,
		Participants: parts,
		Unlinked:     unlinked,
	}, nil
}

func (a *API) registerAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /internal/v1/tournaments/validate", a.adminAuth(a.adminValidateTournament))
	mux.HandleFunc("PUT /internal/v1/tournaments", a.adminAuth(a.adminUpsertTournament))
	mux.HandleFunc("DELETE /internal/v1/tournaments/{id}", a.adminAuth(a.adminDeleteTournament))
	mux.HandleFunc("GET /internal/v1/tournaments/{id}/participants", a.adminAuth(a.adminTournamentParticipants))
}

func (a *API) adminAuth(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		want := strings.TrimSpace(a.AdminKey)
		if want == "" {
			http.NotFound(w, r)
			return
		}
		got := strings.TrimSpace(r.Header.Get("X-Internal-Key"))
		wh := sha256.Sum256([]byte(want))
		gh := sha256.Sum256([]byte(got))
		if subtle.ConstantTimeCompare(wh[:], gh[:]) != 1 {
			writeNoStoreJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		h(w, r)
	}
}

func writeNoStoreJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (a *API) adminValidateTournament(w http.ResponseWriter, r *http.Request) {
	var req OfficialCupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	if _, err := req.normalizeAndValidate(); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]any{"ok": true, "cup": req})
}

func (a *API) adminUpsertTournament(w http.ResponseWriter, r *http.Request) {
	if a.Store == nil {
		writeNoStoreJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store unavailable"})
		return
	}
	var req OfficialCupRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req); err != nil {
		writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "bad json: " + err.Error()})
		return
	}
	_, id, err := a.Store.UpsertOfficialCup(r.Context(), req)
	if err != nil {
		status := http.StatusInternalServerError
		if errors.Is(err, ErrBadCup) {
			status = http.StatusBadRequest
		}
		writeNoStoreJSON(w, status, map[string]string{"error": err.Error()})
		return
	}
	t, err := scanTournament(a.Store.pool.QueryRow(r.Context(), `SELECT `+tournamentCols+` FROM mk8d.tournaments t WHERE t.id=$1 AND NOT t.deleted`, int64(id)))
	if err != nil {
		writeNoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	a.fillParticipants(r.Context(), &t)
	writeNoStoreJSON(w, http.StatusOK, map[string]any{"ok": true, "tournament": t})
}

func (a *API) adminDeleteTournament(w http.ResponseWriter, r *http.Request) {
	if a.Store == nil {
		writeNoStoreJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store unavailable"})
		return
	}
	id, ok := pathUint(w, r, "id", 32)
	if !ok {
		return
	}
	deleted, err := a.Store.DeleteOfficialCup(r.Context(), uint32(id))
	if err != nil {
		writeNoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	if !deleted {
		writeNoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, map[string]bool{"deleted": true})
}

func (a *API) adminTournamentParticipants(w http.ResponseWriter, r *http.Request) {
	if a.Store == nil {
		writeNoStoreJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store unavailable"})
		return
	}
	id, ok := pathUint(w, r, "id", 32)
	if !ok {
		return
	}
	var season int64
	if v := r.URL.Query().Get("season"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < 1 {
			writeNoStoreJSON(w, http.StatusBadRequest, map[string]string{"error": "season must be a positive integer"})
			return
		}
		season = n
	}
	res, err := a.Store.OfficialCupParticipants(r.Context(), uint32(id), season)
	if err != nil {
		if errors.Is(err, errNotFound) {
			writeNoStoreJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
			return
		}
		writeNoStoreJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	writeNoStoreJSON(w, http.StatusOK, res)
}

var _ = protocols.MK8DTournament{}
