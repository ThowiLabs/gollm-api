package panel

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/llmapi"
)

type chainRow struct {
	ID        int64
	Priority  int64
	Enabled   bool
	ModelDBID int64
	Platform  string
	ModelID   string
	Name      string
}

// moveChain swaps priority with the neighbour in the same chain
// (fallback_config when profileID=0, else profile_models).
func moveChain(r *web.Request, table string, profileID, id int64, dir int) error {
	var priority int64
	q := "SELECT priority FROM " + table + " WHERE id = ?"
	args := []any{id}
	if profileID > 0 {
		q = "SELECT priority FROM " + table + " WHERE id = ? AND profile_id = ?"
		args = append(args, profileID)
	}
	if err := db.From(r).QueryRowContext(r, q, args...).Scan(&priority); err != nil {
		return err
	}
	cmp, order := "<", "DESC"
	if dir > 0 {
		cmp, order = ">", "ASC"
	}
	nq := "SELECT id, priority FROM " + table + " WHERE priority " + cmp + " ?"
	nargs := []any{priority}
	if profileID > 0 {
		nq += " AND profile_id = ?"
		nargs = append(nargs, profileID)
	}
	nq += " ORDER BY priority " + order + ", id " + order + " LIMIT 1"
	var neighborID, neighborPriority int64
	if err := db.From(r).QueryRowContext(r, nq, nargs...).Scan(&neighborID, &neighborPriority); err != nil {
		return nil // ya está en el extremo
	}
	if _, err := db.From(r).ExecContext(r, "UPDATE "+table+" SET priority = ? WHERE id = ?", neighborPriority, id); err != nil {
		return err
	}
	_, err := db.From(r).ExecContext(r, "UPDATE "+table+" SET priority = ? WHERE id = ?", priority, neighborID)
	return err
}

func chainRows(r *web.Request, table string, profileID int64, pageNum, perPage int) ([]chainRow, int64, error) {
	where := ""
	var args []any
	if profileID > 0 {
		where = "WHERE c.profile_id = ?"
		args = append(args, profileID)
	}
	var total int64
	_ = db.From(r).QueryRowContext(r, "SELECT COUNT(*) FROM "+table+" c "+where, args...).Scan(&total)
	rows, err := db.From(r).QueryContext(r, `
		SELECT c.id, c.priority, c.enabled, c.model_db_id, m.platform, m.model_id, m.display_name
		FROM `+table+` c JOIN models m ON m.id = c.model_db_id `+where+`
		ORDER BY c.priority ASC, c.id ASC LIMIT ? OFFSET ?`,
		append(args, perPage, (pageNum-1)*perPage)...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var out []chainRow
	for rows.Next() {
		var c chainRow
		var enabled int
		if err := rows.Scan(&c.ID, &c.Priority, &enabled, &c.ModelDBID, &c.Platform, &c.ModelID, &c.Name); err != nil {
			return nil, 0, err
		}
		c.Enabled = enabled == 1
		out = append(out, c)
	}
	return out, total, rows.Err()
}

func chainTableHTML(r *web.Request, rows []chainRow, basePath string, extra string) string {
	var b strings.Builder
	b.WriteString(`<div class="card"><table><tr><th class="n">Prioridad</th><th>Modelo</th><th>Habilitado</th><th>Acciones</th></tr>`)
	if len(rows) == 0 {
		b.WriteString(`<tr><td colspan="4" class="muted">Cadena vacía.</td></tr>`)
	}
	for _, c := range rows {
		toggle := "Habilitar"
		if c.Enabled {
			toggle = "Deshabilitar"
		}
		fmt.Fprintf(&b, `<tr><td class="n">%d</td>
<td><span class="platform-cell"><img src="/assets/platforms/%s" alt="" width="20" height="20">%s · %s</span><br><code>%s</code></td>
<td>%s</td>
<td>
<form class="inline" method="post" action="%s/%d/subir%s">%s<button type="submit" class="iconbtn" title="Subir" aria-label="Subir"><i data-lucide="arrow-up"></i></button></form>
<form class="inline" method="post" action="%s/%d/bajar%s">%s<button type="submit" class="iconbtn" title="Bajar" aria-label="Bajar"><i data-lucide="arrow-down"></i></button></form>
<form class="inline" method="post" action="%s/%d/habilitado%s">%s<button type="submit" class="iconbtn">%s</button></form>
<details class="edit"><summary>Editar prioridad</summary>
<form method="post" action="%s/%d%s">%s<label class="f">Prioridad<input name="priority" inputmode="numeric" value="%d"></label>
<label class="check"><input type="checkbox" name="enabled" value="1"%s> Habilitado</label>
<button type="submit" class="btn small">Guardar</button></form></details>
%s
</td></tr>`,
			c.Priority, esc(c.Platform), esc(c.Name), esc(c.Platform), esc(c.ModelID), siNo(c.Enabled),
			basePath, c.ID, extra, csrfField(r),
			basePath, c.ID, extra, csrfField(r),
			basePath, c.ID, extra, csrfField(r), toggle,
			basePath, c.ID, extra, csrfField(r), c.Priority, checked(c.Enabled),
			deleteChainHTML(r, basePath, c, extra))
	}
	b.WriteString(`</table></div>`)
	return b.String()
}

func deleteChainHTML(r *web.Request, basePath string, c chainRow, extra string) string {
	if basePath != "/modelos-perfil" {
		return ""
	}
	return fmt.Sprintf(`<form class="inline" method="post" action="%s/%d/borrar%s" onsubmit="return confirm('¿Quitar este modelo del perfil?')">%s<button type="submit" class="btn danger small">Quitar</button></form>`,
		basePath, c.ID, extra, csrfField(r))
}

func pagerHTML(basePath, extra string, pageNum, perPage int, total int64) string {
	pages := int((total + int64(perPage) - 1) / int64(perPage))
	if pages <= 1 {
		return ""
	}
	sep := "?"
	if strings.Contains(extra, "?") {
		sep = "&amp;"
	}
	var b strings.Builder
	b.WriteString(`<nav class="pager" aria-label="Páginas">`)
	for p := 1; p <= pages; p++ {
		if p > 2 && p < pages-1 && (p < pageNum-1 || p > pageNum+1) {
			if p == 3 || p == pages-2 {
				b.WriteString(`<span class="muted">…</span>`)
			}
			continue
		}
		cls := ""
		if p == pageNum {
			cls = ` class="on"`
		}
		fmt.Fprintf(&b, `<a%s href="%s%s%spage=%d">%d</a>`, cls, basePath, extra, sep, p, p)
	}
	b.WriteString(`</nav>`)
	return b.String()
}

// OrdenAuto es /orden-auto: fallback_config editable.
func OrdenAuto(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	rows, total, err := chainRows(r, "fallback_config", 0, pageNum, 25)
	if err != nil {
		return web.Fail(err)
	}
	body := heading("route", "Orden auto", "El orden que recorre <code>auto</code>, de mejor a peor: esta prioridad guardada manda (tus favoritos ★ van primero y las rutas de pago o no-chat al final). Subir/Bajar, el toggle y la edición de prioridad se aplican al instante.") +
		noticeHTML(r.URL.Query().Get("error"), r.URL.Query().Get("ok")) +
		`<div class="card"><form method="post" action="/orden-auto/reordenar">` + csrfField(r) +
		`<button type="submit" class="btn">Reordenar por calidad</button> ` +
		`<span class="muted">Reescribe las prioridades de esta cadena y de los perfiles de mejor a peor: favoritos ★, calidad/intelligence_rank (estimada por nombre en importados custom), medición 7 días, límites free, contexto y velocidad. No borra ni habilita/deshabilita modelos; después puedes ajustar a mano.</span></form></div>` +
		chainTableHTML(r, rows, "/orden-auto", "") + pagerHTML("/orden-auto", "", pageNum, 25, total)
	return page(r, "fallback", "Orden auto", body)
}

func OrdenAutoMover(dir int) func(*web.Request) *web.Response {
	return func(r *web.Request) *web.Response {
		if currentUser(r) == nil {
			return web.Redirect("/login")
		}
		if err := moveChain(r, "fallback_config", 0, parseID(r), dir); err != nil {
			return web.Fail(err)
		}
		return redirect(backTo(r, "/orden-auto"))
	}
}

func OrdenAutoHabilitado(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	_, err := db.From(r).ExecContext(r, "UPDATE fallback_config SET enabled = 1 - enabled WHERE id = ?", parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/orden-auto"))
}

func OrdenAutoGuardar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	priority, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("priority")), 10, 64)
	if err != nil {
		return badRequest(r, "fallback", "Orden auto", heading("route", "Orden auto", "")+noticeHTML("prioridad no válida", ""))
	}
	_, err = db.From(r).ExecContext(r, "UPDATE fallback_config SET priority = ?, enabled = ? WHERE id = ?",
		priority, boolInt(r.FormValue("enabled") == "1"), parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/orden-auto"))
}

// OrdenAutoReordenar reescribe fallback_config y profile_models
// de mejor a peor por la puntuación documentada (§44).
func OrdenAutoReordenar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	result, err := llmapi.ReorderAutoChains(r, db.From(r))
	if err != nil {
		return redirect("/orden-auto?error=" + url.QueryEscape(err.Error()))
	}
	msg := fmt.Sprintf("Orden reescrito por calidad: %d modelos en auto y %d perfiles.", result.Fallback, result.Profiles)
	return redirect("/orden-auto?ok=" + url.QueryEscape(msg))
}

// ModelosPerfil es /modelos-perfil?profile=<id>: la cadena de un
// perfil, con alta de modelo.
func ModelosPerfil(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	profileID, _ := strconv.ParseInt(r.URL.Query().Get("profile"), 10, 64)
	// Lista de perfiles para el selector.
	prows, err := db.From(r).QueryContext(r, "SELECT id, name FROM profiles ORDER BY sort_order ASC, id ASC")
	if err != nil {
		return web.Fail(err)
	}
	type prof struct {
		id   int64
		name string
	}
	var profiles []prof
	for prows.Next() {
		var p prof
		if err := prows.Scan(&p.id, &p.name); err == nil {
			profiles = append(profiles, p)
		}
	}
	prows.Close()
	if profileID == 0 && len(profiles) > 0 {
		profileID = profiles[0].id
	}
	pageNum, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pageNum < 1 {
		pageNum = 1
	}
	rows, total, err := chainRows(r, "profile_models", profileID, pageNum, 25)
	if err != nil {
		return web.Fail(err)
	}
	var b strings.Builder
	b.WriteString(heading("list-ordered", "Modelos de perfil", "La cadena de cada perfil en orden de prioridad. Sube/baja con las acciones de fila; <code>auto:&lt;perfil&gt;</code> la recorre tal cual."))
	b.WriteString(noticeHTML(r.URL.Query().Get("error"), r.URL.Query().Get("ok")))
	b.WriteString(`<form class="filters" method="get" action="/modelos-perfil"><label class="f">Perfil<select name="profile">`)
	for _, p := range profiles {
		sel := ""
		if p.id == profileID {
			sel = " selected"
		}
		fmt.Fprintf(&b, `<option value="%d"%s>%s</option>`, p.id, sel, esc(p.name))
	}
	b.WriteString(`</select></label><button type="submit" class="btn">Ver</button></form>`)
	extra := fmt.Sprintf("?profile=%d", profileID)
	b.WriteString(chainTableHTML(r, rows, "/modelos-perfil", extra))
	b.WriteString(pagerHTML("/modelos-perfil", extra, pageNum, 25, total))
	// Alta: selector buscable de modelos (input con datalist).
	b.WriteString(`<div class="card"><h2>Añadir modelo al perfil</h2>
<form method="post" action="/modelos-perfil">` + csrfField(r) + `
<input type="hidden" name="profile_id" value="` + strconv.FormatInt(profileID, 10) + `">
<div class="editgrid">
<label class="f">Modelo (escribe para buscar)<input name="model" list="modelosLista" required placeholder="nombre o id del modelo"></label>
<label class="f">Prioridad<input name="priority" inputmode="numeric" placeholder="Vacío = al final"></label>
<label class="check"><input type="checkbox" name="enabled" value="1" checked> Habilitado</label>
</div><datalist id="modelosLista">`)
	mrows, err := db.From(r).QueryContext(r, "SELECT id, display_name, platform, model_id FROM models WHERE enabled = 1 ORDER BY platform ASC, display_name ASC")
	if err == nil {
		for mrows.Next() {
			var id int64
			var name, platform, modelID string
			if err := mrows.Scan(&id, &name, &platform, &modelID); err == nil {
				fmt.Fprintf(&b, `<option value="%d">%s · %s · %s</option>`, id, esc(name), esc(platform), esc(modelID))
			}
		}
		mrows.Close()
	}
	b.WriteString(`</datalist><button type="submit" class="btn small">Añadir</button></form></div>`)
	return page(r, "profile-models", "Modelos de perfil", b.String())
}

func profileIDFrom(r *web.Request) int64 {
	id, _ := strconv.ParseInt(r.URL.Query().Get("profile"), 10, 64)
	if id == 0 {
		id, _ = strconv.ParseInt(r.FormValue("profile_id"), 10, 64)
	}
	return id
}

func ModelosPerfilMover(dir int) func(*web.Request) *web.Response {
	return func(r *web.Request) *web.Response {
		if currentUser(r) == nil {
			return web.Redirect("/login")
		}
		if err := moveChain(r, "profile_models", profileIDFrom(r), parseID(r), dir); err != nil {
			return web.Fail(err)
		}
		return redirect(backTo(r, "/modelos-perfil"))
	}
}

func ModelosPerfilHabilitado(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	_, err := db.From(r).ExecContext(r, "UPDATE profile_models SET enabled = 1 - enabled WHERE id = ?", parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos-perfil"))
}

func ModelosPerfilGuardar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	priority, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("priority")), 10, 64)
	if err != nil {
		return badRequest(r, "profile-models", "Modelos de perfil", heading("list-ordered", "Modelos de perfil", "")+noticeHTML("prioridad no válida", ""))
	}
	_, err = db.From(r).ExecContext(r, "UPDATE profile_models SET priority = ?, enabled = ? WHERE id = ?",
		priority, boolInt(r.FormValue("enabled") == "1"), parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos-perfil"))
}

func ModelosPerfilBorrar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	_, err := db.From(r).ExecContext(r, "DELETE FROM profile_models WHERE id = ?", parseID(r))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(backTo(r, "/modelos-perfil"))
}

func ModelosPerfilCrear(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	profileID := profileIDFrom(r)
	modelDBID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("model")), 10, 64)
	if err != nil || profileID == 0 {
		return redirect(fmt.Sprintf("/modelos-perfil?profile=%d&error=Elige+un+modelo+de+la+lista", profileID))
	}
	priorityText := strings.TrimSpace(r.FormValue("priority"))
	var priority any
	if priorityText == "" {
		var maxP int64
		_ = db.From(r).QueryRowContext(r,
			"SELECT COALESCE(MAX(priority),0) FROM profile_models WHERE profile_id = ?", profileID).Scan(&maxP)
		priority = maxP + 1
	} else {
		p, err := strconv.ParseInt(priorityText, 10, 64)
		if err != nil {
			return redirect(fmt.Sprintf("/modelos-perfil?profile=%d&error=Prioridad+no+válida", profileID))
		}
		priority = p
	}
	_, err = db.From(r).ExecContext(r, `
		INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
		VALUES (?, ?, ?, ?, 0)`,
		profileID, modelDBID, priority, boolInt(r.FormValue("enabled") == "1"))
	if err != nil {
		return web.Fail(err)
	}
	return redirect(fmt.Sprintf("/modelos-perfil?profile=%d&ok=Modelo+añadido", profileID))
}
