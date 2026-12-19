package shell

import (
	"strings"
	"testing"
)

// TestSidebar: el shell único lleva las mismas entradas y orden
// en todas las páginas propias (§43).
func TestSidebar(t *testing.T) {
	s := Sidebar("datos", "tok123")
	wantOrder := []string{
		`href="/panel"`, `href="/playground"`, `href="/claves-api"`,
		`href="/modelos"`, `href="/perfiles"`, `href="/orden-auto"`,
		`href="/modelos-perfil"`, `href="/uso"`, `href="/datos"`,
		`href="/ajustes"`, `href="/cuenta"`,
	}
	pos := -1
	for _, want := range wantOrder {
		i := strings.Index(s, want)
		if i < 0 {
			t.Errorf("sidebar missing %q", want)
			continue
		}
		if i < pos {
			t.Errorf("sidebar entry %q out of order", want)
		}
		pos = i
	}
	for _, want := range []string{
		`action="/logout"`, `value="tok123"`, "Cerrar sesión",
		`<a href="/datos" class="active" aria-current="page">`,
		"GoLLM-API",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}
	if n := strings.Count(s, `class="active"`); n != 1 {
		t.Errorf("active entries = %d, want 1", n)
	}
	for _, banned := range []string{
		"/admin/", "Modelos media", "Búsqueda", "Decisiones", "Especialistas",
	} {
		if strings.Contains(s, banned) {
			t.Errorf("sidebar still contains %q", banned)
		}
	}
}

// TestMaterialStudioLiteral: tokens y componentes del kit del
// dueño tal cual (sidebar 252, topbar 72, activo
// secondary-container, claro/oscuro por data-theme), sin el
// lima anterior.
func TestMaterialStudioLiteral(t *testing.T) {
	for _, want := range []string{
		"--primary:#6750a4", "--primary-container:#eaddff",
		"--secondary-container:#e8def8", "--surface:#fdf7ff",
		"--side:252px", "--radius:18px",
		`[data-theme="dark"]`, "--primary:#d0bcff",
		".sidebar{position:fixed", "width:var(--side)",
		"background:var(--surface-container-low)",
		".nav a.active{background:var(--secondary-container)",
		".topbar{height:72px", "backdrop-filter:blur(16px)",
		".btn.filled{background:var(--primary)",
		".control{width:100%;height:48px",
		".dialog{width:min(440px,100%)", "border-radius:28px",
		".switch{position:relative;width:46px;height:26px",
		".progress{height:7px", ".chip{", ".badge.success{",
		".segmented{", ".pagination{", ".search-box{",
		".empty-state{", ".skeleton{",
	} {
		if !strings.Contains(Style, want) {
			t.Errorf("Style missing kit literal %q", want)
		}
	}
	for _, banned := range []string{"#a3e635", "#b6f04d", "prefers-color-scheme"} {
		if strings.Contains(Style, banned) {
			t.Errorf("Style still contains %q", banned)
		}
	}
	s := Sidebar("panel", "tok")
	for _, want := range []string{
		`<aside class="sidebar" id="sidebar">`,
		`<div class="brand"><div class="brand-mark">`,
		`<div class="nav-label">General</div>`,
		`<div class="nav-label">Proveedores</div>`,
		`<div class="nav-label">Enrutamiento</div>`,
		`<div class="nav-label">Sistema</div>`,
		`<div class="side-bottom">`, `class="version"`,
		`<div class="sidebar-scrim" id="sidebarScrim"`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("sidebar missing %q", want)
		}
	}
	top := Topbar("Panel")
	for _, want := range []string{
		`<header class="topbar">`, `id="menuToggle"`,
		`class="eyebrow">Panel de administración</div>`,
		`class="top-title">Panel</div>`,
		`id="themeToggle"`, `class="avatar">`,
	} {
		if !strings.Contains(top, want) {
			t.Errorf("topbar missing %q", want)
		}
	}
	if !strings.Contains(ThemeInit, "gollm-theme") || !strings.Contains(Script, "sidebar-hidden") {
		t.Errorf("theme/menu script missing")
	}
}
