package llmapi

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"app/internal/freellmdb"
)

// testDB opens a migrated Level B database in a temp dir: the real
// schema, so seed/favorite/rating SQL runs against the original
// tables exactly as in production.
func testDB(t *testing.T) *sql.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "test.db")
	db, err := freellmdb.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	if _, err := freellmdb.Run(context.Background(), db, path, 0); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestEnsureTokenHarborIdempotent(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	var modelsBefore, fallbackBefore int
	db.QueryRow("SELECT COUNT(*) FROM models").Scan(&modelsBefore)
	db.QueryRow("SELECT COUNT(*) FROM fallback_config").Scan(&fallbackBefore)

	inserted, err := EnsureTokenHarborModels(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != len(TokenHarborModels) {
		t.Fatalf("first seed inserted %d, want %d", inserted, len(TokenHarborModels))
	}
	// Second boot: nothing new, counts stable.
	inserted, err = EnsureTokenHarborModels(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != 0 {
		t.Fatalf("second seed inserted %d, want 0", inserted)
	}
	var modelsAfter, fallbackAfter, th int
	db.QueryRow("SELECT COUNT(*) FROM models").Scan(&modelsAfter)
	db.QueryRow("SELECT COUNT(*) FROM fallback_config").Scan(&fallbackAfter)
	db.QueryRow("SELECT COUNT(*) FROM models WHERE platform = 'tokenharbor' AND source = 'gollm' AND enabled = 1 AND rpm_limit = 60").Scan(&th)
	if modelsAfter != modelsBefore+len(TokenHarborModels) ||
		fallbackAfter != fallbackBefore+len(TokenHarborModels) || th != len(TokenHarborModels) {
		t.Fatalf("models %d->%d fallback %d->%d tokenharbor %d",
			modelsBefore, modelsAfter, fallbackBefore, fallbackAfter, th)
	}
	// Fallback entries sit after every pre-existing priority.
	var minTH, maxOther int
	db.QueryRow(`SELECT MIN(f.priority) FROM fallback_config f
		JOIN models m ON m.id = f.model_db_id WHERE m.platform = 'tokenharbor'`).Scan(&minTH)
	db.QueryRow(`SELECT MAX(f.priority) FROM fallback_config f
		JOIN models m ON m.id = f.model_db_id WHERE m.platform != 'tokenharbor'`).Scan(&maxOther)
	if minTH <= maxOther {
		t.Fatalf("tokenharbor fallback starts at %d, existing max %d", minTH, maxOther)
	}
}

func TestToggleFavoritePersists(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if ids, err := FavoriteIDs(ctx, db); err != nil || len(ids) != 0 {
		t.Fatalf("initial favorites %v err %v", ids, err)
	}
	on, err := ToggleFavorite(ctx, db, 42)
	if err != nil || !on {
		t.Fatalf("toggle on: %v %v", on, err)
	}
	if _, err := ToggleFavorite(ctx, db, 7); err != nil {
		t.Fatal(err)
	}
	ids, err := FavoriteIDs(ctx, db)
	if err != nil || len(ids) != 2 || ids[0] != 42 || ids[1] != 7 {
		t.Fatalf("favorites %v err %v", ids, err)
	}
	on, err = ToggleFavorite(ctx, db, 42)
	if err != nil || on {
		t.Fatalf("toggle off: %v %v", on, err)
	}
	ids, _ = FavoriteIDs(ctx, db)
	if len(ids) != 1 || ids[0] != 7 {
		t.Fatalf("after unmark %v", ids)
	}
	// The row is a plain settings entry the original ignores.
	var raw string
	if err := db.QueryRow("SELECT value FROM settings WHERE key = ?", FavoritesSetting).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != "[7]" {
		t.Fatalf("settings value %q", raw)
	}
}

func TestRatingsFromRequests(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	// Three enabled catalog models to attach traffic to.
	var ids []int64
	rows, err := db.Query("SELECT id FROM models WHERE enabled = 1 ORDER BY id LIMIT 3")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id int64
		rows.Scan(&id)
		ids = append(ids, id)
	}
	rows.Close()
	if len(ids) != 3 {
		t.Fatalf("enabled models %v", ids)
	}
	seed := func(modelDBID int64, status string, latency int64, age string) {
		_, err := db.Exec(`INSERT INTO requests
			(platform, model_id, status, latency_ms, model_db_id, created_at)
			VALUES ('groq', 'm', ?, ?, ?, datetime('now', ?))`,
			status, latency, modelDBID, age)
		if err != nil {
			t.Fatal(err)
		}
	}
	// First model: 9/10 success, 500 ms average.
	for i := 0; i < 9; i++ {
		seed(ids[0], "success", 500, "-1 day")
	}
	seed(ids[0], "error", 500, "-1 day")
	// Second: all failures, slow. Third: only old traffic.
	for i := 0; i < 4; i++ {
		seed(ids[1], "error", 9000, "-2 days")
	}
	seed(ids[2], "success", 100, "-30 days")

	ratings, err := Ratings(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	r1 := ratings[ids[0]]
	if r1.Requests != 10 || r1.Successes != 9 {
		t.Fatalf("model 1 rating %+v", r1)
	}
	// 5*(0.7*0.9 + 0.3*(1-log10(5)/2)) = 5*(0.63+0.3*0.6505) = 4.126
	if r1.Score < 4.1 || r1.Score > 4.15 {
		t.Fatalf("model 1 score %f", r1.Score)
	}
	if got := Stars(r1); got != "★★★★☆" {
		t.Fatalf("model 1 stars %q", got)
	}
	if ratings[ids[1]].Score > 0.2 || Stars(ratings[ids[1]]) != "☆☆☆☆☆" {
		t.Fatalf("second model rating %+v stars %q", ratings[ids[1]], Stars(ratings[ids[1]]))
	}
	if _, ok := ratings[ids[2]]; ok {
		t.Fatalf("old traffic counted: %+v", ratings[ids[2]])
	}
	if got := Stars(Rating{}); got != "—" {
		t.Fatalf("no-data stars %q", got)
	}
	best, err := BestModels(ctx, db, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(best) == 0 || best[0].DBID != ids[0] {
		t.Fatalf("best %+v", best)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestAutoFavoritesFirstAndTokenHarborRegistry: auto tries the
// favorite model before the fallback head, and a tokenharbor key
// with no base_url override calls the registry base URL.
func TestAutoFavoritesFirstAndTokenHarborRegistry(t *testing.T) {
	var urls []string
	svc := &Service{
		Store: &fakeStore{
			unified: "sk-test",
			auto: []Model{
				{DBID: 1, Platform: "groq", ModelID: "groq-model"},
				{DBID: 2, Platform: "tokenharbor", ModelID: "deepseek-v4-flash:free"},
			},
			favorites: []int64{2},
			keys: map[int64][]Key{
				1: {{ID: 1, Platform: "groq", EncryptedKey: "gsk"}},
				2: {{ID: 2, Platform: "tokenharbor", EncryptedKey: "thk_live_test"}},
			},
		},
		Decrypt: func(encrypted, iv, tag string) (string, error) { return encrypted, nil },
		HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			urls = append(urls, r.URL.String()+" auth="+r.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body: io.NopCloser(strings.NewReader(
					`{"choices":[{"message":{"content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)),
			}, nil
		})},
	}
	res := svc.Chat(context.Background(), []byte(`{"model":"auto","messages":[]}`))
	if res.Status != 200 {
		t.Fatalf("status %d body %s", res.Status, res.Body)
	}
	// The :free route first reads the (free, read-only) allowance,
	// then chats against the registry base URL.
	if len(urls) != 2 || !strings.HasPrefix(urls[0], "https://tokenharbor.ai/api/cli/free-tier") ||
		!strings.HasPrefix(urls[1], "https://tokenharbor.ai/v1/chat/completions") ||
		!strings.Contains(urls[1], "Bearer thk_live_test") {
		t.Fatalf("upstream calls %v", urls)
	}
}

func TestModelsBodyFavoriteFlag(t *testing.T) {
	svc := testService(&fakeStore{
		models: []Model{
			{DBID: 1, Platform: "groq", ModelID: "a"},
			{DBID: 2, Platform: "tokenharbor", ModelID: "deepseek-v4-flash:free"},
		},
		favorites: []int64{2},
	})
	body, err := svc.ModelsBody(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Data []struct {
			ID       string `json:"id"`
			Favorite bool   `json:"favorite"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, m := range parsed.Data {
		got[m.ID] = m.Favorite
	}
	if got["auto"] || got["a"] || !got["deepseek-v4-flash:free"] {
		t.Fatalf("favorite flags %v body %s", got, body)
	}
}
