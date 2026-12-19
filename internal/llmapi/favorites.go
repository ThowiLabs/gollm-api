package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// Querier is the slice of database/sql the favorites, ratings and
// seed helpers need, satisfied by *sql.DB and by the framework's
// request connection (db.From).
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// FavoritesSetting is the settings row holding the owner's favorite
// model ids as a JSON array. It is a gollm-api row in the original
// settings table: the original ignores settings keys it does not
// know, so Level B database equality is untouched (no new table or
// column).
const FavoritesSetting = "gollm_favorite_models"

// FavoriteIDs returns the favorite models.id values, in the order
// they were marked.
func FavoriteIDs(ctx context.Context, q Querier) ([]int64, error) {
	var raw string
	err := q.QueryRowContext(ctx,
		"SELECT value FROM settings WHERE key = ?", FavoritesSetting).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []int64
	if err := json.Unmarshal([]byte(raw), &ids); err != nil {
		return nil, fmt.Errorf("llmapi: %s is not a JSON array of ids: %w", FavoritesSetting, err)
	}
	return ids, nil
}

// FavoriteSet is FavoriteIDs as a set.
func FavoriteSet(ctx context.Context, q Querier) (map[int64]bool, error) {
	ids, err := FavoriteIDs(ctx, q)
	if err != nil {
		return nil, err
	}
	set := make(map[int64]bool, len(ids))
	for _, id := range ids {
		set[id] = true
	}
	return set, nil
}

func saveFavoriteIDs(ctx context.Context, q Querier, ids []int64) error {
	if ids == nil {
		ids = []int64{}
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `
		INSERT INTO settings (key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		FavoritesSetting, string(raw))
	return err
}

// ToggleFavorite marks or unmarks one model and reports its new
// state. Favorites keep marking order; unmarking removes the id.
func ToggleFavorite(ctx context.Context, q Querier, modelDBID int64) (bool, error) {
	ids, err := FavoriteIDs(ctx, q)
	if err != nil {
		return false, err
	}
	for i, id := range ids {
		if id == modelDBID {
			ids = append(ids[:i], ids[i+1:]...)
			return false, saveFavoriteIDs(ctx, q, ids)
		}
	}
	ids = append(ids, modelDBID)
	return true, saveFavoriteIDs(ctx, q, ids)
}

// Rating is one model's measured performance over the last 7 days,
// from the original requests table.
type Rating struct {
	ModelDBID    int64
	Requests     int64
	Successes    int64
	AvgLatencyMs float64
	// Score is 0-5 stars; only meaningful when Requests > 0.
	Score float64
}

// RatingScore turns a success rate and an average latency into
// 0-5 stars: 70% reliability, 30% speed. The speed term is 1 at
// 100 ms or faster and decays logarithmically to 0 at 10 s:
//
//	score = 5 * (0.7*successRate + 0.3*clamp(1 - log10(avgMs/100)/2, 0, 1))
func RatingScore(successRate, avgLatencyMs float64) float64 {
	speed := 1.0
	if avgLatencyMs > 100 {
		speed = 1 - math.Log10(avgLatencyMs/100)/2
		if speed < 0 {
			speed = 0
		}
	}
	if successRate < 0 {
		successRate = 0
	}
	if successRate > 1 {
		successRate = 1
	}
	return 5 * (0.7*successRate + 0.3*speed)
}

// Stars renders a score as five star glyphs, rounded to the nearest
// whole star. No data renders as an em dash, not zero stars: a model
// nobody called has not earned a bad rating.
func Stars(r Rating) string {
	if r.Requests == 0 {
		return "—"
	}
	full := int(math.Round(r.Score))
	if full < 0 {
		full = 0
	}
	if full > 5 {
		full = 5
	}
	return strings.Repeat("★", full) + strings.Repeat("☆", 5-full)
}

// Ratings aggregates the last 7 days of requests per catalog model.
// Attempts recorded before model_db_id existed, or for models since
// removed, simply do not join and are skipped.
func Ratings(ctx context.Context, q Querier) (map[int64]Rating, error) {
	rows, err := q.QueryContext(ctx, `
		SELECT model_db_id, COUNT(*),
		       SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END),
		       AVG(latency_ms)
		FROM requests
		WHERE model_db_id IS NOT NULL
		  AND created_at >= datetime('now', '-7 days')
		GROUP BY model_db_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Rating{}
	for rows.Next() {
		var r Rating
		var avg sql.NullFloat64
		if err := rows.Scan(&r.ModelDBID, &r.Requests, &r.Successes, &avg); err != nil {
			return nil, err
		}
		r.AvgLatencyMs = avg.Float64
		if r.Requests > 0 {
			r.Score = RatingScore(float64(r.Successes)/float64(r.Requests), r.AvgLatencyMs)
		}
		out[r.ModelDBID] = r
	}
	return out, rows.Err()
}

// RatedModel is a catalog model with its rating, for the dashboard's
// "Mejores modelos" widget.
type RatedModel struct {
	Model
	Rating Rating
}

// BestModels returns the top rated models of the last 7 days: score
// first, request count as the tiebreak, so a 5-star model with one
// call does not outrank a 4.9 with a thousand.
func BestModels(ctx context.Context, q Querier, limit int) ([]RatedModel, error) {
	ratings, err := Ratings(ctx, q)
	if err != nil {
		return nil, err
	}
	if len(ratings) == 0 {
		return nil, nil
	}
	rows, err := q.QueryContext(ctx,
		"SELECT "+modelColumns+" FROM models WHERE enabled = 1")
	if err != nil {
		return nil, err
	}
	models, err := scanModels(rows)
	if err != nil {
		return nil, err
	}
	var out []RatedModel
	for _, m := range models {
		if r, ok := ratings[m.DBID]; ok && r.Requests > 0 {
			out = append(out, RatedModel{Model: m, Rating: r})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rating.Score != out[j].Rating.Score {
			return out[i].Rating.Score > out[j].Rating.Score
		}
		return out[i].Rating.Requests > out[j].Rating.Requests
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
