package freellmdb

import "database/sql"

// up20260101_000000_legacy_baseline ports the original baseline up():
// the squashed legacy initDb — create tables, init the encryption key,
// seed the model catalog and apply model-data migrations V1-V25, then
// pricing, embeddings, media, quirks, the unified key and profiles.
// The original down() throws ("Legacy baseline is irreversible"); the
// Go port is up-only like the rest of this package.
//
// V25 is the LAST model-data migration in the original: since the
// premium live catalog shipped, model/limit data reaches installs via
// catalog-sync, not migrations. The seeded catalog therefore matches
// the pinned reference commit, not necessarily today's live catalog.
func up20260101_000000_legacy_baseline(tx *sql.Tx, dbPath string) error {
	steps := []func(*sql.Tx) error{
		baselineCreateTables,
		func(tx *sql.Tx) error { return initEncryptionKey(tx, dbPath) },
		baselineSeedModels,
		baselineMigrateModels,
		baselineMigrateModelsV2,
		baselineMigrateModelsV3Ranks,
		baselineMigrateModelsV4,
		baselineMigrateModelsV5,
		baselineMigrateModelsV6,
		baselineMigrateModelsV7,
		baselineMigrateModelsV8,
		baselineMigrateModelsV9,
		baselineMigrateModelsV10,
		baselineMigrateModelsV11,
		baselineMigrateModelsV12,
		baselineMigrateModelsV13,
		baselineMigrateModelsV14,
		baselineMigrateModelsV15,
		baselineMigrateModelsV16Vision,
		baselineMigrateModelsV17IntelligenceTiers,
		baselineMigrateModelsV18OpenCodeZen,
		baselineMigrateModelsV19Gemma4,
		baselineMigrateModelsV20KiloFree,
		baselineMigrateModelsV21PruneDead,
		baselineMigrateModelsV22Tools,
		baselineMigrateModelsV23FreeTierAudit,
		baselineMigrateModelsV24ZenRefresh,
		baselineMigrateModelsV25ZenDeadPromos,
		applyModelPricing,
		baselineMigrateEmbeddingsV1,
		baselineMigrateMediaV1,
		baselineMigrateQuirksV1,
		baselineEnsureUnifiedKey,
		baselineMigrateProfilesInit,
	}
	for _, step := range steps {
		if err := step(tx); err != nil {
			return err
		}
	}
	return nil
}
