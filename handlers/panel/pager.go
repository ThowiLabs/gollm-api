package panel

import (
	"fmt"
	"strings"
)

// pageWindow devuelve como máximo 4 números de página alrededor
// de la actual (preferencia del dueño: paginación acotada, sin
// una fila larga de números).
func pageWindow(current, pages int) []int {
	if pages < 1 {
		return nil
	}
	if current < 1 {
		current = 1
	}
	if current > pages {
		current = pages
	}
	start := current - 1
	if start > pages-3 {
		start = pages - 3
	}
	if start < 1 {
		start = 1
	}
	end := start + 3
	if end > pages {
		end = pages
	}
	out := make([]int, 0, end-start+1)
	for p := start; p <= end; p++ {
		out = append(out, p)
	}
	return out
}

// renderPager pinta Anterior/Siguiente y la ventana acotada de
// números. href construye la URL de cada página conservando los
// filtros de la vista.
func renderPager(current, perPage int, total int64, href func(int) string) string {
	pages := int((total + int64(perPage) - 1) / int64(perPage))
	if pages <= 1 {
		return ""
	}
	if current < 1 {
		current = 1
	}
	if current > pages {
		current = pages
	}
	window := pageWindow(current, pages)
	var b strings.Builder
	b.WriteString(`<nav class="pager" aria-label="Páginas">`)
	if current > 1 {
		fmt.Fprintf(&b, `<a href="%s">Anterior</a>`, href(current-1))
	}
	if len(window) > 0 && window[0] > 1 {
		b.WriteString(`<span class="muted">…</span>`)
	}
	for _, p := range window {
		cls := ""
		if p == current {
			cls = ` class="on" aria-current="page"`
		}
		fmt.Fprintf(&b, `<a%s href="%s">%d</a>`, cls, href(p), p)
	}
	if len(window) > 0 && window[len(window)-1] < pages {
		b.WriteString(`<span class="muted">…</span>`)
	}
	if current < pages {
		fmt.Fprintf(&b, `<a href="%s">Siguiente</a>`, href(current+1))
	}
	b.WriteString(`</nav>`)
	return b.String()
}
