package commands

import (
	"context"
	"flag"
	"fmt"

	"go.laravel.com/config"
	"go.laravel.com/console"

	"app/internal/freellmdb"
	"app/internal/gollmauth"
)

// GollmCreateUser creates the admin login account from the CLI:
// username + password in, scrypt hash stored in the original users
// table (the username lives in its email column, normalized to
// lowercase, so the database stays interchangeable with the
// original). There is no public registration: this command, run on
// the server, is how the admin is made; then sign in at /login.
type GollmCreateUser struct {
	db       string
	username string
	password string
}

func (*GollmCreateUser) Name() string { return "gollm:create-admin" }
func (*GollmCreateUser) Description() string {
	return "Create the admin login user (username + password, scrypt hash)"
}

func (c *GollmCreateUser) Flags(flags *flag.FlagSet) {
	flags.StringVar(&c.db, "db", "", "SQLite database `path` (default: FREEAPI_DB_PATH, DATABASE_URL, or storage/freeapi.db)")
	flags.StringVar(&c.username, "username", "", "login `username`")
	flags.StringVar(&c.username, "email", "", "alias of --username")
	flags.StringVar(&c.password, "password", "", "login `password`")
}

func (c *GollmCreateUser) Run(ctx context.Context, con *console.Console) error {
	if c.username == "" || c.password == "" {
		return fmt.Errorf("gollm:create-admin needs --username and --password")
	}
	if len(c.password) < 8 {
		con.Warnf("password is shorter than 8 characters — fine for a local demo, change it before exposing this on a VPS")
	}
	cfg := config.From(ctx)
	databaseURL := ""
	if cfg != nil {
		databaseURL = cfg.Database.URL
	}
	path := freellmdb.ResolvePath(c.db, databaseURL)
	if _, err := ApplyLevelBMigrations(ctx, path); err != nil {
		return err
	}
	db, err := freellmdb.Open(path)
	if err != nil {
		return err
	}
	defer db.Close()
	user, err := gollmauth.CreateUser(ctx, db, c.username, c.password)
	if err != nil {
		return err
	}
	con.Successf("Created admin %d <%s> in %s — sign in at /login", user.ID, user.Email, path)
	return nil
}
