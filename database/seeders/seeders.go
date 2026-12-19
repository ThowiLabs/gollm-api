package seeders

import (
	"context"

	laravel "go.laravel.com"

	"app/database/factories"
	"app/models"
)

// All is kept for shape but is NOT registered in bootstrap: seeding a
// test account into the shared Level B database would create a login
// nobody asked for. Real accounts come from gollm:create-user.
var All = []laravel.Seeder{
	{Name: "database", Run: database, WithoutEvents: true},
}

func database(ctx context.Context) error {
	_, err := factories.User.Create(ctx, func(user *models.User) {
		user.Email = "test@example.com"
	})
	return err
}
