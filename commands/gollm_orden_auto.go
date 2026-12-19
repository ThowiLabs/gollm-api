package commands

import (
	"context"
	"flag"
	"fmt"

	"go.laravel.com/config"
	"go.laravel.com/console"

	"app/internal/freellmdb"
	"app/internal/llmapi"
)

// GollmOrdenAuto reescribe las prioridades de auto y de los
// perfiles de mejor a peor por la puntuación documentada
// (PROYECTO.md §44), igual que el botón de Orden auto. Solo
// toca priority: no borra, no habilita ni deshabilita.
type GollmOrdenAuto struct {
	db string
}

func (*GollmOrdenAuto) Name() string { return "gollm:orden-auto" }
func (*GollmOrdenAuto) Description() string {
	return "Reordena auto y perfiles de mejor a peor por calidad (solo prioridades)"
}

func (c *GollmOrdenAuto) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.db, "db", "", "SQLite database `path` (default: FREEAPI_DB_PATH, DATABASE_URL, or storage/freeapi.db)")
}

func (c *GollmOrdenAuto) Run(ctx context.Context, con *console.Console) error {
	cfg := config.From(ctx)
	databaseURL := ""
	if cfg != nil {
		databaseURL = cfg.Database.URL
	}
	path := freellmdb.ResolvePath(c.db, databaseURL)
	db, err := freellmdb.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	result, err := llmapi.ReorderAutoChains(ctx, db)
	if err != nil {
		return fmt.Errorf("gollm:orden-auto: %w", err)
	}
	con.Successf("Orden auto reescrito en %s: %d modelos, %d perfiles", path, result.Fallback, result.Profiles)
	for i, m := range result.Top {
		con.Linef("%2d. %s · %s", i+1, m.Platform, m.ModelID)
	}
	return nil
}
