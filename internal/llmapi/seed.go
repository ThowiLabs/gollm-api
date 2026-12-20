package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

// TokenHarbor (tokenharbor.ai) is an OpenAI-compatible gateway whose
// free account serves models with a ":free" suffix behind a
// thk_live_... key. It is not in the original's catalog, so gollm-api
// seeds its free models itself. The lineup rotates: these ids were
// the public docs' list on 2026-12-18, and the live list now comes
// from GET /api/cli/free-tier (see tokenharbor.go), whose models
// SyncTokenHarborFreeModels seeds and records. Seeded rows that fall
// out of the lineup stay in the catalog (never deleted) and are
// flagged "no vigente" in the panel from the recorded list.
// ContextWindow values are TokenHarbor's own published windows
// (its model pages / catalog: DeepSeek V4/V4.1 Flash and MiMo
// V2.6 Flash are 1,048,576 with 128K max output). Seeding them
// matters beyond routing: /v1/models advertises the auto window
// from catalog rows, and a NULL here made a harness compact
// against a small assumed default while TokenHarbor direct
// reported 1048576. MiMo V2.5's TokenHarbor window is not
// published in the sources checked, so it stays unknown (0)
// instead of inventing a number.
var TokenHarborModels = []struct {
	ModelID          string
	DisplayName      string
	IntelligenceRank int64
	SpeedRank        int64
	ContextWindow    int64
}{
	{"deepseek-v4.1-flash:free", "DeepSeek V4.1 Flash (TokenHarbor free)", 18, 4, 1048576},
	{"deepseek-v4-flash:free", "DeepSeek V4 Flash (TokenHarbor free)", 20, 4, 1000000},
	{"mimo-v2.6-flash:free", "MiMo V2.6 Flash (TokenHarbor free)", 21, 4, 1048576},
	{"mimo-v2.5:free", "MiMo V2.5 (TokenHarbor free)", 22, 5, 1048576},
}

// TokenHarborFreeModelsSetting is the settings row holding the last
// :free lineup the allowance endpoint reported, as a JSON array of
// model ids. A gollm-api row in the original settings table: the
// original ignores settings keys it does not know, so Level B
// database equality is untouched.
const TokenHarborFreeModelsSetting = "gollm_tokenharbor_free_models"

// seedTokenHarborModel idempotently inserts one tokenharbor model
// row (source='gollm': rows the original does not own) and appends
// it to fallback_config after the existing priorities. It reports
// whether the model row was inserted.
func seedTokenHarborModel(ctx context.Context, q Querier, modelID, displayName string, intelligenceRank, speedRank, contextWindow int64) (bool, error) {
	var id int64
	err := q.QueryRowContext(ctx,
		"SELECT id FROM models WHERE platform = 'tokenharbor' AND model_id = ?",
		modelID).Scan(&id)
	inserted := false
	if errors.Is(err, sql.ErrNoRows) {
		// rpm_limit 60 is TokenHarbor's documented free-account
		// ceiling (60 req/min); the other limits are unknown
		// and stay NULL, the catalog's convention for unknown.
		res, err := q.ExecContext(ctx, `
			INSERT INTO models
				(platform, model_id, display_name, intelligence_rank, speed_rank,
				 size_label, rpm_limit, monthly_token_budget, enabled,
				 supports_vision, supports_tools, source, endpoint_scope)
			VALUES ('tokenharbor', ?, ?, ?, ?, '', 60, '', 1, 0, 1, 'gollm', '')`,
			modelID, displayName, intelligenceRank, speedRank, nullIfZero(contextWindow))
		if err != nil {
			return false, err
		}
		id, err = res.LastInsertId()
		if err != nil {
			return false, err
		}
		inserted = true
	} else if err != nil {
		return false, err
	}
	if contextWindow > 0 {
		// Backfill rows seeded before the window was known; an
		// operator-edited value is never overwritten.
		if _, err := q.ExecContext(ctx, `
			UPDATE models SET context_window = ?
			WHERE id = ? AND (context_window IS NULL OR context_window <= 0)`,
			contextWindow, id); err != nil {
			return inserted, err
		}
	}

	var fallbackID int64
	err = q.QueryRowContext(ctx,
		"SELECT id FROM fallback_config WHERE model_db_id = ?", id).Scan(&fallbackID)
	if errors.Is(err, sql.ErrNoRows) {
		if _, err := q.ExecContext(ctx, `
			INSERT INTO fallback_config (model_db_id, priority, enabled)
			VALUES (?, (SELECT COALESCE(MAX(priority), 0) + 1 FROM fallback_config), 1)`,
			id); err != nil {
			return inserted, err
		}
	} else if err != nil {
		return inserted, err
	}
	// Seeded models must also enter the profile chains that follow
	// the catalog (Default has auto_include_new_models = 1), like
	// the original's ensureModelInProfiles on every registration;
	// otherwise auto:Default cannot see them and reports no usable
	// key while plain auto routes to them.
	if err := EnsureModelInProfiles(ctx, q, id); err != nil {
		return inserted, err
	}
	return inserted, nil
}

// EnsureTokenHarborModels idempotently seeds the known TokenHarbor
// free models at boot, so a fresh database has them before any key
// exists to ask the allowance endpoint. Running it on every boot is
// one indexed lookup per model when already seeded. It returns how
// many model rows were inserted.
func EnsureTokenHarborModels(ctx context.Context, q Querier) (int, error) {
	inserted := 0
	for _, m := range TokenHarborModels {
		was, err := seedTokenHarborModel(ctx, q, m.ModelID, m.DisplayName, m.IntelligenceRank, m.SpeedRank, m.ContextWindow)
		if err != nil {
			return inserted, err
		}
		if was {
			inserted++
		}
	}
	return inserted, nil
}

// SyncTokenHarborFreeModels records the live :free lineup from an
// allowance response and seeds any current model not yet in the
// catalog. Rows no longer in the lineup are left exactly as they
// are (enabled flag and fallback untouched); the panel flags them
// "no vigente" from the recorded list. Returns rows seeded.
func SyncTokenHarborFreeModels(ctx context.Context, q Querier, current []string) (int, error) {
	if current == nil {
		current = []string{}
	}
	raw, err := json.Marshal(current)
	if err != nil {
		return 0, err
	}
	if _, err := q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		TokenHarborFreeModelsSetting, string(raw)); err != nil {
		return 0, err
	}
	seeded := 0
	for i, modelID := range current {
		modelID = strings.TrimSpace(modelID)
		if modelID == "" {
			continue
		}
		displayName := modelID + " (TokenHarbor free)"
		var contextWindow int64
		for _, known := range TokenHarborModels {
			if known.ModelID == modelID {
				displayName = known.DisplayName
				contextWindow = known.ContextWindow
				break
			}
		}
		was, err := seedTokenHarborModel(ctx, q, modelID, displayName, int64(30+i), 5, contextWindow)
		if err != nil {
			return seeded, err
		}
		if was {
			seeded++
		}
	}
	return seeded, nil
}

// TokenHarborCurrentFreeModels returns the last recorded live
// lineup and whether one has ever been recorded (false until an
// allowance read succeeds).
func TokenHarborCurrentFreeModels(ctx context.Context, q Querier) ([]string, bool, error) {
	var raw string
	err := q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", TokenHarborFreeModelsSetting).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var models []string
	if err := json.Unmarshal([]byte(raw), &models); err != nil {
		return nil, false, err
	}
	return models, true, nil
}

// nullIfZero renders an unknown context window as SQL NULL, the
// catalog's convention for unknown.
func nullIfZero(v int64) any {
	if v <= 0 {
		return nil
	}
	return v
}
