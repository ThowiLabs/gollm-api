package llmapi

import (
	"context"
	"encoding/json"
	"math"
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Estrategias completas (punto 3, §62): pesos custom, peak-hours,
// exploración y reserva atómica de key, como el original
// (services/scoring.ts + router.ts), sobre el mismo motor de
// puntuación de routing.go.
//
// - custom: vector de pesos del dueño en settings
//   routing_custom_weights (JSON reliability/speed/intelligence,
//   se normaliza a suma 1). Vale como estrategia global y de
//   perfil. Sin JSON válido cae a balanced.
// - peak-hours: en la ventana pico (settings gollm_peak_hours
//   JSON {enabled,start,end,timezone}; por defecto 18-6 UTC como
//   el original) el 60 % del peso de velocidad pasa a fiabilidad.
//   Exentas: fastest, reliable, custom y priority.
// - exploración: con probabilidad gollm_explore_chance (0.1 por
//   defecto, 0 apaga) un modelo con menos de 5 muestras medidas
//   se promueve al frente de la cadena puntuada, para que un
//   modelo nuevo no quede congelado sin datos. Solo estrategias
//   puntuadas; priority no se toca.
// - reserva atómica de key: con gollm_max_concurrent_per_key > 0
//   (o MAX_CONCURRENT_REQUESTS_PER_KEY) la reserva comprueba y
//   ocupa en la misma sección crítica; si la key ya está al tope,
//   el intento pasa a la siguiente key/modelo en vez de apilarse.

func parseCustomWeights(raw string) (routingWeights, bool) {
	var parsed struct {
		Reliability  *float64 `json:"reliability"`
		Speed        *float64 `json:"speed"`
		Intelligence *float64 `json:"intelligence"`
	}
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		return routingWeights{}, false
	}
	get := func(v *float64) float64 {
		if v == nil || *v < 0 || math.IsNaN(*v) {
			return 0
		}
		return *v
	}
	w := routingWeights{get(parsed.Reliability), get(parsed.Speed), get(parsed.Intelligence)}
	sum := w.reliability + w.speed + w.intelligence
	if sum <= 0 {
		return routingWeights{}, false
	}
	return routingWeights{w.reliability / sum, w.speed / sum, w.intelligence / sum}, true
}

type peakHoursConfig struct {
	Enabled  bool   `json:"enabled"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	Timezone string `json:"timezone"`
}

func parsePeakHours(raw string) peakHoursConfig {
	cfg := peakHoursConfig{Enabled: true, Start: 18, End: 6, Timezone: "UTC"}
	if strings.TrimSpace(raw) == "" {
		return cfg
	}
	var parsed struct {
		Enabled  *bool  `json:"enabled"`
		Start    *int   `json:"start"`
		End      *int   `json:"end"`
		Timezone string `json:"timezone"`
	}
	if json.Unmarshal([]byte(raw), &parsed) != nil {
		// Valor simple: off apaga.
		if strings.EqualFold(strings.TrimSpace(raw), "off") {
			cfg.Enabled = false
		}
		return cfg
	}
	if parsed.Enabled != nil {
		cfg.Enabled = *parsed.Enabled
	}
	if parsed.Start != nil && *parsed.Start >= 0 && *parsed.Start <= 23 {
		cfg.Start = *parsed.Start
	}
	if parsed.End != nil && *parsed.End >= 0 && *parsed.End <= 23 {
		cfg.End = *parsed.End
	}
	if parsed.Timezone != "" {
		cfg.Timezone = parsed.Timezone
	}
	return cfg
}

func isPeakHours(cfg peakHoursConfig, now time.Time) bool {
	if !cfg.Enabled || cfg.Start == cfg.End {
		return false
	}
	loc, err := time.LoadLocation(cfg.Timezone)
	if err != nil {
		loc = time.UTC
	}
	hour := now.In(loc).Hour()
	if cfg.Start < cfg.End {
		return hour >= cfg.Start && hour < cfg.End
	}
	return hour >= cfg.Start || hour < cfg.End
}

func peakAdjustedWeights(w routingWeights, strategy string, cfg peakHoursConfig, now time.Time) routingWeights {
	switch strings.ToLower(strings.TrimSpace(strategy)) {
	case "fastest", "reliable", "custom", "priority", "":
		return w
	}
	if !isPeakHours(cfg, now) {
		return w
	}
	shift := w.speed * 0.6
	return routingWeights{w.reliability + shift, w.speed - shift, w.intelligence}
}

// strategyWeights resuelve el vector efectivo de una estrategia.
func (s *Service) strategyWeights(ctx context.Context, strategy string) (routingWeights, bool) {
	strategy = strings.ToLower(strings.TrimSpace(strategy))
	if strategy == "custom" {
		if w, ok := parseCustomWeights(s.setting(ctx, "routing_custom_weights")); ok {
			return w, true
		}
		return routingPresets["balanced"], true
	}
	w, ok := routingPresets[strategy]
	if !ok {
		return routingWeights{}, false
	}
	return peakAdjustedWeights(w, strategy, parsePeakHours(s.setting(ctx, "gollm_peak_hours")), s.now()), true
}

func isScoredStrategy(strategy string) bool {
	strategy = strings.ToLower(strings.TrimSpace(strategy))
	if strategy == "custom" {
		return true
	}
	_, ok := routingPresets[strategy]
	return ok
}

// orderWithStrategy ordena con la estrategia completa (custom,
// peak-hours y exploración) y devuelve la cadena lista.
func (s *Service) orderWithStrategy(ctx context.Context, candidates []Model, strategy string, stats map[int64]ModelStats) []Model {
	now := s.now()
	penalty := func(id int64) float64 { return ModelPenalty(id, now) }
	weights, scored := s.strategyWeights(ctx, strategy)
	if !scored {
		return OrderProfileChain(candidates, strategy, stats, penalty, s.SampleBeta)
	}
	ordered := orderProfileChainWeights(candidates, weights, stats, penalty, s.SampleBeta)
	return s.exploreOrder(ctx, ordered, stats)
}

// exploreOrder promueve un modelo poco medido al frente con la
// probabilidad configurada. randFn inyectable en tests.
func (s *Service) exploreOrder(ctx context.Context, ordered []Model, stats map[int64]ModelStats) []Model {
	if len(ordered) < 2 {
		return ordered
	}
	chance := 0.1
	if raw := s.setting(ctx, "gollm_explore_chance"); raw != "" {
		if v, err := strconv.ParseFloat(raw, 64); err == nil {
			chance = v
		}
	}
	if chance <= 0 {
		return ordered
	}
	draw := rand.Float64
	if s.ExploreRand != nil {
		draw = s.ExploreRand
	}
	if draw() >= chance {
		return ordered
	}
	var under []int
	for i, m := range ordered {
		if i == 0 {
			continue
		}
		st := stats[m.DBID]
		if st.Successes+st.Failures < 5 {
			under = append(under, i)
		}
	}
	if len(under) == 0 {
		return ordered
	}
	pick := under[int(draw()*float64(len(under)))%len(under)]
	out := make([]Model, 0, len(ordered))
	out = append(out, ordered[pick])
	out = append(out, ordered[:pick]...)
	out = append(out, ordered[pick+1:]...)
	return out
}

// maxConcurrentPerKey: tope de intentos simultáneos por key.
// 0 = sin tope (comportamiento histórico).
func (s *Service) maxConcurrentPerKey(ctx context.Context) int {
	if raw := s.setting(ctx, "gollm_max_concurrent_per_key"); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n >= 0 {
			return n
		}
	}
	if raw := strings.TrimSpace(os.Getenv("MAX_CONCURRENT_REQUESTS_PER_KEY")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

// reserveKeyAtomic comprueba el tope y ocupa la key en la misma
// sección crítica: dos peticiones simultáneas no pueden pasar
// ambas con la key al límite. max<=0 reserva siempre.
func reserveKeyAtomic(keyID int64, max int) (func(), bool) {
	keyRouting.Lock()
	now := time.Now()
	leases := keyRouting.inFlight[keyID][:0]
	for _, deadline := range keyRouting.inFlight[keyID] {
		if deadline.After(now) {
			leases = append(leases, deadline)
		}
	}
	if max > 0 && len(leases) >= max {
		keyRouting.inFlight[keyID] = leases
		keyRouting.Unlock()
		return nil, false
	}
	keyRouting.inFlight[keyID] = append(leases, now.Add(15*time.Minute))
	keyRouting.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			keyRouting.Lock()
			defer keyRouting.Unlock()
			if current := keyRouting.inFlight[keyID]; len(current) <= 1 {
				delete(keyRouting.inFlight, keyID)
			} else {
				keyRouting.inFlight[keyID] = current[1:]
			}
		})
	}, true
}
