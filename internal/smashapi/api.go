// Package smashapi exposes Super Smash Bros. Ultimate Shared Content over an
// internal read-only HTTP JSON API for companion web services (OpenSmash).
package smashapi

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
)

// Reader is the public Shared Content store contract backed by *coredatastore.Store.
type Reader interface {
	PublicSmashList(ctx context.Context, q coredatastore.SmashPublicQuery) ([]coredatastore.SmashSharedItem, int, error)
	PublicSmashByCode(ctx context.Context, code string) (coredatastore.SmashSharedItem, bool, error)
	PublicSmashBody(ctx context.Context, code string) (coredatastore.SmashSharedItem, io.ReadCloser, error)
}

// API serves read-only Shared Content endpoints authenticated by X-Internal-Key.
type API struct {
	Store Reader
	Key   string // X-Internal-Key; empty refuses every /v1/* call
}

// Item is the JSON projection of one published Shared Content entry.
type Item struct {
	Game       string         `json:"game"`
	ID         string         `json:"id"`
	DataID     uint64         `json:"data_id"`
	DataType   uint16         `json:"data_type"`
	Category   string         `json:"category"`
	Name       string         `json:"name"`
	PosterName string         `json:"poster_name"`
	OwnerPID   string         `json:"owner_pid"`
	Fighters   []int          `json:"fighters"`
	Tags       []string       `json:"tags"`
	Likes      uint32         `json:"likes"`
	Size       uint32         `json:"size"`
	Attrs      map[string]any `json:"attrs"`
	Created    time.Time      `json:"created"`
	Updated    time.Time      `json:"updated"`
	HasBody    bool           `json:"has_body"`
}

func itemJSON(it coredatastore.SmashSharedItem) Item {
	fighters := make([]int, len(it.Share.Fighters))
	for i, f := range it.Share.Fighters {
		fighters[i] = int(f)
	}
	tags := it.Meta.Tags
	if tags == nil {
		tags = []string{}
	}
	attrs := it.Share.Attributes
	if attrs == nil {
		attrs = map[string]any{}
	}
	return Item{
		Game:       "ssbu",
		ID:         it.ShareCode,
		DataID:     it.Meta.DataID,
		DataType:   it.Meta.DataType,
		Category:   coredatastore.SmashCategoryName(it.Meta.DataType),
		Name:       it.Meta.Name,
		PosterName: it.Share.PosterNickname,
		OwnerPID:   strconv.FormatUint(it.Meta.OwnerID, 10),
		Fighters:   fighters,
		Tags:       tags,
		Likes:      it.Likes,
		Size:       it.Meta.Size,
		Attrs:      attrs,
		Created:    it.Meta.CreatedTime,
		Updated:    it.Meta.UpdatedTime,
		HasBody:    it.HasBody,
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

// Handler mounts /healthz and authenticated /v1/items endpoints.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", a.healthz)
	mux.HandleFunc("GET /v1/items", a.auth(a.listItems))
	mux.HandleFunc("GET /v1/items/{code}", a.auth(a.getItem))
	mux.HandleFunc("GET /v1/items/{code}/body", a.auth(a.getBody))
	return mux
}

func (a *API) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"ok": a.Store != nil})
}

func (a *API) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		got := r.Header.Get("X-Internal-Key")
		if a.Key == "" || subtle.ConstantTimeCompare([]byte(got), []byte(a.Key)) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		if a.Store == nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "store unavailable"})
			return
		}
		next(w, r)
	}
}

func parseDataType(raw string) (int, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "all":
		return -1, true
	case "mii":
		return int(coredatastore.SmashDataTypeMii), true
	case "spirit":
		return int(coredatastore.SmashDataTypeSpirit), true
	case "replay":
		return int(coredatastore.SmashDataTypeReplay), true
	case "stage":
		return int(coredatastore.SmashDataTypeStage), true
	case "video":
		return int(coredatastore.SmashDataTypeVideo), true
	default:
		n, err := strconv.Atoi(strings.TrimSpace(raw))
		if err != nil || n < 0 || n > 0xFFFE {
			return 0, false
		}
		return n, true
	}
}

func (a *API) listItems(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	dt, ok := parseDataType(q.Get("type"))
	if !ok {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad type"})
		return
	}
	sortBy := strings.ToLower(strings.TrimSpace(q.Get("sort")))
	switch sortBy {
	case "", "newest":
		sortBy = "newest"
	case "hot", "updated":
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad sort"})
		return
	}
	lim := 50
	if raw := q.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad limit"})
			return
		}
		lim = min(max(n, 1), 200)
	}
	off := 0
	if raw := q.Get("offset"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad offset"})
			return
		}
		off = n
	}
	var since time.Time
	if raw := q.Get("updated_since"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad updated_since"})
			return
		}
		since = t
		if q.Get("sort") == "" {
			sortBy = "updated"
		}
	}
	var ownerPID uint64
	if raw := q.Get("owner"); raw != "" {
		n, err := strconv.ParseUint(strings.TrimSpace(raw), 10, 64)
		if err != nil || n == 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad owner"})
			return
		}
		ownerPID = n
	}
	items, total, err := a.Store.PublicSmashList(r.Context(), coredatastore.SmashPublicQuery{
		DataType:     dt,
		OwnerPID:     ownerPID,
		Sort:         sortBy,
		UpdatedSince: since,
		Offset:       off,
		Limit:        lim,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store"})
		return
	}
	out := make([]Item, 0, len(items))
	for _, it := range items {
		out = append(out, itemJSON(it))
	}
	writeJSON(w, http.StatusOK, map[string]any{"total": total, "items": out})
}

func (a *API) getItem(w http.ResponseWriter, r *http.Request) {
	item, ok, err := a.Store.PublicSmashByCode(r.Context(), r.PathValue("code"))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "store"})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	writeJSON(w, http.StatusOK, itemJSON(item))
}

func (a *API) getBody(w http.ResponseWriter, r *http.Request) {
	item, rc, err := a.Store.PublicSmashBody(r.Context(), r.PathValue("code"))
	if errors.Is(err, coredatastore.ErrNoBody) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": "upstream"})
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="ssbu-`+item.ShareCode+`.bin"`)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	if item.Meta.Size > 0 {
		w.Header().Set("Content-Length", strconv.FormatUint(uint64(item.Meta.Size), 10))
	}
	_, _ = io.Copy(w, rc)
}
