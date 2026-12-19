// Package analytics aggregates the original requests table for the
// Uso page: read-only queries over the Level B database, no new
// tables. created_at is SQLite datetime('now') text (UTC), so day
// buckets are UTC days, like the dashboard's "today" counters.
package analytics

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"sort"
	"time"
)

// Querier is satisfied by *sql.DB (tests) and the framework's
// *db.DB (handlers).
type Querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// Day is one UTC day bucket.
type Day struct {
	Date     string
	Requests int64
	Success  int64
	Tokens   int64
}

// Group is one platform or model aggregate.
type Group struct {
	Name       string
	Requests   int64
	Success    int64
	Tokens     int64
	AvgLatency float64
}

// SuccessRate is 0..100, or -1 with no requests.
func (g Group) SuccessRate() float64 {
	if g.Requests == 0 {
		return -1
	}
	return 100 * float64(g.Success) / float64(g.Requests)
}

// RecentError is one failed attempt.
type RecentError struct {
	CreatedAt string
	Platform  string
	ModelID   string
	Error     string
}

// Report is the whole Uso page payload for a window.
type Report struct {
	Days        int
	Requests    int64
	Success     int64
	Tokens      int64
	AvgLatency  float64
	P95Latency  float64
	Daily       []Day
	ByPlatform  []Group
	TopModels   []Group
	RecentError []RecentError
	// Search (ronda C): search_requests aggregates for the window,
	// like the original's searchAnalytics (total = ok searches,
	// success rate and latency over every attempt).
	SearchTotal       int64
	SearchToday       int64
	SearchAttempts    int64
	SearchSuccessRate float64
	SearchAvgLatency  float64
	SearchByEngine    []Group
	// Decision (ronda D1): decision_requests aggregates, same
	// shape as search. Specialist traffic rides requests with
	// request_type translation/summarization (already counted).
	DecisionTotal       int64
	DecisionToday       int64
	DecisionAttempts    int64
	DecisionSuccessRate float64
	DecisionAvgLatency  float64
	DecisionByModel     []Group
}

// SuccessRate is 0..100, or -1 with no requests.
func (r Report) SuccessRate() float64 {
	if r.Requests == 0 {
		return -1
	}
	return 100 * float64(r.Success) / float64(r.Requests)
}

const successExpr = "SUM(CASE WHEN status = 'success' THEN 1 ELSE 0 END)"

// Load aggregates the last days UTC days (today included).
func Load(ctx context.Context, q Querier, days int, now time.Time) (*Report, error) {
	if days != 30 {
		days = 7
	}
	since := fmt.Sprintf("-%d days", days-1)
	rep := &Report{Days: days}

	err := q.QueryRowContext(ctx, `
		SELECT COUNT(*), COALESCE(`+successExpr+`, 0),
		       COALESCE(SUM(input_tokens + output_tokens), 0),
		       COALESCE(AVG(CASE WHEN latency_ms > 0 THEN latency_ms END), 0)
		FROM requests WHERE date(created_at) >= date('now', ?)`, since).
		Scan(&rep.Requests, &rep.Success, &rep.Tokens, &rep.AvgLatency)
	if err != nil {
		return nil, err
	}

	// p95 over the window's latencies, computed in Go: SQLite has
	// no percentile aggregate and the window is bounded.
	rows, err := q.QueryContext(ctx, `
		SELECT latency_ms FROM requests
		WHERE date(created_at) >= date('now', ?) AND latency_ms > 0`, since)
	if err != nil {
		return nil, err
	}
	var lat []float64
	for rows.Next() {
		var v float64
		if err := rows.Scan(&v); err != nil {
			rows.Close()
			return nil, err
		}
		lat = append(lat, v)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(lat) > 0 {
		sort.Float64s(lat)
		idx := int(math.Ceil(0.95*float64(len(lat)))) - 1
		rep.P95Latency = lat[idx]
	}

	// Daily buckets, zero-filled so the chart has every day.
	byDate := map[string]*Day{}
	rows, err = q.QueryContext(ctx, `
		SELECT date(created_at), COUNT(*), COALESCE(`+successExpr+`, 0),
		       COALESCE(SUM(input_tokens + output_tokens), 0)
		FROM requests WHERE date(created_at) >= date('now', ?)
		GROUP BY date(created_at)`, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var d Day
		if err := rows.Scan(&d.Date, &d.Requests, &d.Success, &d.Tokens); err != nil {
			rows.Close()
			return nil, err
		}
		byDate[d.Date] = &d
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	today := now.UTC().Truncate(24 * time.Hour)
	for i := days - 1; i >= 0; i-- {
		key := today.AddDate(0, 0, -i).Format("2006-01-02")
		if d, ok := byDate[key]; ok {
			rep.Daily = append(rep.Daily, *d)
		} else {
			rep.Daily = append(rep.Daily, Day{Date: key})
		}
	}

	groups := func(query string) ([]Group, error) {
		rows, err := q.QueryContext(ctx, query, since)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []Group
		for rows.Next() {
			var g Group
			if err := rows.Scan(&g.Name, &g.Requests, &g.Success, &g.Tokens, &g.AvgLatency); err != nil {
				return nil, err
			}
			out = append(out, g)
		}
		return out, rows.Err()
	}
	agg := `COUNT(*), COALESCE(` + successExpr + `, 0),
		COALESCE(SUM(input_tokens + output_tokens), 0),
		COALESCE(AVG(CASE WHEN latency_ms > 0 THEN latency_ms END), 0)`
	if rep.ByPlatform, err = groups(`
		SELECT platform, ` + agg + ` FROM requests
		WHERE date(created_at) >= date('now', ?)
		GROUP BY platform ORDER BY COUNT(*) DESC, platform`); err != nil {
		return nil, err
	}
	if rep.TopModels, err = groups(`
		SELECT COALESCE(NULLIF(served_model, ''), model_id), ` + agg + ` FROM requests
		WHERE date(created_at) >= date('now', ?)
		GROUP BY 1 ORDER BY COUNT(*) DESC, 1 LIMIT 10`); err != nil {
		return nil, err
	}

	rows, err = q.QueryContext(ctx, `
		SELECT created_at, platform, model_id, COALESCE(error, '')
		FROM requests
		WHERE date(created_at) >= date('now', ?) AND status <> 'success'
		ORDER BY id DESC LIMIT 10`, since)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var e RecentError
		if err := rows.Scan(&e.CreatedAt, &e.Platform, &e.ModelID, &e.Error); err != nil {
			rows.Close()
			return nil, err
		}
		rep.RecentError = append(rep.RecentError, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	// Search aggregates; a missing table (pre-search DB copy) is
	// not fatal for the rest of Uso.
	var searchOK int64
	if err := q.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
		       COALESCE(AVG(latency_ms), 0)
		FROM search_requests WHERE date(created_at) >= date('now', ?)`, since).
		Scan(&rep.SearchAttempts, &searchOK, &rep.SearchAvgLatency); err == nil {
		rep.SearchTotal = searchOK
		if rep.SearchAttempts > 0 {
			rep.SearchSuccessRate = math.Round(1000*float64(searchOK)/float64(rep.SearchAttempts)) / 10
		}
		_ = q.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM search_requests
			WHERE status = 'ok' AND created_at >= datetime('now', 'start of day')`).
			Scan(&rep.SearchToday)
		engineRows, err := q.QueryContext(ctx, `
			SELECT engine_id, COUNT(*),
			       COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
			       0, COALESCE(AVG(latency_ms), 0)
			FROM search_requests
			WHERE date(created_at) >= date('now', ?)
			GROUP BY engine_id ORDER BY COUNT(*) DESC, engine_id`, since)
		if err == nil {
			defer engineRows.Close()
			for engineRows.Next() {
				var g Group
				if engineRows.Scan(&g.Name, &g.Requests, &g.Success, &g.Tokens, &g.AvgLatency) == nil {
					rep.SearchByEngine = append(rep.SearchByEngine, g)
				}
			}
		}
	}
	// Decision aggregates; missing table is not fatal.
	var decisionOK int64
	if err := q.QueryRowContext(ctx, `
		SELECT COUNT(*),
		       COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
		       COALESCE(AVG(latency_ms), 0)
		FROM decision_requests WHERE date(created_at) >= date('now', ?)`, since).
		Scan(&rep.DecisionAttempts, &decisionOK, &rep.DecisionAvgLatency); err == nil {
		rep.DecisionTotal = decisionOK
		if rep.DecisionAttempts > 0 {
			rep.DecisionSuccessRate = math.Round(1000*float64(decisionOK)/float64(rep.DecisionAttempts)) / 10
		}
		_ = q.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM decision_requests
			WHERE status = 'ok' AND created_at >= datetime('now', 'start of day')`).
			Scan(&rep.DecisionToday)
		modelRows, err := q.QueryContext(ctx, `
			SELECT model_id, COUNT(*),
			       COALESCE(SUM(CASE WHEN status = 'ok' THEN 1 ELSE 0 END), 0),
			       COALESCE(SUM(input_tokens), 0), COALESCE(AVG(latency_ms), 0)
			FROM decision_requests
			WHERE date(created_at) >= date('now', ?)
			GROUP BY model_id ORDER BY COUNT(*) DESC, model_id`, since)
		if err == nil {
			defer modelRows.Close()
			for modelRows.Next() {
				var g Group
				if modelRows.Scan(&g.Name, &g.Requests, &g.Success, &g.Tokens, &g.AvgLatency) == nil {
					rep.DecisionByModel = append(rep.DecisionByModel, g)
				}
			}
		}
	}
	return rep, nil
}
