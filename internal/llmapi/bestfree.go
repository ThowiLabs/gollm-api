package llmapi

import (
	"math"
	"sort"
	"strings"
)

// Priorización «mejores modelos free primero» para el auto pelado
// (PROYECTO.md §42): la idea de GoLLM-API es gastar primero el
// cupo free de los modelos más capaces, no el orden manual de
// fallback_config tal cual (que dejaba un Flash débil por delante
// de modelos Frontier con key sana).
//
// Criterio, en orden:
//  1. Favoritos del dueño (★) primero: es su elección explícita.
//  2. Rutas probablemente de pago al final: TokenHarbor sin
//     sufijo :free y OpenRouter sin :free cobran; el resto del
//     catálogo es free-tier del original.
//  3. Puntuación 0..1: calidad del catálogo (tier + intelligence
//     rank) 55 %, rendimiento medido (fiabilidad y velocidad de
//     los últimos 7 días; sin datos, prior neutro) 20 %, holgura
//     de límites free (rpd/rpm/tpm, escala log; sin límite =
//     holgado) 15 % y ventana de contexto 10 %. La penalización
//     viva por fallos recientes resta hasta 0,6.
//
// No toca perfiles (su orden/estrategia manda), ni sticky (la
// conversación se queda con su modelo), ni presupuesto/selección
// de key (§40): solo reordena candidatos del auto pelado antes
// de filtrar por key utilizable. Con estrategia global
// (settings.routing_strategy) este orden es la base y la
// estrategia puntúa encima.

// LikelyPaidRoute reports whether a catalog row probably charges
// instead of riding a free tier.
func LikelyPaidRoute(m Model) bool {
	id := strings.ToLower(m.ModelID)
	switch m.Platform {
	case "tokenharbor", "openrouter":
		return !strings.HasSuffix(id, ":free")
	}
	return false
}

// OrderBestFreeFirst orders bare-auto candidates best-free-first.
// models arrive in fallback priority order (tiebreak); stats may
// be nil; penalty is the live failure penalty (0..10).
func OrderBestFreeFirst(models []Model, favoriteIDs []int64, stats map[int64]ModelStats, penalty func(int64) float64) []Model {
	if penalty == nil {
		penalty = func(int64) float64 { return 0 }
	}
	favorites := make(map[int64]bool, len(favoriteIDs))
	for _, id := range favoriteIDs {
		favorites[id] = true
	}
	composites := make([]float64, len(models))
	intelMin, intelMax := math.Inf(1), math.Inf(-1)
	for i, m := range models {
		composites[i] = intelligenceComposite(m.SizeLabel, m.IntelligenceRank)
		intelMin = math.Min(intelMin, composites[i])
		intelMax = math.Max(intelMax, composites[i])
	}
	type entry struct {
		model Model
		index int
		score float64
	}
	entries := make([]entry, len(models))
	for i, m := range models {
		quality := intelligenceScore(composites[i], intelMin, intelMax)
		measured := 0.6 // prior neutro sin datos
		if st, ok := stats[m.DBID]; ok && st.Successes+st.Failures > 0 {
			reliability := st.Successes / (st.Successes + st.Failures)
			measured = 0.7*reliability + 0.3*speedScore(st.TokPerSec, st.AvgTTFBMs)
		}
		score := 0.55*quality + 0.20*measured +
			0.15*freeHeadroomScore(m) + 0.10*contextScore(m.ContextWindow) -
			0.6*(math.Min(math.Max(penalty(m.DBID), 0), 10)/10)
		entries[i] = entry{model: m, index: i, score: score}
	}
	sort.SliceStable(entries, func(a, b int) bool {
		ea, eb := entries[a], entries[b]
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

// freeHeadroomScore: límites free holgados puntúan más, en escala
// logarítmica (20 rpd no es 50 veces peor que 1000 rpd en la
// práctica, pero sí se agota antes). Sin límite conocido = 1 en
// ese eje; sin ningún límite, 0,7 (no se inventa holgura total).
func freeHeadroomScore(m Model) float64 {
	axis := func(limit *int64, full float64) (float64, bool) {
		if limit == nil {
			return 1, true
		}
		if *limit <= 0 {
			return 0, true
		}
		return math.Min(1, math.Log10(float64(*limit))/full), true
	}
	var sum float64
	var n int
	for _, a := range []struct {
		limit *int64
		full  float64
	}{{m.RPDLimit, 3}, {m.RPMLimit, 2}, {m.TPMLimit, 6}} {
		if v, ok := axis(a.limit, a.full); ok {
			sum += v
			n++
		}
	}
	if n == 0 {
		return 0.7
	}
	return sum / float64(n)
}

func contextScore(window int64) float64 {
	if window <= 0 {
		return 0.4 // desconocida: ni premio ni castigo fuerte
	}
	return math.Min(1, math.Log2(float64(window))/20)
}
