package llmapi

import (
	"context"
	"testing"
)

// Regression: TokenHarbor models seeded after the Default profile
// was created never entered its chain, so auto:Default reported
// "ningún modelo del perfil Default tiene una API key utilizable"
// while plain auto routed to TokenHarbor. Default follows the
// whole catalog (auto_include_new_models = 1), so seeding and the
// boot backfill must append the new models to its chain, like the
// original's ensureModelInProfiles/ensureAllModelsInProfiles.
func TestSeededModelsEnterDefaultProfileChain(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)

	var defaultID int64
	var autoInclude int
	if err := db.QueryRow(
		"SELECT id, auto_include_new_models FROM profiles WHERE type = 'default'").
		Scan(&defaultID, &autoInclude); err != nil {
		t.Fatal(err)
	}
	if autoInclude != 1 {
		t.Fatalf("Default auto_include_new_models = %d, want 1", autoInclude)
	}
	var chainBefore, maxBefore int
	db.QueryRow("SELECT COUNT(*), COALESCE(MAX(priority),0) FROM profile_models WHERE profile_id = ?",
		defaultID).Scan(&chainBefore, &maxBefore)

	if _, err := EnsureTokenHarborModels(ctx, db); err != nil {
		t.Fatal(err)
	}
	var thInChain, thEnabled, minTHPriority int
	db.QueryRow(`SELECT COUNT(*), COALESCE(SUM(pm.enabled),0), COALESCE(MIN(pm.priority),0)
		FROM profile_models pm JOIN models m ON m.id = pm.model_db_id
		WHERE pm.profile_id = ? AND m.platform = 'tokenharbor'`, defaultID).
		Scan(&thInChain, &thEnabled, &minTHPriority)
	if thInChain != len(TokenHarborModels) || thEnabled != len(TokenHarborModels) {
		t.Fatalf("tokenharbor in Default chain = %d (enabled %d), want %d enabled",
			thInChain, thEnabled, len(TokenHarborModels))
	}
	if minTHPriority <= maxBefore {
		t.Fatalf("tokenharbor chain priority starts at %d, existing max %d", minTHPriority, maxBefore)
	}

	// Simulate a database from before the fix: chain rows missing.
	// The boot backfill restores them, then is a no-op.
	if _, err := db.Exec(`DELETE FROM profile_models WHERE profile_id = ? AND model_db_id IN
		(SELECT id FROM models WHERE platform = 'tokenharbor')`, defaultID); err != nil {
		t.Fatal(err)
	}
	inserted, err := EnsureAllModelsInProfiles(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != len(TokenHarborModels) {
		t.Fatalf("backfill inserted %d, want %d", inserted, len(TokenHarborModels))
	}
	inserted, err = EnsureAllModelsInProfiles(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if inserted != 0 {
		t.Fatalf("second backfill inserted %d, want 0", inserted)
	}

	// An existing row is the user's decision: switched off by hand
	// stays off, and the backfill does not duplicate it.
	if _, err := db.Exec(`UPDATE profile_models SET enabled = 0
		WHERE profile_id = ? AND model_db_id =
		(SELECT id FROM models WHERE platform = 'tokenharbor' ORDER BY id LIMIT 1)`, defaultID); err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureAllModelsInProfiles(ctx, db); err != nil {
		t.Fatal(err)
	}
	var off int
	db.QueryRow(`SELECT COUNT(*) FROM profile_models pm JOIN models m ON m.id = pm.model_db_id
		WHERE pm.profile_id = ? AND m.platform = 'tokenharbor' AND pm.enabled = 0`, defaultID).Scan(&off)
	if off != 1 {
		t.Fatalf("hand-disabled tokenharbor rows = %d, want 1", off)
	}
}

func TestBackfillRespectsCuratedAndKeywordProfiles(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if _, err := EnsureTokenHarborModels(ctx, db); err != nil {
		t.Fatal(err)
	}
	// Curated chain: no auto-include, no keyword rule. A catalog
	// backfill must not quietly refill it.
	res, err := db.Exec(`INSERT INTO profiles (name, emoji, color, type, sort_order, auto_include_new_models)
		VALUES ('curado', '', '#000000', 'custom', 90, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	curatedID, _ := res.LastInsertId()
	// Keyword chain: only models whose id matches enter.
	res, err = db.Exec(`INSERT INTO profiles (name, emoji, color, type, sort_order, auto_include_new_models, include_keywords)
		VALUES ('flashy', '', '#000000', 'custom', 91, 0, 'flash')`)
	if err != nil {
		t.Fatal(err)
	}
	keywordID, _ := res.LastInsertId()

	if _, err := EnsureAllModelsInProfiles(ctx, db); err != nil {
		t.Fatal(err)
	}
	var curated int
	db.QueryRow("SELECT COUNT(*) FROM profile_models WHERE profile_id = ?", curatedID).Scan(&curated)
	if curated != 0 {
		t.Fatalf("curated profile got %d backfilled rows, want 0", curated)
	}
	var flashIn, mimoIn int
	db.QueryRow(`SELECT COUNT(*) FROM profile_models pm JOIN models m ON m.id = pm.model_db_id
		WHERE pm.profile_id = ? AND m.platform = 'tokenharbor' AND m.model_id LIKE '%flash%'`,
		keywordID).Scan(&flashIn)
	db.QueryRow(`SELECT COUNT(*) FROM profile_models pm JOIN models m ON m.id = pm.model_db_id
		WHERE pm.profile_id = ? AND m.platform = 'tokenharbor' AND m.model_id = 'mimo-v2.5:free'`,
		keywordID).Scan(&mimoIn)
	if flashIn == 0 || mimoIn != 0 {
		t.Fatalf("keyword profile flash=%d mimo-v2.5=%d, want flash>0 mimo-v2.5=0", flashIn, mimoIn)
	}
}
