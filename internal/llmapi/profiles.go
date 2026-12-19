package llmapi

import (
	"context"
	"database/sql"
	"errors"
)

// Profile chain backfill, mirroring the original's
// services/profile-models.ts (ensureModelInProfiles /
// ensureAllModelsInProfiles). Chains that follow the whole catalog
// (auto_include_new_models = 1, like the Default profile) and
// chains with a keyword rule receive every fallback model they are
// missing; a chain with a rule gets only matching models, even
// when it also follows the catalog. A row that already exists is
// the user's (or an earlier sync's) decision and is never touched:
// a model switched off by hand stays off. New rows append after
// the chain's current priorities, carrying the fallback row's
// enabled/disabled_by_retirement.
//
// This is what keeps auto:<profile> able to route to models seeded
// after the profile was created (TokenHarbor free models, catalog
// sync additions, custom registrations): without the backfill the
// Default chain held only the original 108 catalog models and
// auto:Default found no model with a usable key while plain auto
// routed fine.

type backfillProfile struct {
	id      int64
	include []string
	exclude []string
}

func backfillProfiles(ctx context.Context, q Querier) ([]backfillProfile, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT id, auto_include_new_models, include_keywords, exclude_keywords
		FROM profiles
		WHERE auto_include_new_models = 1
		   OR (include_keywords IS NOT NULL AND TRIM(include_keywords) != '')
		ORDER BY id ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var profiles []backfillProfile
	for rows.Next() {
		var id int64
		var auto int
		var inc, exc sql.NullString
		if err := rows.Scan(&id, &auto, &inc, &exc); err != nil {
			return nil, err
		}
		p := backfillProfile{id: id, include: ParseKeywords(inc.String), exclude: ParseKeywords(exc.String)}
		if len(p.include) > 0 || auto == 1 {
			profiles = append(profiles, p)
		}
	}
	return profiles, rows.Err()
}

func (p backfillProfile) accepts(modelID string) bool {
	return len(p.include) == 0 || MatchesKeywords(modelID, p.include, p.exclude)
}

// EnsureModelInProfiles appends one fallback model to every
// backfill chain missing it. A model with no fallback row is a
// no-op, like the original.
func EnsureModelInProfiles(ctx context.Context, q Querier, modelDBID int64) error {
	var fbEnabled, fbRetired int
	var modelID string
	err := q.QueryRowContext(ctx, `
		SELECT f.enabled, f.disabled_by_retirement, m.model_id
		FROM fallback_config f JOIN models m ON m.id = f.model_db_id
		WHERE f.model_db_id = ?`, modelDBID).Scan(&fbEnabled, &fbRetired, &modelID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	profiles, err := backfillProfiles(ctx, q)
	if err != nil {
		return err
	}
	for _, p := range profiles {
		if !p.accepts(modelID) {
			continue
		}
		var exists int
		if err := q.QueryRowContext(ctx,
			`SELECT 1 FROM profile_models WHERE profile_id = ? AND model_db_id = ?`,
			p.id, modelDBID).Scan(&exists); err == nil {
			continue
		}
		var maxPriority int64
		if err := q.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(priority), 0) FROM profile_models WHERE profile_id = ?`,
			p.id).Scan(&maxPriority); err != nil {
			return err
		}
		if _, err := q.ExecContext(ctx, `
			INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
			VALUES (?, ?, ?, ?, ?)`, p.id, modelDBID, maxPriority+1, fbEnabled, fbRetired); err != nil {
			return err
		}
	}
	return nil
}

// EnsureAllModelsInProfiles appends every missing fallback model
// to every backfill chain, in fallback priority order. It returns
// how many profile_models rows were inserted. Running it on every
// boot repairs databases whose chains predate a seeded model.
func EnsureAllModelsInProfiles(ctx context.Context, q Querier) (int, error) {
	profiles, err := backfillProfiles(ctx, q)
	if err != nil {
		return 0, err
	}
	inserted := 0
	for _, p := range profiles {
		missing, err := q.QueryContext(ctx, `
			SELECT m.id, m.model_id, f.enabled, f.disabled_by_retirement
			FROM fallback_config f
			JOIN models m ON m.id = f.model_db_id
			LEFT JOIN profile_models pm ON pm.profile_id = ? AND pm.model_db_id = m.id
			WHERE pm.id IS NULL
			ORDER BY f.priority, m.id`, p.id)
		if err != nil {
			return inserted, err
		}
		type missingRow struct {
			id      int64
			modelID string
			enabled int
			retired int
		}
		var list []missingRow
		for missing.Next() {
			var r missingRow
			if err := missing.Scan(&r.id, &r.modelID, &r.enabled, &r.retired); err != nil {
				missing.Close()
				return inserted, err
			}
			if p.accepts(r.modelID) {
				list = append(list, r)
			}
		}
		missing.Close()
		if err := missing.Err(); err != nil {
			return inserted, err
		}
		if len(list) == 0 {
			continue
		}
		var maxPriority int64
		if err := q.QueryRowContext(ctx,
			`SELECT COALESCE(MAX(priority), 0) FROM profile_models WHERE profile_id = ?`,
			p.id).Scan(&maxPriority); err != nil {
			return inserted, err
		}
		for i, r := range list {
			if _, err := q.ExecContext(ctx, `
				INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
				VALUES (?, ?, ?, ?, ?)`, p.id, r.id, maxPriority+int64(i)+1, r.enabled, r.retired); err != nil {
				return inserted, err
			}
			inserted++
		}
	}
	return inserted, nil
}
