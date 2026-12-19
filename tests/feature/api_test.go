package feature_test

import (
	"testing"

	laravel "go.laravel.com"

	"app/tests"
)

func TestTheAPIReportsLaravelsVersion(t *testing.T) {
	client := tests.New(t)

	// /api/version is the Ollama emulation surface; the skeleton
	// Laravel version route lives at /api/laravel-version.
	client.GetJSON("/api/laravel-version").AssertOK().AssertJSON(map[string]string{"laravel": laravel.Version})
}
