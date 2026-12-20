package bootstrap

import (
	"testing"

	"go.laravel.com/config"
)

func TestTrustAllHostsWithoutAppURL(t *testing.T) {
	// Sin APP_URL (Docker/IP/LAN): cualquier Host pasa.
	if !trustAllHosts(&config.Config{}) {
		t.Fatal("sin APP_URL debió confiar en cualquier host")
	}
	cfg := &config.Config{}
	cfg.App.URL = "  "
	if !trustAllHosts(cfg) {
		t.Fatal("APP_URL en blanco debió confiar en cualquier host")
	}
	// Con APP_URL definida manda TrustHosts del framework.
	cfg.App.URL = "https://gollm.example.com"
	if trustAllHosts(cfg) {
		t.Fatal("con APP_URL no debió abrir TrustHosts")
	}
	if trustAllHosts(nil) {
		t.Fatal("cfg nil no debió abrir TrustHosts")
	}
}
