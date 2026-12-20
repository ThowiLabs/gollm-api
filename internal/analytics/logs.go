package analytics

import (
	"context"
	"math"
	"sort"
	"strings"
)

// Logs y analytics ampliados (§65): server_logs del original con
// filtros y paginación acotada, más desgloses por key/tipo/clase
// de error y percentiles de latencia/TTFB sobre requests.

type LogEntry struct {
	ID          int64
	Level       string
	Source      string
	Provider    string
	Model       string
	Event       string
	RequestID   string
	Message     string
	CreatedAtMs int64
}

type LogFilter struct {
	Level    string
	Provider string
	Model    string
	Event    string
	Text     string
	Page     int
	PerPage  int
}

type LogPage struct {
	Entries []LogEntry
	Total   int64
	Page    int
	PerPage int
	Pages   int
}

func LoadLogs(ctx context.Context, q Querier, f LogFilter) (*LogPage, error) {
	if f.PerPage <= 0 || f.PerPage > 100 {
		f.PerPage = 50
	}
	if f.Page < 1 {
		f.Page = 1
	}
	where := []string{"1 = 1"}
	var args []any
	add := func(cond string, value string) {
		if strings.TrimSpace(value) != "" {
			where = append(where, cond)
			args = append(args, strings.TrimSpace(value))
		}
	}
	add("level = ?", f.Level)
	add("provider = ?", f.Provider)
	add("model = ?", f.Model)
	add("event = ?", f.Event)
	if strings.TrimSpace(f.Text) != "" {
		where = append(where, "(message LIKE ? OR source LIKE ? OR event LIKE ?)")
		like := "%" + strings.TrimSpace(f.Text) + "%"
		args = append(args, like, like, like)
	}
	clause := strings.Join(where, " AND ")
	out := &LogPage{Page: f.Page, PerPage: f.PerPage}
	if err := q.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM server_logs WHERE "+clause, args...).Scan(&out.Total); err != nil {
		return nil, err
	}
	out.Pages = int(math.Ceil(float64(out.Total) / float64(f.PerPage)))
	if out.Pages < 1 {
		out.Pages = 1
	}
	if out.Page > out.Pages {
		out.Page = out.Pages
	}
	queryArgs := append(append([]any{}, args...), f.PerPage, (out.Page-1)*f.PerPage)
	rows, err := q.QueryContext(ctx, `
		SELECT id, level, COALESCE(source,''), COALESCE(provider,''),
		       COALESCE(model,''), COALESCE(event,''), COALESCE(request_id,''),
		       COALESCE(message,''), created_at_ms
		FROM server_logs WHERE `+clause+`
		ORDER BY id DESC LIMIT ? OFFSET ?`, queryArgs...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var e LogEntry
		if err := rows.Scan(&e.ID, &e.Level, &e.Source, &e.Provider, &e.Model,
			&e.Event, &e.RequestID, &e.Message, &e.CreatedAtMs); err != nil {
			return nil, err
		}
		out.Entries = append(out.Entries, e)
	}
	return out, rows.Err()
}

// Extra es el desglose ampliado de la ventana de Uso.
type Extra struct {
	ByKey        []Group
	ByType       []Group
	ErrorClasses []Group
	P50Latency   float64
	P99Latency   float64
	AvgTTFB      float64
	P95TTFB      float64
	InputTokens  int64
	OutputTokens int64
}

func percentile(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

func LoadExtra(ctx context.Context, q Querier, days int) (*Extra, error) {
	if days != 30 {
		days = 7
	}
	since := "-" + itoa(days-1) + " days"
	out := &Extra{}
	agg := `COUNT(*), COALESCE(` + successExpr + `, 0),
		COALESCE(SUM(input_tokens + output_tokens), 0),
		COALESCE(AVG(CASE WHEN latency_ms > 0 THEN latency_ms END), 0)`
	groups := func(query string) ([]Group, error) {
		rows, err := q.QueryContext(ctx, query, since)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var res []Group
		for rows.Next() {
			var g Group
			if err := rows.Scan(&g.Name, &g.Requests, &g.Success, &g.Tokens, &g.AvgLatency); err != nil {
				return nil, err
			}
			res = append(res, g)
		}
		return res, rows.Err()
	}
	var err error
	if out.ByKey, err = groups(`
		SELECT COALESCE(NULLIF(k.label,''), k.platform || ' #' || k.id, 'sin key'),
		       COUNT(*), COALESCE(SUM(CASE WHEN r.status = 'success' THEN 1 ELSE 0 END), 0),
		       COALESCE(SUM(r.input_tokens + r.output_tokens), 0),
		       COALESCE(AVG(CASE WHEN r.latency_ms > 0 THEN r.latency_ms END), 0)
		FROM requests r LEFT JOIN api_keys k ON k.id = r.key_id
		WHERE date(r.created_at) >= date('now', ?)
		GROUP BY 1 ORDER BY COUNT(*) DESC, 1 LIMIT 15`); err != nil {
		return nil, err
	}
	if out.ByType, err = groups(`
		SELECT COALESCE(NULLIF(request_type,''),'chat'), ` + agg + `
		FROM requests WHERE date(created_at) >= date('now', ?)
		GROUP BY 1 ORDER BY COUNT(*) DESC, 1`); err != nil {
		return nil, err
	}
	// Clase §55: el error registrado lleva prefijo [clase].
	if out.ErrorClasses, err = groups(`
		SELECT CASE
			WHEN error LIKE '[%]%' THEN substr(error, 2, instr(error, ']') - 2)
			ELSE 'sin_clase' END, COUNT(*), 0, 0, 0
		FROM requests
		WHERE date(created_at) >= date('now', ?) AND status <> 'success'
		GROUP BY 1 ORDER BY COUNT(*) DESC, 1 LIMIT 15`); err != nil {
		return nil, err
	}
	_ = q.QueryRowContext(ctx, `
		SELECT COALESCE(SUM(input_tokens),0), COALESCE(SUM(output_tokens),0),
		       COALESCE(AVG(CASE WHEN ttfb_ms > 0 THEN ttfb_ms END),0)
		FROM requests WHERE date(created_at) >= date('now', ?)`, since).
		Scan(&out.InputTokens, &out.OutputTokens, &out.AvgTTFB)
	collect := func(column string) []float64 {
		rows, err := q.QueryContext(ctx,
			"SELECT "+column+" FROM requests WHERE date(created_at) >= date('now', ?) AND "+column+" > 0", since)
		if err != nil {
			return nil
		}
		defer rows.Close()
		var vals []float64
		for rows.Next() {
			var v float64
			if rows.Scan(&v) == nil {
				vals = append(vals, v)
			}
		}
		sort.Float64s(vals)
		return vals
	}
	lat := collect("latency_ms")
	out.P50Latency = percentile(lat, 0.50)
	out.P99Latency = percentile(lat, 0.99)
	out.P95TTFB = percentile(collect("ttfb_ms"), 0.95)
	return out, nil
}

func itoa(v int) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var buf [12]byte
	i := len(buf)
	for v > 0 {
		i--
		buf[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
