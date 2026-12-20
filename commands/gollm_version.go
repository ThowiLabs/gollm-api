package commands

import (
	"context"
	"fmt"

	"go.laravel.com/console"

	"app/internal/version"
)

// GollmVersion prints the build version injected from the git
// tag at release time (see internal/version).
type GollmVersion struct{}

func (*GollmVersion) Name() string { return "gollm:version" }
func (*GollmVersion) Description() string {
	return "Muestra la versión del binario (tag de release o dev)"
}

func (*GollmVersion) Run(ctx context.Context, con *console.Console) error {
	fmt.Println("gollm-api " + version.String())
	return nil
}
