// SPDX-License-Identifier: AGPL-3.0-only
package main

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/openpak/switch-nex/protocols"
)

func (s *service) splatoon2FestParticipants(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	key := ""
	if s.ids != nil {
		key = s.ids.key
	}
	if key == "" {
		http.Error(w, "internal key is not configured", http.StatusServiceUnavailable)
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(key)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	id64, err := strconv.ParseUint(r.PathValue("id"), 10, 32)
	if err != nil {
		http.Error(w, "bad festival id", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		Game         string                          `json:"game"`
		FestID       uint32                          `json:"fest_id"`
		Namespace    string                          `json:"namespace"`
		Participants []protocols.FestivalParticipant `json:"participants"`
	}{
		Game:         "s2",
		FestID:       uint32(id64),
		Namespace:    "switch",
		Participants: s.env.FestivalParticipants(uint32(id64)),
	})
}

func (s *service) checkInternalKey(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	key := ""
	if s.ids != nil {
		key = s.ids.key
	}
	if key == "" {
		http.Error(w, "internal key is not configured", http.StatusServiceUnavailable)
		return false
	}
	if subtle.ConstantTimeCompare([]byte(r.Header.Get("X-Internal-Key")), []byte(key)) != 1 {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func parseS2PID(raw string) (uint64, error) {
	if len(raw) == 0 {
		return 0, strconv.ErrSyntax
	}
	if v, err := strconv.ParseUint(raw, 10, 64); err == nil && v > 0 {
		return v, nil
	}
	if v, err := strconv.ParseUint(raw, 16, 64); err == nil && v > 0 {
		return v, nil
	}
	return 0, strconv.ErrSyntax
}

func (s *service) splatoon2AnemoGet(w http.ResponseWriter, r *http.Request) {
	if !s.checkInternalKey(w, r) {
		return
	}
	pid, err := parseS2PID(r.PathValue("pid"))
	if err != nil {
		http.Error(w, "bad pid", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.env.S2AnemoStatus(pid))
}

func (s *service) splatoon2AnemoPut(w http.ResponseWriter, r *http.Request) {
	if !s.checkInternalKey(w, r) {
		return
	}
	pid, err := parseS2PID(r.PathValue("pid"))
	if err != nil {
		http.Error(w, "bad pid", http.StatusBadRequest)
		return
	}
	var order protocols.AnemoOrder
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10))
	if err := dec.Decode(&order); err != nil {
		http.Error(w, "bad json", http.StatusBadRequest)
		return
	}
	if err := s.env.SetS2AnemoOrder(pid, order); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.env.S2AnemoStatus(pid))
}

func (s *service) splatoon2AnemoDelete(w http.ResponseWriter, r *http.Request) {
	if !s.checkInternalKey(w, r) {
		return
	}
	pid, err := parseS2PID(r.PathValue("pid"))
	if err != nil {
		http.Error(w, "bad pid", http.StatusBadRequest)
		return
	}
	q := r.URL.Query()
	if rawIdx := strings.TrimSpace(q.Get("index")); rawIdx != "" {
		idx, err := strconv.Atoi(rawIdx)
		if err != nil || idx < 0 {
			http.Error(w, "invalid queue index", http.StatusBadRequest)
			return
		}
		if err := s.env.DeleteS2AnemoQueueItem(pid, idx); err != nil {
			if errors.Is(err, protocols.ErrBadAnemoQueueIndex) {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(s.env.S2AnemoStatus(pid))
		return
	}
	switch strings.TrimSpace(q.Get("scope")) {
	case "queue":
		s.env.ClearS2AnemoOrders(pid, false)
	case "all":
		s.env.ClearS2AnemoOrders(pid, true)
	default:
		s.env.CancelS2AnemoOrder(pid)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(s.env.S2AnemoStatus(pid))
}

func (s *service) splatoon2PlayLogsGet(w http.ResponseWriter, r *http.Request) {
	if !s.checkInternalKey(w, r) {
		return
	}
	pid, err := parseS2PID(r.PathValue("pid"))
	if err != nil {
		http.Error(w, "bad pid", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"game":    "s2",
		"entries": s.env.S2PlayLogs(pid),
	})
}
