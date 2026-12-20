// Persistence for downloaded custom-provider favicons.
//
// Storage design (Level B): no new table or column in the
// shared database. The icons live in one row of the original
// settings table, key gollm_provider_favicons, as a JSON map
// from provider origin to {contentType, data (base64), source,
// version, fetchedAt} - the same pattern other GoLLM-API-only
// state already uses in settings (disabled providers, proxy,
// favorites, discovery). The original ignores unknown settings
// keys, backups and declarative restores carry the icons with
// the database, and deleting the row only loses the downloaded
// icons (the generated initial returns). Caps keep the row
// bounded: at most maxStoredIcons origins and maxStoredBytes
// of image data, oldest evicted first.
package platformicons

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"
)

// SettingKey is the settings row holding downloaded favicons.
const SettingKey = "gollm_provider_favicons"

const (
	maxStoredIcons = 100
	maxStoredBytes = 8 << 20
)

// Querier is the database surface the store needs; both the
// framework *db.DB and *sql.DB satisfy it.
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type storedIcon struct {
	ContentType string `json:"contentType"`
	Data        []byte `json:"data"`
	SourceURL   string `json:"source,omitempty"`
	Version     string `json:"version"`
	FetchedAt   string `json:"fetchedAt"`
}

// IDForOrigin is the public route id of an origin's icon: a
// truncated SHA-256, so the route reveals nothing about the
// provider and cannot be enumerated by guessing hostnames.
func IDForOrigin(origin string) string {
	sum := sha256.Sum256([]byte(origin))
	return hex.EncodeToString(sum[:])[:32]
}

func versionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])[:8]
}

// CustomURL is the icon URL for a custom provider: the
// downloaded favicon when one is stored (version is its
// content hash, for cache busting), else the same route
// serving the generated initial of name. It never 404s.
func CustomURL(baseURL, name, version string) string {
	origin, ok := OriginOf(baseURL)
	if !ok {
		return URL("custom")
	}
	if version == "" {
		version = "0"
	}
	return "/assets/provider-icons/" + IDForOrigin(origin) +
		"?n=" + url.QueryEscape(name) + "&v=" + url.QueryEscape(version)
}

// IconURLFor is the display helper every surface uses: custom
// providers get their downloaded favicon (or initial), every
// other platform its embedded favicon. versions comes from
// Versions; a nil map means no downloaded icon is known.
func IconURLFor(platform, baseURL, name string, versions map[string]string) string {
	if platform == "custom" {
		if origin, ok := OriginOf(baseURL); ok {
			return CustomURL(baseURL, name, versions[origin])
		}
	}
	return URL(platform)
}

func loadAll(ctx context.Context, q Querier) map[string]storedIcon {
	out := map[string]storedIcon{}
	if q == nil {
		return out
	}
	var raw string
	if err := q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", SettingKey).Scan(&raw); err != nil {
		return out
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		return map[string]storedIcon{}
	}
	if out == nil {
		out = map[string]storedIcon{}
	}
	return out
}

// Versions returns origin -> content version for every stored
// icon, for building cache-busting display URLs.
func Versions(ctx context.Context, q Querier) map[string]string {
	all := loadAll(ctx, q)
	out := make(map[string]string, len(all))
	for origin, icon := range all {
		out[origin] = icon.Version
	}
	return out
}

// Lookup returns the stored icon for a route id.
func Lookup(ctx context.Context, q Querier, id string) (Icon, bool) {
	if icon, ok := cachedIcon(id); ok {
		return icon, true
	}
	for origin, stored := range loadAll(ctx, q) {
		if IDForOrigin(origin) == id && len(stored.Data) > 0 {
			icon := Icon{ContentType: stored.ContentType, Data: stored.Data, SourceURL: stored.SourceURL}
			cacheIcon(id, icon)
			return icon, true
		}
	}
	return Icon{}, false
}

// Small in-process cache so a page full of icons does not
// re-read and re-decode the settings JSON per image. Save
// refreshes the entry; the fallback is never cached.
var (
	iconCacheMu sync.Mutex
	iconCache   = map[string]Icon{}
)

func cachedIcon(id string) (Icon, bool) {
	iconCacheMu.Lock()
	defer iconCacheMu.Unlock()
	icon, ok := iconCache[id]
	return icon, ok
}

func cacheIcon(id string, icon Icon) {
	iconCacheMu.Lock()
	defer iconCacheMu.Unlock()
	if len(iconCache) >= maxStoredIcons {
		iconCache = map[string]Icon{}
	}
	iconCache[id] = icon
}

var storeMu sync.Mutex

// Save stores icon under origin, evicting the oldest entries
// past the caps.
func Save(ctx context.Context, q Querier, origin string, icon Icon) error {
	storeMu.Lock()
	defer storeMu.Unlock()
	all := loadAll(ctx, q)
	all[origin] = storedIcon{
		ContentType: icon.ContentType,
		Data:        icon.Data,
		SourceURL:   icon.SourceURL,
		Version:     versionOf(icon.Data),
		FetchedAt:   time.Now().UTC().Format(time.RFC3339),
	}
	evict(all, origin)
	raw, err := json.Marshal(all)
	if err != nil {
		return err
	}
	if _, err := q.ExecContext(ctx,
		"INSERT INTO settings (key, value) VALUES (?, ?) "+
			"ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		SettingKey, string(raw)); err != nil {
		return err
	}
	cacheIcon(IDForOrigin(origin), icon)
	return nil
}

func evict(all map[string]storedIcon, keep string) {
	total := 0
	for _, icon := range all {
		total += len(icon.Data)
	}
	if len(all) <= maxStoredIcons && total <= maxStoredBytes {
		return
	}
	origins := make([]string, 0, len(all))
	for origin := range all {
		if origin != keep {
			origins = append(origins, origin)
		}
	}
	sort.Slice(origins, func(i, j int) bool {
		return all[origins[i]].FetchedAt < all[origins[j]].FetchedAt
	})
	for _, origin := range origins {
		if len(all) <= maxStoredIcons && total <= maxStoredBytes {
			break
		}
		total -= len(all[origin].Data)
		delete(all, origin)
	}
}

// Ensure downloads and stores the favicon for a provider
// base_url. Without force, an already stored icon is kept (no
// network). It reports whether an icon is stored now; an error
// means the fallback stays and the caller carries on.
func Ensure(ctx context.Context, q Querier, baseURL string, force bool) (bool, error) {
	return ensureWith(ctx, q, baseURL, force, defaultFetcher)
}

func ensureWith(ctx context.Context, q Querier, baseURL string, force bool, f *fetcher) (bool, error) {
	origin, ok := OriginOf(baseURL)
	if !ok || q == nil {
		return false, nil
	}
	if !force {
		if _, exists := loadAll(ctx, q)[origin]; exists {
			return true, nil
		}
	}
	icon, err := f.fetch(ctx, baseURL)
	if err != nil {
		return false, err
	}
	if err := Save(ctx, q, origin, icon); err != nil {
		return false, err
	}
	return true, nil
}

var (
	inflightMu sync.Mutex
	inflight   = map[string]bool{}
)

// EnsureAsync is Ensure in the background, deduplicated per
// origin: adding, editing or importing a provider never waits
// on (or fails because of) its favicon. The icon appears on
// the next page load once downloaded; until then the generated
// initial shows.
func EnsureAsync(q Querier, baseURL string, force bool) {
	origin, ok := OriginOf(baseURL)
	if !ok || q == nil {
		return
	}
	inflightMu.Lock()
	if inflight[origin] {
		inflightMu.Unlock()
		return
	}
	inflight[origin] = true
	inflightMu.Unlock()
	go func() {
		defer func() {
			inflightMu.Lock()
			delete(inflight, origin)
			inflightMu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		stored, err := Ensure(ctx, q, baseURL, force)
		switch {
		case err != nil:
			slog.Warn("favicon de provider no descargado", "origin", origin, "error", err)
		case stored:
			slog.Info("favicon de provider guardado", "origin", origin)
		}
	}()
}

// FallbackSVG is the generated initial icon, exported for the
// provider-icons route.
func FallbackSVG(name string) string {
	return fallbackSVG(strings.ToLower(strings.TrimSpace(name)))
}
