package panel

import (
	"database/sql"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/llmapi"
	"app/internal/platformicons"
)

type modelRow struct {
	ID            int64
	Platform      string
	ModelID       string
	DisplayName   string
	Enabled       bool
	ContextWindow *int64
	RPM, RPD      *int64
	TPM, TPD      *int64
	Tools, Vision bool
	Favorite      bool
	Rating        llmapi.Rating
	Vigente       string
	IconURL       string
}

// Modelos es /modelos: catálogo con búsqueda, filtros, favorito,
// habilitar/deshabilitar y edición de límites/contexto/capacidades.
func Modelos(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	platform := strings.TrimSpace(r.URL.Query().Get("platform"))
	enabledFilter := r.URL.Query().Get("enabled")
	onlyFav := r.URL.Query().Get("favoritos") == "1"
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	const perPage = 25

	favorites, _ := llmapi.FavoriteSet(r, db.From(r))
	ratings, _ := llmapi.Ratings(r, db.From(r))
	lineup, lineupKnown := tokenHarborLineup(r)

	where := []string{"1=1"}
	var args []any
	if q != "" {
		where = append(where, "(display_name LIKE ? OR platform LIKE ? OR model_id LIKE ?)")
		like := "%" + q + "%"
		args = append(args, like, like, like)
	}
	if platform != "" {
		where = append(where, "platform = ?")
		args = append(args, platform)
	}
	if enabledFilter == "1" || enabledFilter == "0" {
		where = append(where, "enabled = ?")
		args = append(args, enabledFilter)
	}
	if onlyFav {
		if len(favorites) == 0 {
			where = append(where, "id = -1")
		} else {
			ids := make([]string, 0, len(favorites))
			for id := range favorites {
				ids = append(ids, strconv.FormatInt(id, 10))
			}
			where = append(where, "id IN ("+strings.Join(ids, ",")+")")
		}
	}
	whereSQL := strings.Join(where, " AND ")
	var total int64
	_ = db.From(r).QueryRowContext(r, "SELECT COUNT(*) FROM models WHERE "+whereSQL, args...).Scan(&total)
	rows, err := db.From(r).QueryContext(r, `
		SELECT id, platform, model_id, display_name, enabled, context_window, COALESCE(endpoint_scope, ''),
		       rpm_limit, rpd_limit, tpm_limit, tpd_limit, supports_tools, supports_vision
		FROM models WHERE `+whereSQL+`
		ORDER BY platform ASC, display_name ASC, id ASC LIMIT ? OFFSET ?`,
		append(args, perPage, (pageNum-1)*perPage)...)
	if err != nil {
		return web.Fail(err)
	}
	defer rows.Close()
	versions := platformicons.Versions(r, db.From(r))
	var models []modelRow
	for rows.Next() {
		var m modelRow
		var enabled, tools, vision int
		var ctxWin, rpm, rpd, tpm, tpd sql.NullInt64
		var endpointScope string
		if err := rows.Scan(&m.ID, &m.Platform, &m.ModelID, &m.DisplayName, &enabled, &ctxWin, &endpointScope,
			&rpm, &rpd, &tpm, &tpd, &tools, &vision); err != nil {
			return web.Fail(err)
		}
		m.Enabled, m.Tools, m.Vision = enabled == 1, tools == 1, vision == 1
		m.ContextWindow = nullPtr(ctxWin)
		m.RPM, m.RPD, m.TPM, m.TPD = nullPtr(rpm), nullPtr(rpd), nullPtr(tpm), nullPtr(tpd)
		m.IconURL = platformicons.IconURLFor(m.Platform, endpointScope, platformicons.HostOf(endpointScope), versions)
		m.Favorite = favorites[m.ID]
		m.Rating = ratings[m.ID]
		if m.Platform == "tokenharbor" {
			switch {
			case !lineupKnown:
				m.Vigente = "sin comprobar"
			case lineup[m.ModelID]:
				m.Vigente = "vigente"
			default:
				m.Vigente = "no vigente"
			}
		}
		models = append(models, m)
	}
	if err := rows.Err(); err != nil {
		return web.Fail(err)
	}
	return page(r, "models", "Modelos", modelosHTML(r, models, q, platform, enabledFilter, onlyFav, pageNum, perPage, total))
}

func nullPtr(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	return &v.Int64
}

func tokenHarborLineup(r *web.Request) (map[string]bool, bool) {
	ids, known, err := llmapi.TokenHarborCurrentFreeModels(r, db.From(r))
	if err != nil || !known {
		return nil, false
	}
	out := map[string]bool{}
	for _, id := range ids {
		out[id] = true
	}
	return out, true
}

func modelosHTML(r *web.Request, models []modelRow, q, platform, enabledFilter string, onlyFav bool, pageNum, perPage int, total int64) string {
	var b strings.Builder
	b.WriteString(heading("sparkles", "Modelos", "★ marca tus favoritos: en <code>auto</code> se prueban primero. Las estrellas salen de <code>requests</code> de los últimos 7 días (éxito y latencia)."))
	// Filtros.
	b.WriteString(`<form class="filters" method="get" action="/modelos">`)
	b.WriteString(`<label class="f">Buscar<input type="search" name="q" value="` + esc(q) + `" placeholder="nombre, plataforma o id"></label>`)
	b.WriteString(`<label class="f">Plataforma<select name="platform"><option value="">Todas</option>`)
	for _, name := range llmapi.PlatformNames() {
		sel := ""
		if name == platform {
			sel = " selected"
		}
		b.WriteString(`<option value="` + esc(name) + `"` + sel + `>` + esc(name) + `</option>`)
	}
	b.WriteString(`</select></label>`)
	b.WriteString(`<label class="f">Habilitado<select name="enabled"><option value="">Todos</option>`)
	for _, opt := range [][2]string{{"1", "Habilitados"}, {"0", "Deshabilitados"}} {
		sel := ""
		if opt[0] == enabledFilter {
			sel = " selected"
		}
		b.WriteString(`<option value="` + opt[0] + `"` + sel + `>` + opt[1] + `</option>`)
	}
	b.WriteString(`</select></label>`)
	b.WriteString(`<label class="check"><input type="checkbox" name="favoritos" value="1"` + checked(onlyFav) + `> Solo favoritos ★</label>`)
	b.WriteString(`<button type="submit" class="btn">Filtrar</button></form>`)

	b.WriteString(`<div class="card"><table><tr><th>Estrellas 7d</th><th>Modelo</th><th>ID del modelo</th><th class="n">Contexto</th><th class="n">RPM</th><th class="n">RPD</th><th>Herramientas</th><th>Visión</th><th>Acciones</th></tr>`)
	if len(models) == 0 {
		b.WriteString(`<tr><td colspan="9" class="muted">Ningún modelo pasa el filtro.</td></tr>`)
	}
	for _, m := range models {
		stars := "—"
		if m.Rating.Requests > 0 {
			stars = fmt.Sprintf("%s %.1f (%d)", llmapi.Stars(m.Rating), m.Rating.Score, m.Rating.Requests)
		}
		vigente := ""
		if m.Vigente != "" {
			vigente = `<br><span class="muted">` + esc(m.Vigente) + `</span>`
		}
		favClass, favLabel := "iconbtn", "Marcar favorito"
		if m.Favorite {
			favClass, favLabel = "iconbtn fav", "Quitar favorito"
		}
		enabledLabel := "Habilitar"
		if m.Enabled {
			enabledLabel = "Deshabilitar"
		}
		fmt.Fprintf(&b, `<tr><td>%s</td>
<td><span class="platform-cell"><img src="%s" alt="" width="20" height="20">%s</span>%s</td>
<td><code>%s</code></td><td class="n">%s</td><td class="n">%s</td><td class="n">%s</td>
<td>%s</td><td>%s</td>
<td>
<form class="inline" method="post" action="/modelos/%d/favorito">%s<button type="submit" class="%s" title="%s" aria-label="%s"><i data-lucide="star"></i></button></form>
<form class="inline" method="post" action="/modelos/%d/habilitado">%s<button type="submit" class="iconbtn">%s</button></form>
<details class="edit"><summary>Editar</summary>
<form method="post" action="/modelos/%d">%s
<div class="editgrid">
<label class="f">Ventana de contexto<input name="context_window" inputmode="numeric" value="%s" placeholder="Vacío = desconocida"></label>
<label class="f">RPM<input name="rpm_limit" inputmode="numeric" value="%s" placeholder="Vacío = sin límite"></label>
<label class="f">RPD<input name="rpd_limit" inputmode="numeric" value="%s" placeholder="Vacío = sin límite"></label>
<label class="f">TPM<input name="tpm_limit" inputmode="numeric" value="%s" placeholder="Vacío = sin límite"></label>
<label class="f">TPD<input name="tpd_limit" inputmode="numeric" value="%s" placeholder="Vacío = sin límite"></label>
<label class="check"><input type="checkbox" name="supports_tools" value="1"%s> Herramientas</label>
<label class="check"><input type="checkbox" name="supports_vision" value="1"%s> Visión</label>
<label class="check"><input type="checkbox" name="enabled" value="1"%s> Habilitado</label>
</div>
<button type="submit" class="btn small">Guardar</button>
</form></details>
</td></tr>`,
			stars, esc(m.IconURL), esc(m.DisplayName), vigente, esc(m.ModelID),
			intVal(m.ContextWindow), intVal(m.RPM), intVal(m.RPD),
			siNo(m.Tools), siNo(m.Vision),
			m.ID, csrfField(r), favClass, favLabel, favLabel,
			m.ID, csrfField(r), enabledLabel,
			m.ID, csrfField(r),
			intVal(m.ContextWindow), intVal(m.RPM), intVal(m.RPD), intVal(m.TPM), intVal(m.TPD),
			checked(m.Tools), checked(m.Vision), checked(m.Enabled))
	}
	b.WriteString(`</table>`)
	// Paginación con números acotada a 4 (pager.go), con los
	// filtros vigentes en cada enlace.
	b.WriteString(renderPager(pageNum, perPage, total, func(p int) string {
		fav := ""
		if onlyFav {
			fav = "&amp;favoritos=1"
		}
		return fmt.Sprintf("/modelos?q=%s&amp;platform=%s&amp;enabled=%s%s&amp;page=%d",
			url.QueryEscape(q), url.QueryEscape(platform), url.QueryEscape(enabledFilter), fav, p)
	}))
	b.WriteString(`</div>`)
	return b.String()
}

func siNo(b bool) string {
	if b {
		return "Sí"
	}
	return "No"
}

func ModeloFavorito(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	if _, err := llmapi.ToggleFavorite(r, db.From(r), parseID(r)); err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos"))
}

func ModeloHabilitado(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	_, err := db.From(r).ExecContext(r, "UPDATE models SET enabled = 1 - enabled WHERE id = ?", parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos"))
}

func ModeloGuardar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	fields := []string{"context_window", "rpm_limit", "rpd_limit", "tpm_limit", "tpd_limit"}
	values := make([]any, 0, len(fields)+4)
	for _, f := range fields {
		v, err := optInt(r.FormValue(f))
		if err != nil {
			return badRequest(r, "models", "Modelos", heading("sparkles", "Modelos", "")+noticeHTML(err.Error(), ""))
		}
		values = append(values, v)
	}
	values = append(values,
		boolInt(r.FormValue("supports_tools") == "1"),
		boolInt(r.FormValue("supports_vision") == "1"),
		boolInt(r.FormValue("enabled") == "1"),
		parseID(r))
	_, err := db.From(r).ExecContext(r, `
		UPDATE models SET context_window = ?, rpm_limit = ?, rpd_limit = ?,
			tpm_limit = ?, tpd_limit = ?, supports_tools = ?, supports_vision = ?, enabled = ?
		WHERE id = ?`, values...)
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos"))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func backTo(r *web.Request, fallback string) string {
	ref := r.Header.Get("Referer")
	if strings.HasPrefix(ref, "/") && !strings.HasPrefix(ref, "//") {
		return ref
	}
	// Referer absoluto del mismo origen: quedarse con la ruta.
	if i := strings.Index(ref, "://"); i >= 0 {
		rest := ref[i+3:]
		if j := strings.Index(rest, "/"); j >= 0 {
			return rest[j:]
		}
	}
	return fallback
}
