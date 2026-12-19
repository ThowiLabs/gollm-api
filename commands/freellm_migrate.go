package commands

import (
	"context"
	"flag"
	"fmt"

	"go.laravel.com/config"
	"go.laravel.com/console"

	"app/internal/freellmdb"
)

// FreellmMigrate applies the ported original FreeLLMAPI migrations
// (Level B compatibility) with the original runner semantics. It is
// deliberately separate from Laravel's own `migrate`: both track state
// in a table named "migrations" with incompatible schemas.
type FreellmMigrate struct {
	db     string
	status bool
	limit  int
}

func (*FreellmMigrate) Name() string { return "freellm:migrate" }
func (*FreellmMigrate) Description() string {
	return "Apply the original FreeLLMAPI database migrations (Level B)"
}

func (c *FreellmMigrate) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.db, "db", "", "SQLite database `path` (default: FREEAPI_DB_PATH, DATABASE_URL, or storage/freeapi.db)")
	flags.BoolVar(&c.status, "status", false, "List migrations and their status without applying")
	flags.IntVar(&c.limit, "limit", 0, "Apply at most `n` pending migrations (0 = all)")
}

func (c *FreellmMigrate) Run(ctx context.Context, con *console.Console) error {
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

	if c.status {
		statuses, err := freellmdb.Statuses(db)
		if err != nil {
			return err
		}
		applied := 0
		for _, s := range statuses {
			state := "pending"
			if s.Applied {
				state = "applied " + s.AppliedAt
				applied++
			}
			con.Linef("%s  %s", state, s.Filename)
		}
		con.Linef("%d/%d applied on %s", applied, len(statuses), path)
		return nil
	}

	applied, err := freellmdb.Run(ctx, db, path, c.limit)
	for _, filename := range applied {
		con.Linef("Migrated %s", filename)
	}
	if err != nil {
		return err
	}
	if len(applied) == 0 {
		con.Line(fmt.Sprintf("Nothing to migrate on %s", path))
	} else {
		con.Successf("%d migrations ran on %s", len(applied), path)
	}
	return nil
}
