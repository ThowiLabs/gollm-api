package factories

import (
	"go.laravel.com/factory"

	"app/models"
)

// User builds a user in the original's shape. The password hash is a
// placeholder: factory users are for tests, and a real login hash is
// scrypt (gollmauth.HashPassword), never a faker password.
var User = factory.New(func(fake *factory.Faker) models.User {
	return models.User{
		Email:            fake.Unique().Email(),
		PasswordHash:     "scrypt$00000000000000000000000000000000$0000000000000000000000000000000000000000000000000000000000000000",
		HasLocalPassword: true,
	}
})
