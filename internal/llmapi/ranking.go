package llmapi

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Ranking global de modelos (PROYECTO.md §46): UN solo archivo
// editable por nombre de modelo, ranking-modelos.txt. Cada
// provider que tenga ese modelo hereda la misma calificación:
// no se repite la nota por provider ni por fila del catálogo.
//
// Formato, una línea por modelo:
//
//	# comentario
//	kimi-k2.6 = 95
//	gemini-3.1-pro-preview = 97
//	gpt-oss-120b = 80
//
// Nota de 0 a 100 (mayor = mejor). El nombre se normaliza
// (minúsculas; sin prefijo de provider, sin sufijo :free ni
// fecha final; «.», «_» y espacios equivalen a «-»), así que
// kimi-k2.6, Kimi K2.6 y moonshotai/kimi-k2.6:free son el
// mismo modelo. Una línea también cubre variantes que empiezan
// por ese nombre (qwen3-coder cubre qwen3-coder-480b); si hay
// una línea más específica, gana la más específica.
//
// Dónde vive: junto al ejecutable o en el directorio de
// trabajo (en el repo, la raíz: ranking-modelos.txt); la
// variable GOLLM_RANKING_FILE manda si está puesta. Se relee
// solo cuando cambia el archivo: editar y pulsar «Reordenar
// por calidad» en Orden auto basta, sin reiniciar.
//
// Cómo ordena auto con él: la nota global es el eje de calidad
// (50 % de la puntuación); el resto es medición local de 7
// días (20 %), holgura de límites free (15 %), contexto
// (10 %) y velocidad del catálogo (5 %), con favoritos ★
// primero y rutas de pago/no-chat al final. Un modelo sin
// línea en el archivo cae a la calidad del catálogo
// (tier/intelligence_rank o estimación por nombre).

var (
	rankingMu    sync.Mutex
	rankingCache map[string]float64
	rankingPath  string
	rankingMtime time.Time
)

var rankingDateRe = regexp.MustCompile(`-(20\d{6}|\d{4})$`)

// NormalizeModelName deja un nombre de modelo comparable entre
// providers: sin prefijo, sin :free, sin fecha, separadores
// unificados a guion.
func NormalizeModelName(name string) string {
	s := strings.ToLower(strings.TrimSpace(name))
	if i := strings.LastIndex(s, "("); i > 0 {
		s = strings.TrimSpace(s[:i])
	}
	if i := strings.LastIndex(s, "/"); i >= 0 {
		s = s[i+1:]
	}
	s = strings.TrimSuffix(s, ":free")
	s = strings.NewReplacer("_", "-", ".", "-", " ", "-", ":", "-").Replace(s)
	s = strings.TrimSuffix(s, "-free")
	s = rankingDateRe.ReplaceAllString(s, "")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	return strings.Trim(s, "-")
}

// ParseRanking lee el formato documentado arriba. Líneas
// inválidas se ignoran (un typo no debe tumbar el orden).
func ParseRanking(data string) map[string]float64 {
	out := map[string]float64{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		score, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			continue
		}
		if score < 0 {
			score = 0
		}
		if score > 100 {
			score = 100
		}
		if key := NormalizeModelName(name); key != "" {
			out[key] = score
		}
	}
	return out
}

func rankingFilePath() string {
	if p := os.Getenv("GOLLM_RANKING_FILE"); p != "" {
		return p
	}
	candidates := []string{"ranking-modelos.txt"}
	if exe, err := os.Executable(); err == nil {
		dir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(dir, "ranking-modelos.txt"),
			filepath.Join(dir, "..", "ranking-modelos.txt"))
	}
	for _, c := range candidates {
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return candidates[0]
}

// GlobalRanking devuelve el ranking vigente, releyendo el
// archivo solo si cambió en disco.
func GlobalRanking() map[string]float64 {
	path := rankingFilePath()
	info, err := os.Stat(path)
	rankingMu.Lock()
	defer rankingMu.Unlock()
	if err != nil {
		rankingCache, rankingPath = nil, path
		return nil
	}
	if rankingCache != nil && rankingPath == path && rankingMtime.Equal(info.ModTime()) {
		return rankingCache
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	rankingCache = ParseRanking(string(data))
	rankingPath = path
	rankingMtime = info.ModTime()
	return rankingCache
}

// GlobalRankingScore es la nota global de un modelo, la misma
// para todos los providers que lo sirven. Gana la línea más
// específica (la más larga que coincide).
func GlobalRankingScore(m Model) (float64, bool) {
	ranking := GlobalRanking()
	if len(ranking) == 0 {
		return 0, false
	}
	candidates := []string{NormalizeModelName(m.ModelID), NormalizeModelName(m.DisplayName)}
	keys := make([]string, 0, len(ranking))
	for k := range ranking {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool { return len(keys[a]) > len(keys[b]) })
	for _, key := range keys {
		for _, cand := range candidates {
			if cand == key || strings.HasPrefix(cand, key+"-") {
				return ranking[key], true
			}
		}
	}
	return 0, false
}
