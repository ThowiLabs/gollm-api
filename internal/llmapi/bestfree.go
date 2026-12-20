package llmapi

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Orden auto de mejor a peor (PROYECTO.md §42 y §44).
//
// Hay dos piezas y no hay que confundirlas:
//
//  1. La puntuación (OrderBestFreeFirst) estima qué modelo es
//     mejor y sirve para (re)escribir las prioridades guardadas
//     de fallback_config y profile_models
//     (ReorderAutoChains, botón en Orden auto y comando
//     gollm:orden-auto).
//  2. El recorrido en vivo del auto pelado (OrderAutoChain)
//     respeta esa prioridad guardada — la que se ve y se edita
//     en Orden auto — con solo tres ajustes: favoritos ★ del
//     dueño primero, rutas probablemente de pago y modelos que
//     no son de chat al final, y la penalización viva por fallos
//     recientes demota posiciones (como la estrategia priority
//     de los perfiles). Antes el recorrido re-puntuaba en cada
//     petición y la página Orden auto no reflejaba el orden
//     real ni editarla cambiaba nada salvo desempates.
//
// Puntuación, en orden:
//  1. Favoritos del dueño (★) primero: es su elección explícita.
//  2. Modelos que no son de chat (embeddings, rerank, TTS,
//     audio) al final del todo: importarlos no debe meterlos en
//     la cadena de chat por delante de un modelo de texto.
//  3. Rutas probablemente de pago antes que eso pero tras las
//     free: TokenHarbor/OpenRouter/Numes/Naga/CommandCode sin
//     sufijo :free cobran, y Ollama Cloud cobra siempre (pay
//     per token o plan con créditos, ollama.com/pricing
//     2026-12-20; lo gratis de Ollama es correrlo local, que
//     entra como custom); el resto del catálogo es free-tier
//     del original.
//  4. Puntuación 0..1: ranking global editable
//     (ranking-modelos.txt, una nota por nombre de modelo
//     heredada por cada provider; sin línea, calidad del
//     catálogo: tier +
//     intelligence_rank; para importados custom sin rank útil
//     se estima por familia/versión del nombre, ver
//     estimatedQuality) 50 %, rendimiento medido 7 días
//     (fiabilidad y velocidad; sin datos, prior neutro) 20 %,
//     holgura de límites free (rpd/rpm/tpm, escala log; sin
//     límite conocido, 0,7) 15 %, ventana de contexto 10 % y
//     speed_rank del catálogo 5 %. La penalización viva por
//     fallos recientes resta hasta 0,6.
//
// No toca la estrategia de los perfiles (su orden/preset
// manda; solo se reescriben sus prioridades cuando el dueño
// reordena), ni sticky, presupuesto o selección de key (§40):
// regenerar es la única excepción al sticky (ver
// WithFreshRoute) porque es una re-tirada explícita.

// LikelyPaidRoute reports whether a catalog row probably charges
// instead of riding a free tier.
func LikelyPaidRoute(m Model) bool {
	id := strings.ToLower(m.ModelID)
	switch m.Platform {
	case "ollama":
		// Ollama Cloud ya no tiene API free: pay as you go por
		// token o plan con créditos. Nunca va delante de lo free.
		return true
	case "tokenharbor", "openrouter", "numes", "naga", "commandcode":
		return !strings.HasSuffix(id, ":free")
	case "xkiro":
		// XKiro marca free con :free y también con -free, y
		// hay free sin sufijo con precio 0 y acceso (§55).
		if strings.HasSuffix(id, ":free") || strings.HasSuffix(id, "-free") {
			return false
		}
		for _, m := range XKiroFreeSinSufijo {
			if strings.EqualFold(m.ModelID, id) {
				return false
			}
		}
		return true
	}
	return false
}

var nonChatMarkers = []string{
	"embed", "rerank", "tts", "whisper", "fish-audio",
	"particle-ai", "-audio", "audio-", "speech", "voice",
	"music", "image", "flux", "sdxl", "stable-diffusion",
}

// LikelyNonChatRoute reports whether a model id names a
// non-chat modality (embeddings, rerank, TTS/audio, image).
// Custom imports bring these in with the chat models; auto
// chat must not spend its first attempts on them.
func LikelyNonChatRoute(m Model) bool {
	id := strings.ToLower(m.ModelID)
	for _, marker := range nonChatMarkers {
		if strings.Contains(id, marker) {
			return true
		}
	}
	return false
}

// qualityComposite is intelligenceComposite with an estimate
// for rows the catalog never ranked: custom imports arrive
// with size_label 'Custom' (tier 0) and intelligence_rank 50,
// which put a Qwen Max behind every Small catalog model.
// When the tier is known, the catalog rank rules as before.
func qualityComposite(m Model) float64 {
	// Ranking global editable (ranking-modelos.txt): una nota
	// por nombre de modelo, heredada por todos los providers.
	// Manda sobre tier/intelligence_rank del catálogo.
	if score, ok := GlobalRankingScore(m); ok {
		return 500 + 35*score
	}
	if _, known := map[string]bool{
		"Frontier": true, "Large": true, "Medium": true, "Small": true,
	}[m.SizeLabel]; known {
		return intelligenceComposite(m.SizeLabel, m.IntelligenceRank)
	}
	estimated := estimatedQuality(strings.ToLower(m.ModelID))
	if m.IntelligenceRank >= 1 && m.IntelligenceRank < 50 {
		// Sin tier pero con rank de catálogo (TokenHarbor):
		// el rank manda sobre el estimado por nombre, sobre
		// el tier estimado. ir=50 es el placeholder de los
		// importados custom y no dice nada.
		// Tier estimado redondeado a medios tiers (el
		// compuesto lleva rank y bonus de versión dentro).
		tier := math.Round(estimated/500) / 2
		if tier < 1 {
			tier = 2
		}
		if tier > 4 {
			tier = 4
		}
		return tier*1000 - math.Sqrt(float64(m.IntelligenceRank))*31
	}
	return estimated
}

// qualityScore maps a composite to 0..1 on a fixed scale
// (Small ~0,15, Medium ~0,45, Large/Flash ~0,7, Frontier
// ~1). Min-max across the chain compressed real tier gaps
// whenever a non-chat row (-2000) stretched the range.
func qualityScore(composite float64) float64 {
	return math.Max(0, math.Min(1, (composite-500)/3500))
}

var (
	versionRe = regexp.MustCompile(`(\d+)\.(\d+)`)
	paramsRe  = regexp.MustCompile(`(\d+(?:\.\d+)?)b(?:-|_|/|$)`)
)

// estimatedQuality guesses a tier*1000-rank composite from a
// model id: family version first (qwen3.8 > qwen3.5, glm-5.3 >
// glm-4.7), then the size/line modifiers the providers use
// (max/ultra/pro arriba; flash/plus en medio; lite/mini/nano
// y parámetros pequeños abajo). Es una estimación declarada
// para importados sin rank, no un benchmark: el dueño la
// corrige subiendo/bajando en Orden auto, y ese orden manual
// es el que recorre auto.
func estimatedQuality(id string) float64 {
	if LikelyNonChatRoute(Model{ModelID: id}) {
		return -2000
	}
	tier := 2.0 // Medium por defecto: ni premio ni castigo
	rank := 25.0
	// Tokens, no substrings: "minimax" no es la línea Max y
	// "flash-lite" sí es Lite.
	tokens := map[string]bool{}
	for _, tok := range strings.FieldsFunc(id, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < '0' || r > '9')
	}) {
		tokens[tok] = true
	}
	has := func(words ...string) bool {
		for _, w := range words {
			if tokens[w] {
				return true
			}
		}
		return false
	}
	switch {
	case has("max", "ultra", "opus", "pro", "savant", "intellect"):
		tier, rank = 4, 7
	case has("lite", "mini", "nano", "small"):
		// flash-lite / nano-omni: manda el modificador pequeño.
		tier, rank = 1.5, 26
	case has("plus", "large", "super", "coder", "omni", "ember",
		"glyph", "iceman", "beam", "flint", "toolcall"):
		tier, rank = 3, 14
	case has("flash"):
		tier, rank = 3, 17
	case has("lightning", "fast"):
		tier, rank = 1.5, 26
	}
	// Familias conocidas sin modificador de línea: un
	// glm-5.3 o un deepseek-v4 pelados no son Medium genérico.
	// El modificador pequeño (lite/mini/nano) manda sobre la
	// familia.
	if !has("lite", "mini", "nano", "small") {
		switch {
		case strings.Contains(id, "glm-5"), strings.Contains(id, "glm5"):
			tier, rank = math.Max(tier, 3.5), math.Min(rank, 11)
		case strings.Contains(id, "deepseek"), strings.Contains(id, "qwen"),
			strings.Contains(id, "minimax"), strings.Contains(id, "kimi"),
			strings.Contains(id, "gemini"), strings.Contains(id, "muse"):
			tier, rank = math.Max(tier, 3), math.Min(rank, 15)
		case strings.Contains(id, "nemotron"), strings.Contains(id, "gemma"),
			strings.Contains(id, "mimo"):
			tier, rank = math.Max(tier, 2.5), math.Min(rank, 19)
		}
	}
	if has("flash") && tier >= 3.5 {
		rank = math.Max(rank, 13) // flash de familia fuerte: tras su línea mayor
	}
	// Parámetros declarados en el nombre: 397b/550b arriba,
	// 1.7b/8b abajo, sea cual sea la línea.
	if match := paramsRe.FindStringSubmatch(id); match != nil {
		if params, err := strconv.ParseFloat(match[1], 64); err == nil {
			switch {
			case params >= 200:
				tier, rank = math.Max(tier, 3.5), math.Min(rank, 10)
			case params >= 60:
				tier, rank = math.Max(tier, 3), math.Min(rank, 15)
			case params <= 10:
				tier, rank = math.Min(tier, 1.5), math.Max(rank, 26)
			case params <= 20:
				tier, rank = math.Min(tier, 2), math.Max(rank, 22)
			}
		}
	}
	// Versión de la familia: cada décima resta un poco de rank
	// (3.8 mejor que 3.5 dentro de la misma línea).
	versionBonus := 0.0
	if match := versionRe.FindStringSubmatch(id); match != nil {
		major, _ := strconv.ParseFloat(match[1], 64)
		minor, _ := strconv.ParseFloat(match[2], 64)
		versionBonus = math.Min(120, (major*10+minor)*2)
	}
	return tier*1000 - math.Sqrt(rank)*31 + versionBonus
}

// OrderBestFreeFirst orders candidates best-first by the
// documented score. models arrive in fallback priority order
// (tiebreak); stats may be nil; penalty is the live failure
// penalty (0..10).
func OrderBestFreeFirst(models []Model, favoriteIDs []int64, stats map[int64]ModelStats, penalty func(int64) float64) []Model {
	if penalty == nil {
		penalty = func(int64) float64 { return 0 }
	}
	favorites := make(map[int64]bool, len(favoriteIDs))
	for _, id := range favoriteIDs {
		favorites[id] = true
	}
	composites := make([]float64, len(models))
	for i, m := range models {
		composites[i] = qualityComposite(m)
	}
	type entry struct {
		model Model
		index int
		score float64
	}
	entries := make([]entry, len(models))
	for i, m := range models {
		quality := qualityScore(composites[i])
		measured := 0.6 // prior neutro sin datos
		if st, ok := stats[m.DBID]; ok && st.Successes+st.Failures > 0 {
			reliability := st.Successes / (st.Successes + st.Failures)
			measured = 0.7*reliability + 0.3*speedScore(st.TokPerSec, st.AvgTTFBMs)
		}
		score := 0.50*quality + 0.20*measured +
			0.15*freeHeadroomScore(m) + 0.10*contextScore(m.ContextWindow) +
			0.05*speedRankScore(m.SpeedRank) -
			0.6*(math.Min(math.Max(penalty(m.DBID), 0), 10)/10)
		entries[i] = entry{model: m, index: i, score: score}
	}
	sort.SliceStable(entries, func(a, b int) bool {
		ea, eb := entries[a], entries[b]
		if LikelyNonChatRoute(ea.model) != LikelyNonChatRoute(eb.model) {
			return !LikelyNonChatRoute(ea.model)
		}
		if favorites[ea.model.DBID] != favorites[eb.model.DBID] {
			return favorites[ea.model.DBID]
		}
		if LikelyPaidRoute(ea.model) != LikelyPaidRoute(eb.model) {
			return !LikelyPaidRoute(ea.model)
		}
		if ea.score != eb.score {
			return ea.score > eb.score
		}
		return ea.index < eb.index
	})
	out := make([]Model, len(entries))
	for i, e := range entries {
		out[i] = e.model
	}
	return out
}

// OrderAutoChain is the live bare-auto walk: the saved
// fallback priority (what Orden auto shows and edits), with
// favorites first, paid/non-chat routes last, and the live
// failure penalty demoting positions like the profile
// priority strategy. The quality score only rewrites the
// saved priorities when the owner reorders; it does not
// silently override a manual move here.
func OrderAutoChain(models []Model, favoriteIDs []int64, penalty func(int64) float64) []Model {
	if penalty == nil {
		penalty = func(int64) float64 { return 0 }
	}
	favorites := make(map[int64]bool, len(favoriteIDs))
	for _, id := range favoriteIDs {
		favorites[id] = true
	}
	type entry struct {
		model Model
		index int
	}
	entries := make([]entry, len(models))
	for i, m := range models {
		entries[i] = entry{model: m, index: i}
	}
	group := func(m Model) int {
		switch {
		case LikelyNonChatRoute(m):
			return 3
		case favorites[m.DBID]:
			return 0
		case LikelyPaidRoute(m):
			return 2
		default:
			return 1
		}
	}
	sort.SliceStable(entries, func(a, b int) bool {
		ea, eb := entries[a], entries[b]
		if group(ea.model) != group(eb.model) {
			return group(ea.model) < group(eb.model)
		}
		// Dentro del grupo manda la prioridad guardada; la
		// penalización viva demota posiciones, no re-puntúa.
		sa := float64(ea.index) + penalty(ea.model.DBID)
		sb := float64(eb.index) + penalty(eb.model.DBID)
		if sa != sb {
			return sa < sb
		}
		return ea.index < eb.index
	})
	out := make([]Model, len(entries))
	for i, e := range entries {
		out[i] = e.model
	}
	return out
}

// speedRankScore: speed_rank del catálogo, menor = más
// rápido (cerebras 1, groq 2, flash-lite 3...). Sin dato
// (0) o importado (5 por defecto), neutro.
func speedRankScore(rank int64) float64 {
	if rank <= 0 {
		return 0.5
	}
	return math.Max(0, math.Min(1, 1-float64(rank-1)/11))
}

// freeHeadroomScore: límites free holgados puntúan más, en escala
// logarítmica (20 rpd no es 50 veces peor que 1000 rpd en la
// práctica, pero sí se agota antes). Sin ningún límite
// conocido, 0,7: no se inventa holgura total.
func freeHeadroomScore(m Model) float64 {
	if m.RPDLimit == nil && m.RPMLimit == nil && m.TPMLimit == nil {
		return 0.7
	}
	axis := func(limit *int64, full float64) float64 {
		if limit == nil {
			return 1
		}
		if *limit <= 0 {
			return 0
		}
		return math.Min(1, math.Log10(float64(*limit))/full)
	}
	return (axis(m.RPDLimit, 3) + axis(m.RPMLimit, 2) + axis(m.TPMLimit, 6)) / 3
}

func contextScore(window int64) float64 {
	if window <= 0 {
		return 0.4 // desconocida: ni premio ni castigo fuerte
	}
	return math.Min(1, math.Log2(float64(window))/20)
}

// ReorderResult summarises one ReorderAutoChains run for the
// panel notice and the CLI.
type ReorderResult struct {
	Fallback int
	Profiles int
	Top      []Model // primeros del orden auto resultante
}

// ReorderAutoChains rewrites fallback_config and every
// profile's profile_models priorities best-to-worst by the
// documented score, over ALL rows in each chain (enabled or
// not: the flags do not change, only priority). Enabled chat
// models come first in score order, then the rest in score
// order, so Orden auto's first page is the order auto really
// walks among routable models and disabled/dead rows sink
// below without being deleted or re-enabled. Membership is
// untouched: a model only moves inside chains it already
// belongs to, custom imports included.
func ReorderAutoChains(ctx context.Context, q Querier) (ReorderResult, error) {
	favoriteIDs, err := FavoriteIDs(ctx, q)
	if err != nil {
		return ReorderResult{}, err
	}
	ratings, _ := Ratings(ctx, q)
	stats := make(map[int64]ModelStats, len(ratings))
	for id, r := range ratings {
		if r.Requests == 0 {
			continue
		}
		// Solo fiabilidad medida: Ratings no trae tok/s ni
		// TTFB por modelo, y usar la latencia media de
		// generación como TTFB castigaba a todo modelo que
		// tarda más de 5 s en responder entero. La velocidad
		// entra por speed_rank del catálogo.
		stats[id] = ModelStats{
			Successes: float64(r.Successes),
			Failures:  float64(r.Requests - r.Successes),
		}
	}

	reorder := func(table string, profileID int64) ([]Model, error) {
		where := ""
		var args []any
		if profileID > 0 {
			where = "WHERE c.profile_id = ?"
			args = append(args, profileID)
		}
		rows, err := q.QueryContext(ctx, `
			SELECT c.id, c.enabled, m.id, m.platform, m.model_id, m.display_name,
			       m.key_id, m.supports_vision, m.rpm_limit, m.rpd_limit,
			       m.tpm_limit, m.tpd_limit, m.intelligence_rank, m.speed_rank,
			       m.size_label, m.monthly_token_budget, m.context_window,
			       m.supports_tools, m.enabled
			FROM `+table+` c JOIN models m ON m.id = c.model_db_id `+where+`
			ORDER BY c.priority ASC, c.id ASC`, args...)
		if err != nil {
			return nil, err
		}
		type chainEntry struct {
			chainID int64
			active  bool
			model   Model
		}
		var entries []chainEntry
		for rows.Next() {
			var e chainEntry
			var chainEnabled, modelEnabled int
			var keyID, vision, rpm, rpd, tpm, tpd sql.NullInt64
			var intelRank, speedRank, contextWindow, supportsTools sql.NullInt64
			var sizeLabel, budget sql.NullString
			m := &e.model
			if err := rows.Scan(&e.chainID, &chainEnabled, &m.DBID, &m.Platform,
				&m.ModelID, &m.DisplayName, &keyID, &vision, &rpm, &rpd, &tpm,
				&tpd, &intelRank, &speedRank, &sizeLabel, &budget,
				&contextWindow, &supportsTools, &modelEnabled); err != nil {
				rows.Close()
				return nil, err
			}
			if keyID.Valid {
				m.KeyID = &keyID.Int64
			}
			m.Vision = vision.Valid && vision.Int64 != 0
			for _, pair := range []struct {
				src sql.NullInt64
				dst **int64
			}{{rpm, &m.RPMLimit}, {rpd, &m.RPDLimit}, {tpm, &m.TPMLimit}, {tpd, &m.TPDLimit}} {
				if pair.src.Valid && pair.src.Int64 > 0 {
					v := pair.src.Int64
					*pair.dst = &v
				}
			}
			m.IntelligenceRank = intelRank.Int64
			m.SpeedRank = speedRank.Int64
			m.SizeLabel = sizeLabel.String
			m.MonthlyTokenBudget = budget.String
			m.ContextWindow = contextWindow.Int64
			m.SupportsTools = supportsTools.Valid && supportsTools.Int64 != 0
			e.active = chainEnabled == 1 && modelEnabled == 1
			entries = append(entries, e)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()

		models := make([]Model, len(entries))
		byDBID := make(map[int64]chainEntry, len(entries))
		for i, e := range entries {
			models[i] = e.model
			byDBID[e.model.DBID] = e
		}
		ordered := OrderBestFreeFirst(models, favoriteIDs, stats, nil)
		// Activos primero (en orden de puntuación), resto
		// después (también por puntuación): la primera página
		// de Orden auto es el recorrido real de auto.
		sort.SliceStable(ordered, func(a, b int) bool {
			return byDBID[ordered[a].DBID].active && !byDBID[ordered[b].DBID].active
		})
		for i, m := range ordered {
			if _, err := q.ExecContext(ctx,
				"UPDATE "+table+" SET priority = ? WHERE id = ?",
				i+1, byDBID[m.DBID].chainID); err != nil {
				return nil, fmt.Errorf("reordenar %s: %w", table, err)
			}
		}
		return ordered, nil
	}

	top, err := reorder("fallback_config", 0)
	if err != nil {
		return ReorderResult{}, err
	}
	result := ReorderResult{Fallback: len(top)}
	if len(top) > 20 {
		result.Top = top[:20]
	} else {
		result.Top = top
	}
	prows, err := q.QueryContext(ctx, "SELECT id FROM profiles ORDER BY id ASC")
	if err != nil {
		return result, err
	}
	var profileIDs []int64
	for prows.Next() {
		var id int64
		if err := prows.Scan(&id); err == nil {
			profileIDs = append(profileIDs, id)
		}
	}
	prows.Close()
	for _, id := range profileIDs {
		if _, err := reorder("profile_models", id); err != nil {
			return result, err
		}
		result.Profiles++
	}
	return result, nil
}
