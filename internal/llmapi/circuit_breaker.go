package llmapi

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Circuit breaker por plataforma/modelo (§66): tras N fallos
// seguidos de clase proveedor_error (5xx/red) el circuito se abre
// y el routing salta ese modelo sin gastar intentos; pasado el
// tiempo abierto, un único sondeo half-open decide si cierra.
// Cuota, key inválida, saturación y petición inválida NO cuentan:
// ya tienen bench/cooldown propios y no son caída del proveedor.

type circuitState struct {
	fails       int
	openUntil   time.Time
	probeActive bool
	// lastReq: una misma petición que quema varias keys del
	// modelo cuenta un solo fallo; el circuito abre por
	// peticiones fallidas seguidas, no por intentos internos.
	lastReq int64
}

var circuitBreaker = struct {
	sync.Mutex
	byKey map[string]*circuitState
}{byKey: map[string]*circuitState{}}

func circuitKey(model Model) string {
	return model.Platform + "/" + model.ModelID
}

func (s *Service) circuitConfig(ctx context.Context) (threshold int, openFor time.Duration) {
	threshold = 5
	if raw := strings.TrimSpace(s.setting(ctx, "gollm_circuit_threshold")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil {
			threshold = v
		}
	}
	seconds := 60
	if raw := strings.TrimSpace(s.setting(ctx, "gollm_circuit_open_seconds")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v > 0 {
			seconds = v
		}
	}
	return threshold, time.Duration(seconds) * time.Second
}

// circuitAllow dice si el modelo puede intentarse ahora. En
// half-open solo un sondeo a la vez.
func (s *Service) circuitAllow(ctx context.Context, model Model) bool {
	threshold, _ := s.circuitConfig(ctx)
	if threshold <= 0 {
		return true
	}
	circuitBreaker.Lock()
	defer circuitBreaker.Unlock()
	st := circuitBreaker.byKey[circuitKey(model)]
	if st == nil || st.openUntil.IsZero() {
		return true
	}
	if s.now().Before(st.openUntil) {
		return false
	}
	if st.probeActive {
		return false
	}
	st.probeActive = true
	return true
}

func circuitRecordSuccess(model Model) {
	circuitBreaker.Lock()
	defer circuitBreaker.Unlock()
	delete(circuitBreaker.byKey, circuitKey(model))
}

func (s *Service) circuitRecordFailure(ctx context.Context, model Model, clase string, requestStart ...time.Time) {
	if clase != ClaseProveedorError {
		// Un fallo de otra clase libera el sondeo half-open sin
		// cerrar ni reabrir: el proveedor respondió algo.
		circuitBreaker.Lock()
		if st := circuitBreaker.byKey[circuitKey(model)]; st != nil {
			st.probeActive = false
		}
		circuitBreaker.Unlock()
		return
	}
	threshold, openFor := s.circuitConfig(ctx)
	if threshold <= 0 {
		return
	}
	circuitBreaker.Lock()
	defer circuitBreaker.Unlock()
	key := circuitKey(model)
	st := circuitBreaker.byKey[key]
	if st == nil {
		st = &circuitState{}
		circuitBreaker.byKey[key] = st
	}
	wasProbe := st.probeActive
	st.probeActive = false
	if len(requestStart) > 0 && !requestStart[0].IsZero() {
		reqID := requestStart[0].UnixNano()
		if st.lastReq == reqID && !wasProbe {
			return
		}
		st.lastReq = reqID
	}
	st.fails++
	if wasProbe || st.fails >= threshold {
		st.openUntil = s.now().Add(openFor)
		LogEvent(ctx, "warn", "circuit_breaker", model.Platform, model.ModelID,
			"circuit_open", "circuito abierto por fallos seguidos del proveedor")
	}
}

// CircuitOpenModels lista circuitos abiertos para doctor/panel.
func CircuitOpenModels(now time.Time) []string {
	circuitBreaker.Lock()
	defer circuitBreaker.Unlock()
	var out []string
	for key, st := range circuitBreaker.byKey {
		if !st.openUntil.IsZero() && now.Before(st.openUntil) {
			out = append(out, key)
		}
	}
	return out
}

func resetCircuitBreakerForTest() {
	circuitBreaker.Lock()
	defer circuitBreaker.Unlock()
	circuitBreaker.byKey = map[string]*circuitState{}
}
