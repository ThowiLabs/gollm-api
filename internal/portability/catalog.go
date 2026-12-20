package portability

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"app/internal/llmapi"
)

// Catalog sync, manual only: the original syncs twice daily from
// the signed feed (services/catalog-sync.ts); gollm-api fetches on
// demand from the Datos page. Same feed, same pinned Ed25519 key,
// same settings keys, same apply rules for the registries gollm-api
// serves (chat models, embeddings, quirks, and since ronda B the
// image/audio/transcription media rows the generic media adapter
// can route, since ronda C the searchEngines registry, and
// since ronda D1 the decisionModels/specialistTextModels
// registries). Only the video registry is not applied; those
// rows are counted as skipped in the result detail. Platforms gollm-api cannot
// route are skipped like the original's hasProvider gate (with
// gollm-api's smaller provider set), and source='gollm'
// TokenHarbor rows, source='user' rows, favorites and fallback
// order are never touched.

const (
	catalogDefaultBaseURL = "https://api.freellmapi.co"
	catalogMinVersion     = "2026.06.07"
	catalogPinnedPubKey   = "-----BEGIN PUBLIC KEY-----\nMCowBQYDK2VwAyEAq9yv4+3EeyMHKsfVYBhkcz1lYgIXSUeHNnN6tNgYX3k=\n-----END PUBLIC KEY-----\n"
)

// routablePlatforms mirrors llmapi.Platforms (minus custom,
// tokenharbor and commandcode, which the catalog never manages:
// los dos últimos son extensiones gollm).
var routablePlatforms = func() map[string]bool {
	out := make(map[string]bool, len(llmapi.Platforms))
	for name := range llmapi.Platforms {
		if name == "custom" || name == "tokenharbor" || name == "commandcode" {
			continue
		}
		out[name] = true
	}
	return out
}()

type catalogModel struct {
	Platform         string `json:"platform"`
	ModelID          string `json:"modelId"`
	DisplayName      string `json:"displayName"`
	IntelligenceRank int    `json:"intelligenceRank"`
	SpeedRank        int    `json:"speedRank"`
	SizeLabel        string `json:"sizeLabel"`
	Limits           struct {
		RPM *int64 `json:"rpm"`
		RPD *int64 `json:"rpd"`
		TPM *int64 `json:"tpm"`
		TPD *int64 `json:"tpd"`
	} `json:"limits"`
	MonthlyTokenBudget *string `json:"monthlyTokenBudget"`
	ContextWindow      *int64  `json:"contextWindow"`
	Enabled            bool    `json:"enabled"`
	SupportsVision     *bool   `json:"supportsVision"`
	SupportsTools      *bool   `json:"supportsTools"`
	Modality           string  `json:"modality"`
	MediaNote          string  `json:"mediaNote"`
	RequestStyle       *string `json:"requestStyle"`
}

type catalogTranscription struct {
	Platform        string   `json:"platform"`
	ModelID         string   `json:"modelId"`
	DisplayName     string   `json:"displayName"`
	Priority        int      `json:"priority"`
	Enabled         bool     `json:"enabled"`
	SubtitleFormats []string `json:"subtitleFormats"`
	MaxBytes        *int64   `json:"maxBytes"`
	RequestStyle    *string  `json:"requestStyle"`
	QuotaLabel      string   `json:"quotaLabel"`
}

type catalogEmbedding struct {
	Family         string `json:"family"`
	Platform       string `json:"platform"`
	ModelID        string `json:"modelId"`
	DisplayName    string `json:"displayName"`
	Dimensions     int    `json:"dimensions"`
	MaxInputTokens *int64 `json:"maxInputTokens"`
	Priority       int    `json:"priority"`
	Enabled        bool   `json:"enabled"`
	QuotaLabel     string `json:"quotaLabel"`
	RPM            *int64 `json:"rpm"`
	RPD            *int64 `json:"rpd"`
	TPM            *int64 `json:"tpm"`
	TPD            *int64 `json:"tpd"`
}

type catalogQuirk struct {
	Slug     string `json:"slug"`
	Title    string `json:"title"`
	Body     string `json:"body"`
	Severity string `json:"severity"`
	Targets  []struct {
		Platform  *string `json:"platform"`
		ModelGlob *string `json:"modelGlob"`
	} `json:"targets"`
}

type catalogSearchEngine struct {
	Platform        string   `json:"platform"`
	EngineID        string   `json:"engineId"`
	DisplayName     string   `json:"displayName"`
	Priority        int      `json:"priority"`
	Enabled         bool     `json:"enabled"`
	QuotaLabel      string   `json:"quotaLabel"`
	CreditsPerQuery *float64 `json:"creditsPerQuery"`
	Features        *struct {
		News        *bool `json:"news"`
		Answer      *bool `json:"answer"`
		FullContent *bool `json:"fullContent"`
	} `json:"features"`
	PremiumSince string `json:"premiumSince"`
}

type catalogDecisionModel struct {
	Platform      string `json:"platform"`
	ModelID       string `json:"modelId"`
	DisplayName   string `json:"displayName"`
	Priority      int    `json:"priority"`
	Enabled       bool   `json:"enabled"`
	QuotaLabel    string `json:"quotaLabel"`
	ContextWindow *int64 `json:"contextWindow"`
	PremiumSince  string `json:"premiumSince"`
}

type catalogSpecialistModel struct {
	Platform    string `json:"platform"`
	ModelID     string `json:"modelId"`
	DisplayName string `json:"displayName"`
	Task        string `json:"task"`
	Enabled     bool   `json:"enabled"`
	QuotaLabel  string `json:"quotaLabel"`
}

type catalogDocument struct {
	Version             string                 `json:"version"`
	GeneratedAt         string                 `json:"generatedAt"`
	Tier                string                 `json:"tier"`
	Models              []catalogModel         `json:"models"`
	Embeddings          []catalogEmbedding     `json:"embeddings"`
	Quirks              []catalogQuirk         `json:"quirks"`
	TranscriptionModels []catalogTranscription `json:"transcriptionModels"`
	// Search engines (ronda C): nil when the catalog carries no
	// searchEngines snapshot (existing rows stay alone), non-nil
	// (possibly empty) when it does (prune applies).
	SearchEngines []catalogSearchEngine `json:"searchEngines"`
	// Decision models (ronda D1): nil when absent (rows stay),
	// non-nil snapshot prunes catalog decision rows.
	DecisionModels []catalogDecisionModel `json:"decisionModels"`
	// Specialist text models (ronda D1): absent = empty snapshot
	// in the original (a downgrade revokes catalog specialist
	// rows), so this is applied whenever present or not.
	SpecialistTextModels []catalogSpecialistModel `json:"specialistTextModels"`
	// Registry gollm-api does not apply (counted for the report).
	VideoModels []json.RawMessage `json:"videoModels"`
}

// CatalogCounts mirrors the original counts.
type CatalogCounts struct {
	Updated                int `json:"updated"`
	Inserted               int `json:"inserted"`
	Removed                int `json:"removed"`
	SkippedUnknownPlatform int `json:"skippedUnknownPlatform"`
	Quirks                 int `json:"quirks"`
}

// CatalogSyncResult mirrors SyncResult.
type CatalogSyncResult struct {
	OK      bool           `json:"ok"`
	Action  string         `json:"action"`
	Version string         `json:"version,omitempty"`
	Tier    string         `json:"tier,omitempty"`
	Detail  string         `json:"detail,omitempty"`
	Counts  *CatalogCounts `json:"counts,omitempty"`
}

// CatalogState mirrors getSyncState.
type CatalogState struct {
	AppliedVersion *string `json:"appliedVersion"`
	AppliedTier    *string `json:"appliedTier"`
	LastSyncMs     *int64  `json:"lastSyncMs"`
	LastError      *string `json:"lastError"`
}

// GetCatalogState reads the sync settings.
func GetCatalogState(ctx context.Context, q Querier) CatalogState {
	var state CatalogState
	if v, ok := getSetting(ctx, q, "catalog_applied_version"); ok && v != "" {
		state.AppliedVersion = &v
	}
	if v, ok := getSetting(ctx, q, "catalog_applied_tier"); ok && v != "" {
		state.AppliedTier = &v
	}
	if v, ok := getSetting(ctx, q, "catalog_last_sync_ms"); ok && v != "" {
		var ms int64
		if _, err := fmt.Sscan(v, &ms); err == nil && ms != 0 {
			state.LastSyncMs = &ms
		}
	}
	if v, ok := getSetting(ctx, q, "catalog_last_error"); ok && v != "" {
		state.LastError = &v
	}
	return state
}

func catalogBaseURL() string {
	if v := os.Getenv("CATALOG_BASE_URL"); v != "" {
		return strings.TrimSuffix(v, "/")
	}
	return catalogDefaultBaseURL
}

func catalogPublicKey() (ed25519.PublicKey, error) {
	pemText := catalogPinnedPubKey
	if v := os.Getenv("CATALOG_PUBKEY"); v != "" {
		pemText = strings.ReplaceAll(v, `\n`, "\n")
	}
	block, _ := pem.Decode([]byte(pemText))
	if block == nil {
		return nil, fmt.Errorf("catalog public key is not PEM")
	}
	// SubjectPublicKeyInfo for Ed25519: 12-byte prefix + 32-byte key.
	if len(block.Bytes) != 44 {
		return nil, fmt.Errorf("catalog public key has unexpected length %d", len(block.Bytes))
	}
	return ed25519.PublicKey(block.Bytes[12:]), nil
}

func boolArg(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableInt(v *int64) any {
	if v == nil {
		return nil
	}
	return *v
}

func isTombstoned(ctx context.Context, q Querier, kind, platform, modelID string) bool {
	var one int
	err := q.QueryRowContext(ctx, `SELECT 1 FROM catalog_model_tombstones WHERE kind = ? AND platform = ? AND model_id = ?`, kind, platform, modelID).Scan(&one)
	return err == nil
}

// applyCatalog applies chat/embeddings/quirks in one transaction
// when pool is given; q may be the transaction.
func applyCatalog(ctx context.Context, q Querier, catalog catalogDocument) (CatalogCounts, error) {
	counts := CatalogCounts{}
	inCatalog := map[string]bool{}
	inEmbeddingCatalog := map[string]bool{}
	inMediaCatalog := map[string]bool{}
	inSearchCatalog := map[string]bool{}
	inDecisionCatalog := map[string]bool{}
	// Dedicated transcription rows are authoritative over legacy
	// audio listings of the same platform:model (original rule).
	dedicatedTranscriptions := map[string]bool{}
	for _, m := range catalog.TranscriptionModels {
		if llmapi.MediaRoutablePlatform(m.Platform) {
			dedicatedTranscriptions[m.Platform+":"+m.ModelID] = true
		}
	}
	applyMedia := func(platform, modelID, displayName, modality string, priority int, enabled bool, quotaLabel string, meta map[string]any) error {
		if isTombstoned(ctx, q, "media", platform, modelID) {
			return nil
		}
		inMediaCatalog[platform+":"+modelID] = true
		var metaJSON any
		if len(meta) > 0 {
			encoded, _ := json.Marshal(meta)
			metaJSON = string(encoded)
		}
		var rowID int64
		var rowEnabled int
		var rowSource string
		err := q.QueryRowContext(ctx,
			`SELECT id, enabled, source FROM media_models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`,
			platform, modelID).Scan(&rowID, &rowEnabled, &rowSource)
		if err != nil && err != sql.ErrNoRows {
			return err
		}
		if err == nil && rowSource == "user" {
			return nil
		}
		if err == nil {
			enabledInt := rowEnabled
			if !enabled {
				enabledInt = 0 // catalog disable wins; local disable wins
			}
			if _, err := q.ExecContext(ctx, `
				UPDATE media_models SET display_name = ?, modality = ?, priority = ?,
					quota_label = ?, enabled = ?, meta_json = ?
				WHERE id = ?`,
				displayName, modality, priority, quotaLabel, enabledInt, metaJSON, rowID); err != nil {
				return err
			}
			counts.Updated++
			return nil
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO media_models
				(platform, model_id, display_name, modality, priority, enabled, quota_label, meta_json, source)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'catalog')`,
			platform, modelID, displayName, modality, priority, boolArg(enabled), quotaLabel, metaJSON); err != nil {
			return err
		}
		counts.Inserted++
		return nil
	}
	for _, m := range catalog.Models {
		modality := m.Modality
		if modality == "" {
			modality = "text"
		}
		if modality == "audio" && dedicatedTranscriptions[m.Platform+":"+m.ModelID] {
			continue
		}
		if modality == "image" || modality == "audio" {
			if !llmapi.MediaRoutablePlatform(m.Platform) {
				counts.SkippedUnknownPlatform++
				continue
			}
			meta := map[string]any{}
			if m.RequestStyle != nil {
				meta["requestStyle"] = *m.RequestStyle
			}
			// Media priority rides intelligenceRank, like the original.
			if err := applyMedia(m.Platform, m.ModelID, m.DisplayName, modality,
				m.IntelligenceRank, m.Enabled, m.MediaNote, meta); err != nil {
				return counts, err
			}
			continue
		}
		if modality != "text" {
			counts.SkippedUnknownPlatform++
			continue
		}
		if m.Platform == "custom" || !routablePlatforms[m.Platform] {
			counts.SkippedUnknownPlatform++
			continue
		}
		if isTombstoned(ctx, q, "chat", m.Platform, m.ModelID) {
			continue
		}
		inCatalog[m.Platform+":"+m.ModelID] = true
		var rowID int64
		var rowEnabled int
		var rowSource string
		err := q.QueryRowContext(ctx, `SELECT id, enabled, source FROM models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`, m.Platform, m.ModelID).Scan(&rowID, &rowEnabled, &rowSource)
		if err != nil && err != sql.ErrNoRows {
			return counts, err
		}
		if err == nil && (rowSource == "user" || rowSource == "gollm") {
			continue
		}
		vision := 0
		if m.SupportsVision != nil && *m.SupportsVision {
			vision = 1
		}
		tools := 1
		if m.SupportsTools != nil && !*m.SupportsTools {
			tools = 0
		}
		budget := ""
		if m.MonthlyTokenBudget != nil {
			budget = *m.MonthlyTokenBudget
		}
		if err == nil {
			if rowSource == "discovered" {
				if _, err := q.ExecContext(ctx, `UPDATE models SET source = 'catalog' WHERE id = ?`, rowID); err != nil {
					return counts, err
				}
			}
			enabled := rowEnabled
			if !m.Enabled {
				enabled = 0
			}
			if _, err := q.ExecContext(ctx, `
				UPDATE models SET
					display_name = ?, intelligence_rank = ?, speed_rank = ?, size_label = ?,
					rpm_limit = ?, rpd_limit = ?, tpm_limit = ?, tpd_limit = ?,
					monthly_token_budget = ?, context_window = ?,
					supports_vision = ?, supports_tools = ?, enabled = ?
				WHERE id = ?`,
				m.DisplayName, m.IntelligenceRank, m.SpeedRank, m.SizeLabel,
				nullableInt(m.Limits.RPM), nullableInt(m.Limits.RPD), nullableInt(m.Limits.TPM), nullableInt(m.Limits.TPD),
				budget, nullableInt(m.ContextWindow), vision, tools, enabled, rowID); err != nil {
				return counts, err
			}
			counts.Updated++
		} else {
			if _, err := q.ExecContext(ctx, `
				INSERT INTO models (platform, model_id, display_name, intelligence_rank, speed_rank, size_label,
					rpm_limit, rpd_limit, tpm_limit, tpd_limit, monthly_token_budget, context_window,
					enabled, supports_vision, supports_tools, source)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'catalog')`,
				m.Platform, m.ModelID, m.DisplayName, m.IntelligenceRank, m.SpeedRank, m.SizeLabel,
				nullableInt(m.Limits.RPM), nullableInt(m.Limits.RPD), nullableInt(m.Limits.TPM), nullableInt(m.Limits.TPD),
				budget, nullableInt(m.ContextWindow), boolArg(m.Enabled), vision, tools); err != nil {
				return counts, err
			}
			counts.Inserted++
		}
		if err := applyModelOverrides(ctx, q, m.Platform, m.ModelID); err != nil {
			return counts, err
		}
	}
	for _, m := range catalog.TranscriptionModels {
		if !llmapi.MediaRoutablePlatform(m.Platform) {
			counts.SkippedUnknownPlatform++
			continue
		}
		meta := map[string]any{}
		if len(m.SubtitleFormats) > 0 {
			meta["subtitleFormats"] = m.SubtitleFormats
		}
		if m.MaxBytes != nil {
			meta["maxBytes"] = *m.MaxBytes
		}
		if m.RequestStyle != nil {
			meta["requestStyle"] = *m.RequestStyle
		}
		if err := applyMedia(m.Platform, m.ModelID, m.DisplayName, "transcription",
			m.Priority, m.Enabled, m.QuotaLabel, meta); err != nil {
			return counts, err
		}
	}
	// Search engines (#1174): their own optional full snapshot,
	// like the original. A catalog without the key leaves engine
	// rows alone; local disable survives; the dashboard order lives
	// in settings, not priority. Meta mirrors the original exactly
	// (creditsPerQuery/features/premiumSince, always a JSON object).
	if catalog.SearchEngines != nil {
		for _, e := range catalog.SearchEngines {
			if !llmapi.IsSearchPlatform(e.Platform) {
				counts.SkippedUnknownPlatform++
				continue
			}
			if isTombstoned(ctx, q, "media", e.Platform, e.EngineID) {
				continue
			}
			inSearchCatalog[e.Platform+":"+e.EngineID] = true
			meta := map[string]any{}
			if e.CreditsPerQuery != nil {
				meta["creditsPerQuery"] = *e.CreditsPerQuery
			}
			if e.Features != nil {
				features := map[string]any{}
				if e.Features.News != nil {
					features["news"] = *e.Features.News
				}
				if e.Features.Answer != nil {
					features["answer"] = *e.Features.Answer
				}
				if e.Features.FullContent != nil {
					features["fullContent"] = *e.Features.FullContent
				}
				meta["features"] = features
			}
			if e.PremiumSince != "" {
				meta["premiumSince"] = e.PremiumSince
			}
			metaJSON, _ := json.Marshal(meta)
			var rowID int64
			var rowEnabled int
			var rowSource string
			err := q.QueryRowContext(ctx,
				`SELECT id, enabled, source FROM media_models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`,
				e.Platform, e.EngineID).Scan(&rowID, &rowEnabled, &rowSource)
			if err != nil && err != sql.ErrNoRows {
				return counts, err
			}
			if err == nil && rowSource == "user" {
				continue
			}
			if err == nil {
				enabledInt := rowEnabled
				if !e.Enabled {
					enabledInt = 0
				}
				if _, err := q.ExecContext(ctx, `
					UPDATE media_models SET display_name = ?, modality = 'search', priority = ?,
						quota_label = ?, enabled = ?, meta_json = ?
					WHERE id = ?`,
					e.DisplayName, e.Priority, e.QuotaLabel, enabledInt, string(metaJSON), rowID); err != nil {
					return counts, err
				}
				counts.Updated++
			} else {
				if _, err := q.ExecContext(ctx, `
					INSERT INTO media_models
						(platform, model_id, display_name, modality, priority, enabled, quota_label, meta_json, source)
					VALUES (?, ?, ?, 'search', ?, ?, ?, ?, 'catalog')`,
					e.Platform, e.EngineID, e.DisplayName, e.Priority, boolArg(e.Enabled),
					e.QuotaLabel, string(metaJSON)); err != nil {
					return counts, err
				}
				counts.Inserted++
			}
		}
	}
	// Specialist text models (ronda D1): modality is the task,
	// priority 0, meta null; unknown (platform, model, task)
	// triples are skipped. A catalog without the registry revokes
	// catalog specialist rows (original downgrade rule).
	specialistIDs := map[string]bool{}
	for _, m := range catalog.SpecialistTextModels {
		if llmapi.SpecialistTask(m.Platform, m.ModelID) != m.Task {
			counts.SkippedUnknownPlatform++
			continue
		}
		if isTombstoned(ctx, q, "media", m.Platform, m.ModelID) {
			continue
		}
		specialistIDs[m.Platform+":"+m.ModelID] = true
		var rowID int64
		var rowEnabled int
		var rowSource string
		err := q.QueryRowContext(ctx,
			`SELECT id, enabled, source FROM media_models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`,
			m.Platform, m.ModelID).Scan(&rowID, &rowEnabled, &rowSource)
		if err != nil && err != sql.ErrNoRows {
			return counts, err
		}
		if err == nil && rowSource == "user" {
			continue
		}
		if err == nil {
			enabledInt := rowEnabled
			if !m.Enabled {
				enabledInt = 0
			}
			if _, err := q.ExecContext(ctx, `
				UPDATE media_models SET display_name = ?, modality = ?, priority = 0,
					quota_label = ?, enabled = ?, meta_json = NULL
				WHERE id = ?`,
				m.DisplayName, m.Task, m.QuotaLabel, enabledInt, rowID); err != nil {
				return counts, err
			}
			counts.Updated++
		} else {
			if _, err := q.ExecContext(ctx, `
				INSERT INTO media_models
					(platform, model_id, display_name, modality, priority, enabled, quota_label, meta_json, source)
				VALUES (?, ?, ?, ?, 0, ?, ?, NULL, 'catalog')`,
				m.Platform, m.ModelID, m.DisplayName, m.Task, boolArg(m.Enabled), m.QuotaLabel); err != nil {
				return counts, err
			}
			counts.Inserted++
		}
	}
	specCandidates, err := q.QueryContext(ctx, `
		SELECT id, platform, model_id FROM media_models
		WHERE modality IN ('translation', 'summarization') AND source = 'catalog'`)
	if err != nil {
		return counts, err
	}
	type specCandidate struct {
		id       int64
		platform string
		modelID  string
	}
	var specPrune []specCandidate
	for specCandidates.Next() {
		var c specCandidate
		if err := specCandidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
			specCandidates.Close()
			return counts, err
		}
		if !specialistIDs[c.platform+":"+c.modelID] {
			specPrune = append(specPrune, c)
		}
	}
	specCandidates.Close()
	if err := specCandidates.Err(); err != nil {
		return counts, err
	}
	for _, c := range specPrune {
		if _, err := q.ExecContext(ctx, `DELETE FROM media_models WHERE id = ?`, c.id); err != nil {
			return counts, err
		}
		counts.Removed++
	}
	// Decision models (ronda D1): optional full snapshot like
	// search; meta mirrors the original (contextWindow/premiumSince).
	if catalog.DecisionModels != nil {
		for _, m := range catalog.DecisionModels {
			if !llmapi.IsDecisionPlatform(m.Platform) || m.Platform == "custom" {
				counts.SkippedUnknownPlatform++
				continue
			}
			if isTombstoned(ctx, q, "media", m.Platform, m.ModelID) {
				continue
			}
			inDecisionCatalog[m.Platform+":"+m.ModelID] = true
			meta := map[string]any{}
			if m.ContextWindow != nil {
				meta["contextWindow"] = *m.ContextWindow
			}
			if m.PremiumSince != "" {
				meta["premiumSince"] = m.PremiumSince
			}
			metaJSON, _ := json.Marshal(meta)
			var rowID int64
			var rowEnabled int
			var rowSource string
			err := q.QueryRowContext(ctx,
				`SELECT id, enabled, source FROM media_models WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`,
				m.Platform, m.ModelID).Scan(&rowID, &rowEnabled, &rowSource)
			if err != nil && err != sql.ErrNoRows {
				return counts, err
			}
			if err == nil && rowSource == "user" {
				continue
			}
			if err == nil {
				enabledInt := rowEnabled
				if !m.Enabled {
					enabledInt = 0
				}
				if _, err := q.ExecContext(ctx, `
					UPDATE media_models SET display_name = ?, modality = 'decision', priority = ?,
						quota_label = ?, enabled = ?, meta_json = ?
					WHERE id = ?`,
					m.DisplayName, m.Priority, m.QuotaLabel, enabledInt, string(metaJSON), rowID); err != nil {
					return counts, err
				}
				counts.Updated++
			} else {
				if _, err := q.ExecContext(ctx, `
					INSERT INTO media_models
						(platform, model_id, display_name, modality, priority, enabled, quota_label, meta_json, source)
					VALUES (?, ?, ?, 'decision', ?, ?, ?, ?, 'catalog')`,
					m.Platform, m.ModelID, m.DisplayName, m.Priority, boolArg(m.Enabled), m.QuotaLabel, string(metaJSON)); err != nil {
					return counts, err
				}
				counts.Inserted++
			}
		}
	}
	if catalog.Embeddings != nil {
		for _, m := range catalog.Embeddings {
			if !routablePlatforms[m.Platform] {
				counts.SkippedUnknownPlatform++
				continue
			}
			inEmbeddingCatalog[m.Platform+":"+m.ModelID] = true
			var rowID int64
			var rowEnabled int
			var rowSource string
			err := q.QueryRowContext(ctx, `SELECT id, enabled, source FROM embedding_models WHERE platform = ? AND model_id = ?`, m.Platform, m.ModelID).Scan(&rowID, &rowEnabled, &rowSource)
			if err != nil && err != sql.ErrNoRows {
				return counts, err
			}
			if err == nil && rowSource == "user" {
				continue
			}
			if err == nil {
				enabled := rowEnabled
				if !m.Enabled {
					enabled = 0
				}
				if _, err := q.ExecContext(ctx, `
					UPDATE embedding_models SET
						family = ?, display_name = ?, dimensions = ?, max_input_tokens = ?,
						priority = ?, quota_label = ?, enabled = ?,
						rpm_limit = ?, rpd_limit = ?, tpm_limit = ?, tpd_limit = ?
					WHERE id = ?`,
					m.Family, m.DisplayName, m.Dimensions, nullableInt(m.MaxInputTokens),
					m.Priority, m.QuotaLabel, enabled,
					nullableInt(m.RPM), nullableInt(m.RPD), nullableInt(m.TPM), nullableInt(m.TPD), rowID); err != nil {
					return counts, err
				}
				counts.Updated++
			} else {
				if _, err := q.ExecContext(ctx, `
					INSERT INTO embedding_models
						(family, platform, model_id, display_name, dimensions, max_input_tokens,
						 priority, enabled, quota_label, rpm_limit, rpd_limit, tpm_limit, tpd_limit, source)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'catalog')`,
					m.Family, m.Platform, m.ModelID, m.DisplayName, m.Dimensions, nullableInt(m.MaxInputTokens),
					m.Priority, boolArg(m.Enabled), m.QuotaLabel,
					nullableInt(m.RPM), nullableInt(m.RPD), nullableInt(m.TPM), nullableInt(m.TPD)); err != nil {
					return counts, err
				}
				counts.Inserted++
			}
		}
	}
	// Fallback rows for new models, appended at the end; existing
	// order is never rewritten.
	rows, err := q.QueryContext(ctx, `SELECT m.id FROM models m LEFT JOIN fallback_config f ON m.id = f.model_db_id WHERE f.id IS NULL ORDER BY m.id`)
	if err != nil {
		return counts, err
	}
	var missing []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return counts, err
		}
		missing = append(missing, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return counts, err
	}
	if len(missing) > 0 {
		var maxPriority int64
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(priority), 0) FROM fallback_config`).Scan(&maxPriority); err != nil {
			return counts, err
		}
		for i, id := range missing {
			if _, err := q.ExecContext(ctx, `INSERT INTO fallback_config (model_db_id, priority, enabled) VALUES (?, ?, 1)`, id, maxPriority+1+int64(i)); err != nil {
				return counts, err
			}
		}
	}
	if err := EnsureAllModelsInProfiles(ctx, q); err != nil {
		return counts, err
	}
	// Prune catalog chat rows the catalog no longer lists (only
	// platforms this binary routes, like hasProvider).
	candidates, err := q.QueryContext(ctx, `
		SELECT id, platform, model_id FROM models
		WHERE platform != 'custom' AND key_id IS NULL AND source = 'catalog'`)
	if err != nil {
		return counts, err
	}
	type candidate struct {
		id       int64
		platform string
		modelID  string
	}
	var prune []candidate
	for candidates.Next() {
		var c candidate
		if err := candidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
			candidates.Close()
			return counts, err
		}
		if routablePlatforms[c.platform] && !inCatalog[c.platform+":"+c.modelID] {
			prune = append(prune, c)
		}
	}
	candidates.Close()
	if err := candidates.Err(); err != nil {
		return counts, err
	}
	for _, c := range prune {
		if _, err := q.ExecContext(ctx, `DELETE FROM fallback_config WHERE model_db_id = ?`, c.id); err != nil {
			return counts, err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM profile_models WHERE model_db_id = ?`, c.id); err != nil {
			return counts, err
		}
		if _, err := q.ExecContext(ctx, `DELETE FROM models WHERE id = ?`, c.id); err != nil {
			return counts, err
		}
		counts.Removed++
	}
	if len(catalog.Embeddings) > 0 {
		embCandidates, err := q.QueryContext(ctx, `
			SELECT id, platform, model_id FROM embedding_models
			WHERE platform != 'custom' AND key_id IS NULL AND source = 'catalog'`)
		if err != nil {
			return counts, err
		}
		var embPrune []candidate
		for embCandidates.Next() {
			var c candidate
			if err := embCandidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
				embCandidates.Close()
				return counts, err
			}
			if routablePlatforms[c.platform] && !inEmbeddingCatalog[c.platform+":"+c.modelID] {
				embPrune = append(embPrune, c)
			}
		}
		embCandidates.Close()
		if err := embCandidates.Err(); err != nil {
			return counts, err
		}
		for _, c := range embPrune {
			if _, err := q.ExecContext(ctx, `DELETE FROM embedding_models WHERE id = ?`, c.id); err != nil {
				return counts, err
			}
			counts.Removed++
		}
	}
	// Prune catalog media rows the catalog no longer lists, only
	// modalities/platforms this binary routes (user rows and
	// search/video/decision rows are never touched).
	mediaCandidates, err := q.QueryContext(ctx, `
		SELECT id, platform, model_id FROM media_models
		WHERE modality IN ('image', 'audio', 'transcription') AND source = 'catalog' AND key_id IS NULL`)
	if err != nil {
		return counts, err
	}
	var mediaPrune []candidate
	for mediaCandidates.Next() {
		var c candidate
		if err := mediaCandidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
			mediaCandidates.Close()
			return counts, err
		}
		if llmapi.MediaRoutablePlatform(c.platform) && !inMediaCatalog[c.platform+":"+c.modelID] {
			mediaPrune = append(mediaPrune, c)
		}
	}
	mediaCandidates.Close()
	if err := mediaCandidates.Err(); err != nil {
		return counts, err
	}
	for _, c := range mediaPrune {
		if _, err := q.ExecContext(ctx, `DELETE FROM media_models WHERE id = ?`, c.id); err != nil {
			return counts, err
		}
		counts.Removed++
	}
	// Prune search engines only when the catalog carries the
	// searchEngines snapshot; custom relays are the user's own and
	// never pruned (platform gate covers that).
	if catalog.SearchEngines != nil {
		searchCandidates, err := q.QueryContext(ctx, `
			SELECT id, platform, model_id FROM media_models
			WHERE modality = 'search' AND source = 'catalog'`)
		if err != nil {
			return counts, err
		}
		var searchPrune []candidate
		for searchCandidates.Next() {
			var c candidate
			if err := searchCandidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
				searchCandidates.Close()
				return counts, err
			}
			if llmapi.IsSearchPlatform(c.platform) && !inSearchCatalog[c.platform+":"+c.modelID] {
				searchPrune = append(searchPrune, c)
			}
		}
		searchCandidates.Close()
		if err := searchCandidates.Err(); err != nil {
			return counts, err
		}
		for _, c := range searchPrune {
			if _, err := q.ExecContext(ctx, `DELETE FROM media_models WHERE id = ?`, c.id); err != nil {
				return counts, err
			}
			counts.Removed++
		}
	}
	// Prune decision models only when the catalog carries the
	// decisionModels snapshot; custom rows are never pruned.
	if catalog.DecisionModels != nil {
		decisionCandidates, err := q.QueryContext(ctx, `
			SELECT id, platform, model_id FROM media_models
			WHERE modality = 'decision' AND source = 'catalog'`)
		if err != nil {
			return counts, err
		}
		var decisionPrune []candidate
		for decisionCandidates.Next() {
			var c candidate
			if err := decisionCandidates.Scan(&c.id, &c.platform, &c.modelID); err != nil {
				decisionCandidates.Close()
				return counts, err
			}
			if llmapi.IsDecisionPlatform(c.platform) && c.platform != "custom" && !inDecisionCatalog[c.platform+":"+c.modelID] {
				decisionPrune = append(decisionPrune, c)
			}
		}
		decisionCandidates.Close()
		if err := decisionCandidates.Err(); err != nil {
			return counts, err
		}
		for _, c := range decisionPrune {
			if _, err := q.ExecContext(ctx, `DELETE FROM media_models WHERE id = ?`, c.id); err != nil {
				return counts, err
			}
			counts.Removed++
		}
	}
	// Quirks replace wholesale.
	if _, err := q.ExecContext(ctx, `DELETE FROM quirk_targets`); err != nil {
		return counts, err
	}
	if _, err := q.ExecContext(ctx, `DELETE FROM quirks`); err != nil {
		return counts, err
	}
	nowMs := time.Now().UnixMilli()
	for _, quirk := range catalog.Quirks {
		res, err := q.ExecContext(ctx, `
			INSERT INTO quirks (slug, title, body, severity, created_at_ms, updated_at_ms)
			VALUES (?, ?, ?, ?, ?, ?)`, quirk.Slug, quirk.Title, quirk.Body, quirk.Severity, nowMs, nowMs)
		if err != nil {
			return counts, err
		}
		quirkID, _ := res.LastInsertId()
		for _, target := range quirk.Targets {
			var platform, glob any
			if target.Platform != nil {
				platform = *target.Platform
			}
			if target.ModelGlob != nil {
				glob = *target.ModelGlob
			}
			if _, err := q.ExecContext(ctx, `INSERT INTO quirk_targets (quirk_id, platform, model_glob) VALUES (?, ?, ?)`, quirkID, platform, glob); err != nil {
				return counts, err
			}
		}
		counts.Quirks++
	}
	return counts, nil
}

var overrideColumns = map[string]string{
	"displayName": "display_name", "intelligenceRank": "intelligence_rank",
	"speedRank": "speed_rank", "sizeLabel": "size_label",
	"rpmLimit": "rpm_limit", "rpdLimit": "rpd_limit",
	"tpmLimit": "tpm_limit", "tpdLimit": "tpd_limit",
	"monthlyTokenBudget": "monthly_token_budget", "contextWindow": "context_window",
	"supportsVision": "supports_vision", "supportsTools": "supports_tools",
	"enabled": "enabled",
}

func applyModelOverrides(ctx context.Context, q Querier, platform, modelID string) error {
	var raw string
	if err := q.QueryRowContext(ctx, `SELECT overrides_json FROM model_overrides WHERE platform = ? AND model_id = ?`, platform, modelID).Scan(&raw); err != nil {
		return nil
	}
	var patch map[string]any
	if err := json.Unmarshal([]byte(raw), &patch); err != nil || len(patch) == 0 {
		return nil
	}
	var sets []string
	var args []any
	for field, value := range patch {
		column, ok := overrideColumns[field]
		if !ok {
			continue
		}
		if b, isBool := value.(bool); isBool {
			value = boolArg(b)
		}
		sets = append(sets, column+" = ?")
		args = append(args, value)
	}
	if len(sets) == 0 {
		return nil
	}
	args = append(args, platform, modelID)
	_, err := q.ExecContext(ctx, `UPDATE models SET `+strings.Join(sets, ", ")+` WHERE platform = ? AND model_id = ? AND endpoint_scope = ''`, args...)
	return err
}

// SyncCatalog fetches, verifies and applies the signed catalog,
// mirroring syncCatalog's settings bookkeeping. pool is used for
// the apply transaction.
func SyncCatalog(ctx context.Context, pool *sql.DB, force bool) CatalogSyncResult {
	licenseKey, _ := getSetting(ctx, pool, "premium_license_key")
	applied, _ := getSetting(ctx, pool, "catalog_applied_version")
	fail := func(err error) CatalogSyncResult {
		_ = setSetting(ctx, pool, "catalog_last_error", err.Error())
		return CatalogSyncResult{OK: false, Action: "error", Detail: err.Error()}
	}
	url := catalogBaseURL() + "/v1/latest"
	if applied != "" && !force {
		url += "?since=" + applied
	}
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, url, nil)
	if err != nil {
		return fail(err)
	}
	if licenseKey != "" {
		req.Header.Set("Authorization", "Bearer "+licenseKey)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		_ = setSetting(ctx, pool, "catalog_last_sync_ms", fmt.Sprint(time.Now().UnixMilli()))
		_ = setSetting(ctx, pool, "catalog_last_error", "")
		return CatalogSyncResult{OK: true, Action: "up_to_date", Version: applied}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fail(fmt.Errorf("catalog fetch failed: HTTP %d", resp.StatusCode))
	}
	signature := resp.Header.Get("x-catalog-signature")
	if signature == "" {
		return fail(fmt.Errorf("catalog response missing signature"))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return fail(err)
	}
	pubKey, err := catalogPublicKey()
	if err != nil {
		return fail(err)
	}
	sigBytes, err := base64.StdEncoding.DecodeString(signature)
	if err != nil || !ed25519.Verify(pubKey, body, sigBytes) {
		return fail(fmt.Errorf("catalog signature verification FAILED — discarding response"))
	}
	var catalog catalogDocument
	if err := json.Unmarshal(body, &catalog); err != nil {
		return fail(fmt.Errorf("catalog payload has unexpected shape: %s", err.Error()))
	}
	if catalog.Version == "" || (catalog.Tier != "live" && catalog.Tier != "monthly") || catalog.Models == nil || catalog.Quirks == nil {
		return fail(fmt.Errorf("catalog payload has unexpected shape: version/tier/models/quirks"))
	}
	if catalog.Version < catalogMinVersion {
		_ = setSetting(ctx, pool, "catalog_last_sync_ms", fmt.Sprint(time.Now().UnixMilli()))
		_ = setSetting(ctx, pool, "catalog_last_error", "")
		return CatalogSyncResult{OK: true, Action: "skipped_older", Version: catalog.Version, Tier: catalog.Tier}
	}
	appliedTier, _ := getSetting(ctx, pool, "catalog_applied_tier")
	if applied == catalog.Version && appliedTier == catalog.Tier {
		_ = setSetting(ctx, pool, "catalog_last_sync_ms", fmt.Sprint(time.Now().UnixMilli()))
		_ = setSetting(ctx, pool, "catalog_last_error", "")
		return CatalogSyncResult{OK: true, Action: "up_to_date", Version: catalog.Version, Tier: catalog.Tier}
	}
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return fail(err)
	}
	counts, err := applyCatalog(ctx, tx, catalog)
	if err != nil {
		_ = tx.Rollback()
		return fail(err)
	}
	if err := tx.Commit(); err != nil {
		return fail(err)
	}
	// El feed aún trae la familia Gemini 2.5 enabled, pero una
	// key nueva recibe 404 de Google: reaplicar la lista
	// vigente/muerta tras cada sync (§42).
	_, _ = llmapi.EnsureGoogleModels(ctx, pool)
	_, _ = llmapi.EnsureCatalogoVigente(ctx, pool)
	_ = setSetting(ctx, pool, "catalog_applied_version", catalog.Version)
	_ = setSetting(ctx, pool, "catalog_applied_tier", catalog.Tier)
	_ = setSetting(ctx, pool, "catalog_applied_json", string(body))
	_ = setSetting(ctx, pool, "catalog_last_sync_ms", fmt.Sprint(time.Now().UnixMilli()))
	_ = setSetting(ctx, pool, "catalog_last_error", "")
	skippedRegistries := len(catalog.VideoModels)
	detail := ""
	if skippedRegistries > 0 {
		detail = fmt.Sprintf("%d video rows not applied (surface not built in gollm-api; image/audio/transcription media, search engines, decision models and specialist text models applied)", skippedRegistries)
	}
	return CatalogSyncResult{OK: true, Action: "applied", Version: catalog.Version, Tier: catalog.Tier, Counts: &counts, Detail: detail}
}
