package panel

import (
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"go.laravel.com/db"
	"go.laravel.com/web"

	"app/internal/llmapi"
)

type profileRow struct {
	ID              int64
	Name, Emoji     string
	Color, Type     string
	IsFavorite      bool
	SortOrder       int64
	AutoInclude     bool
	Strategy        string
	IncludeKeywords string
	ExcludeKeywords string
	Models          int64
}

var reservedProfileNames = map[string]bool{
	"auto": true, "smart": true, "fast": true, "cheap": true, "budget": true,
	"intelligence": true, "speed": true, "active": true, "default": true,
}

func validateProfileName(r *web.Request, name string, exceptID int64) error {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 20 {
		return fmt.Errorf("el nombre del perfil va de 1 a 20 caracteres")
	}
	for _, c := range name {
		ok := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_'
		if !ok {
			return fmt.Errorf("solo letras, dígitos, guion y guion bajo en el nombre del perfil")
		}
	}
	if reservedProfileNames[strings.ToLower(name)] {
		return fmt.Errorf("ese nombre de perfil está reservado")
	}
	var dup int64
	err := db.From(r).QueryRowContext(r,
		"SELECT COUNT(*) FROM profiles WHERE LOWER(name) = LOWER(?) AND id != ?", name, exceptID).Scan(&dup)
	if err != nil {
		return err
	}
	if dup > 0 {
		return fmt.Errorf("ya existe un perfil con ese nombre")
	}
	return nil
}

func normalizeKeywords(v string) (any, error) {
	words := llmapi.ParseKeywords(v)
	if len(words) > 20 {
		return nil, fmt.Errorf("máximo 20 keywords por regla")
	}
	for _, w := range words {
		if len([]rune(w)) > 40 {
			return nil, fmt.Errorf("cada keyword puede tener hasta 40 caracteres")
		}
	}
	if len(words) == 0 {
		return nil, nil
	}
	return strings.Join(words, ", "), nil
}

func profileFormValues(r *web.Request) (name, emoji, color string, fav bool, sortOrder int64, autoInclude bool, strategy, include, exclude any, err error) {
	name = strings.TrimSpace(r.FormValue("name"))
	emoji = strings.TrimSpace(r.FormValue("emoji"))
	if len([]rune(emoji)) > 4 {
		err = fmt.Errorf("el emoji va hasta 4 caracteres")
		return
	}
	color = strings.TrimSpace(r.FormValue("color"))
	if color == "" {
		color = "#6366f1"
	}
	fav = r.FormValue("is_favorite") == "1"
	sortOrder, _ = strconv.ParseInt(strings.TrimSpace(r.FormValue("sort_order")), 10, 64)
	autoInclude = r.FormValue("auto_include_new_models") == "1"
	s := strings.ToLower(strings.TrimSpace(r.FormValue("routing_strategy")))
	if !llmapi.ValidRoutingStrategy(s) {
		err = fmt.Errorf("estrategia no válida: usa priority, balanced, smartest, fastest o reliable (o déjala vacía)")
		return
	}
	if s != "" {
		strategy = s
	}
	include, err = normalizeKeywords(r.FormValue("include_keywords"))
	if err != nil {
		return
	}
	exclude, err = normalizeKeywords(r.FormValue("exclude_keywords"))
	return
}

func Perfiles(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	return page(r, "profiles", "Perfiles", perfilesHTML(r, r.URL.Query().Get("error"), r.URL.Query().Get("ok")))
}

func perfilesHTML(r *web.Request, errText, okText string) string {
	rows, err := db.From(r).QueryContext(r, `
		SELECT p.id, p.name, COALESCE(p.emoji,''), COALESCE(p.color,''), p.type,
		       p.is_favorite, p.sort_order, p.auto_include_new_models,
		       COALESCE(p.routing_strategy,''), COALESCE(p.include_keywords,''),
		       COALESCE(p.exclude_keywords,''),
		       (SELECT COUNT(*) FROM profile_models pm WHERE pm.profile_id = p.id)
		FROM profiles p ORDER BY p.sort_order ASC, p.id ASC`)
	if err != nil {
		return heading("users", "Perfiles", "") + noticeHTML(err.Error(), "")
	}
	defer rows.Close()
	var profiles []profileRow
	for rows.Next() {
		var p profileRow
		var fav, auto int
		if err := rows.Scan(&p.ID, &p.Name, &p.Emoji, &p.Color, &p.Type, &fav,
			&p.SortOrder, &auto, &p.Strategy, &p.IncludeKeywords, &p.ExcludeKeywords, &p.Models); err != nil {
			return heading("users", "Perfiles", "") + noticeHTML(err.Error(), "")
		}
		p.IsFavorite, p.AutoInclude = fav == 1, auto == 1
		profiles = append(profiles, p)
	}

	var b strings.Builder
	b.WriteString(heading("users", "Perfiles", "Crea perfiles y úsalos como <code>auto:&lt;nombre&gt;</code>. La cadena de cada perfil se edita en Modelos de perfil; un perfil nuevo nace como copia del orden auto."))
	b.WriteString(noticeHTML(errText, okText))
	b.WriteString(`<div class="card"><h2>Crear perfil</h2>` + profileForm(r, "/perfiles", profileRow{}, "Crear") + `</div>`)
	b.WriteString(`<div class="card"><table><tr><th>Perfil</th><th>Modelo en la API</th><th>Tipo</th><th>Estrategia</th><th class="n">Modelos</th><th class="n">Orden</th><th>Acciones</th></tr>`)
	for _, p := range profiles {
		strategy := p.Strategy
		if strategy == "" {
			strategy = "priority"
		}
		fmt.Fprintf(&b, `<tr><td>%s %s</td><td><code>auto:%s</code></td><td>%s</td><td>%s</td><td class="n">%d</td><td class="n">%d</td>
<td><a class="iconbtn" href="/modelos-perfil?profile=%d">Modelos</a>
<details class="edit"><summary>Editar</summary>%s</details>`,
			esc(p.Emoji), esc(p.Name), esc(p.Name), esc(p.Type), esc(strategy), p.Models, p.SortOrder,
			p.ID, profileForm(r, fmt.Sprintf("/perfiles/%d", p.ID), p, "Guardar"))
		if p.Type != "default" && p.Type != "builtin" {
			fmt.Fprintf(&b, `<form class="inline" method="post" action="/perfiles/%d/borrar" onsubmit="return confirm('¿Borrar el perfil %s?')">%s<button type="submit" class="btn danger small">Borrar</button></form>`,
				p.ID, esc(p.Name), csrfField(r))
		}
		b.WriteString(`</td></tr>`)
	}
	b.WriteString(`</table></div>`)
	return b.String()
}

func profileForm(r *web.Request, action string, p profileRow, submit string) string {
	strategies := []string{"", "priority", "balanced", "smartest", "fastest", "reliable", "custom"}
	var opts strings.Builder
	for _, s := range strategies {
		label := s
		if label == "" {
			label = "(vacío = priority)"
		}
		sel := ""
		if s == p.Strategy {
			sel = " selected"
		}
		opts.WriteString(`<option value="` + s + `"` + sel + `>` + label + `</option>`)
	}
	return fmt.Sprintf(`<form method="post" action="%s">%s
<div class="editgrid">
<label class="f">Nombre<input name="name" required maxlength="20" value="%s" placeholder="letras, dígitos, - y _"></label>
<label class="f">Emoji<input name="emoji" maxlength="4" value="%s"></label>
<label class="f">Color<input name="color" value="%s" placeholder="#6366f1"></label>
<label class="f">Orden<input name="sort_order" inputmode="numeric" value="%d"></label>
<label class="f">Estrategia de enrutado<select name="routing_strategy">%s</select></label>
<label class="f">Palabras clave a incluir<input name="include_keywords" value="%s" placeholder="separadas por comas"></label>
<label class="f">Palabras clave a excluir<input name="exclude_keywords" value="%s" placeholder="separadas por comas"></label>
<label class="check"><input type="checkbox" name="is_favorite" value="1"%s> Favorito</label>
<label class="check"><input type="checkbox" name="auto_include_new_models" value="1"%s> Incluir modelos nuevos</label>
</div>
<p class="muted">Reservados: auto, smart, fast, cheap, budget, intelligence, speed, active, default. Estrategias: priority = orden manual; balanced/smartest/fastest/reliable = scoring sobre fiabilidad, velocidad e inteligencia medidas.</p>
<button type="submit" class="btn small">%s</button></form>`,
		action, csrfField(r), esc(p.Name), esc(p.Emoji), esc(p.Color), p.SortOrder,
		opts.String(), esc(p.IncludeKeywords), esc(p.ExcludeKeywords),
		checked(p.IsFavorite), checked(p.AutoInclude), submit)
}

func PerfilCrear(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	name, emoji, color, fav, sortOrder, autoInclude, strategy, include, exclude, err := profileFormValues(r)
	if err == nil {
		err = validateProfileName(r, name, 0)
	}
	if err != nil {
		return page(r, "profiles", "Perfiles", perfilesHTML(r, err.Error(), ""))
	}
	res, err := db.From(r).ExecContext(r, `
		INSERT INTO profiles (name, emoji, color, type, is_favorite, sort_order, auto_include_new_models, routing_strategy, include_keywords, exclude_keywords)
		VALUES (?, ?, ?, 'custom', ?, ?, ?, ?, ?, ?)`,
		name, emoji, color, boolInt(fav), sortOrder, boolInt(autoInclude), strategy, include, exclude)
	if err != nil {
		return web.Fail(err)
	}
	id, _ := res.LastInsertId()
	if _, err := db.From(r).ExecContext(r, `
		INSERT INTO profile_models (profile_id, model_db_id, priority, enabled, disabled_by_retirement)
		SELECT ?, model_db_id, priority, enabled, disabled_by_retirement
		FROM fallback_config ORDER BY priority ASC`, id); err != nil {
		return web.Fail(err)
	}
	return redirect("/perfiles?ok=Perfil+creado")
}

func PerfilGuardar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id := parseID(r)
	name, emoji, color, fav, sortOrder, autoInclude, strategy, include, exclude, err := profileFormValues(r)
	if err != nil {
		return page(r, "profiles", "Perfiles", perfilesHTML(r, err.Error(), ""))
	}
	var currentType, currentName string
	if err := db.From(r).QueryRowContext(r, "SELECT type, name FROM profiles WHERE id = ?", id).
		Scan(&currentType, &currentName); err != nil {
		return web.Fail(err)
	}
	if (currentType == "default" || currentType == "builtin") && name != currentName {
		return page(r, "profiles", "Perfiles", perfilesHTML(r, "el perfil por defecto no se puede renombrar", ""))
	}
	if err := validateProfileName(r, name, id); err != nil {
		// El nombre actual del perfil por defecto es válido aunque
		// esté en la lista de reservados.
		if name != currentName {
			return page(r, "profiles", "Perfiles", perfilesHTML(r, err.Error(), ""))
		}
	}
	_, err = db.From(r).ExecContext(r, `
		UPDATE profiles SET name = ?, emoji = ?, color = ?, is_favorite = ?,
			sort_order = ?, auto_include_new_models = ?, routing_strategy = ?,
			include_keywords = ?, exclude_keywords = ?
		WHERE id = ?`,
		name, emoji, color, boolInt(fav), sortOrder, boolInt(autoInclude), strategy, include, exclude, id)
	if err != nil {
		return web.Fail(err)
	}
	return redirect("/perfiles?ok=Perfil+guardado")
}

func PerfilBorrar(r *web.Request) *web.Response {
	if currentUser(r) == nil {
		return web.Redirect("/login")
	}
	id := parseID(r)
	var typ string
	if err := db.From(r).QueryRowContext(r, "SELECT type FROM profiles WHERE id = ?", id).Scan(&typ); err != nil {
		return web.Fail(err)
	}
	if typ == "default" || typ == "builtin" {
		return page(r, "profiles", "Perfiles", perfilesHTML(r, "el perfil por defecto no se puede borrar", ""))
	}
	if _, err := db.From(r).ExecContext(r, "DELETE FROM profile_models WHERE profile_id = ?", id); err != nil {
		return web.Fail(err)
	}
	if _, err := db.From(r).ExecContext(r, "DELETE FROM profiles WHERE id = ?", id); err != nil {
		return web.Fail(err)
	}
	return redirect("/perfiles?ok=Perfil+borrado")
}

var _ = sql.ErrNoRows
