package main

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/openpak/switch-nex/internal/coredatastore"
	"github.com/openpak/switch-nex/internal/smashapi"
	"github.com/openpak/switch-nex/protocols"
)

// configureSmash attaches Super Smash Bros. Ultimate's Shared Content read API
// (SMASH_API_ADDR / SMASH_API_KEY) and optional OpenVerse activity emitter
// (SMASH_ACTIVITY_URL / SMASH_ACTIVITY_KEY / SMASH_PUBLIC_URL) when CoreDataStore
// is enabled.
func configureSmash(env *protocols.Env) {
	if env.CoreDataStore == nil {
		return
	}
	getenv := func(k string) string { return os.ExpandEnv(os.Getenv(k)) }

	if addr := getenv("SMASH_API_ADDR"); addr != "" {
		api := &smashapi.API{Store: env.CoreDataStore, Key: getenv("SMASH_API_KEY")}
		srv := &http.Server{
			Addr:              addr,
			Handler:           api.Handler(),
			ReadHeaderTimeout: 5 * time.Second,
		}
		go func() {
			log.Printf("[%s] smash read API on %s: %v", env.Name, addr, srv.ListenAndServe())
		}()
	}

	actURL := strings.TrimRight(strings.TrimSpace(getenv("SMASH_ACTIVITY_URL")), "/")
	actKey := strings.TrimSpace(getenv("SMASH_ACTIVITY_KEY"))
	pubURL := strings.TrimRight(strings.TrimSpace(getenv("SMASH_PUBLIC_URL")), "/")
	if actURL != "" && actKey != "" {
		env.OnSmashShare = newSmashActivityEmitter(actURL, actKey, pubURL, nil)
		log.Printf("[%s] smash activity emitter on -> %s", env.Name, actURL)
	}
}

func newSmashActivityEmitter(baseURL, internalKey, publicURL string, client *http.Client) func(coredatastore.SmashSharedItem) {
	if client == nil {
		client = &http.Client{Timeout: 5 * time.Second}
	}
	endpoint := strings.TrimRight(strings.TrimSpace(baseURL), "/") + "/internal/v1/activity"
	publicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
	return func(item coredatastore.SmashSharedItem) {
		if item.OwnerAccount == "" || item.Meta.Permission.Permission != coredatastore.PermPublic {
			return
		}
		title := strings.TrimSpace(item.Meta.Name)
		if title == "" {
			title = item.ShareCode
		}
		subject := coredatastore.SmashCategoryLabel(item.Meta.DataType) + ": " + title
		if len([]rune(subject)) > 80 {
			subject = string([]rune(subject)[:80])
		}
		var link string
		if strings.HasPrefix(publicURL, "https://") {
			link = publicURL + "/item/" + item.ShareCode
		}
		payload, err := json.Marshal(map[string]string{
			"event_id":    "smash:ssbu:" + formatUint(item.Meta.DataID),
			"account_id":  item.OwnerAccount,
			"category":    "smash",
			"subject":     subject,
			"link":        link,
			"occurred_at": item.Meta.CreatedTime.UTC().Format(time.RFC3339),
		})
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Internal-Key", internalKey)
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("[super-smash-bros-ultimate] activity post %s: %v", item.ShareCode, err)
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode >= 300 {
			log.Printf("[super-smash-bros-ultimate] activity post %s: HTTP %d", item.ShareCode, resp.StatusCode)
		}
	}
}

func formatUint(v uint64) string {
	const digits = "0123456789"
	if v == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = digits[v%10]
		v /= 10
	}
	return string(buf[i:])
}
