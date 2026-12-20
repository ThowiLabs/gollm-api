package llmapi

import (
	"context"
	"sync"
	"testing"
	"time"
)

type settingFakeStore struct {
	Store
	settings map[string]string
}

func (f settingFakeStore) Setting(_ context.Context, key string) (string, error) {
	return f.settings[key], nil
}

func TestCustomWeightsYPeak(t *testing.T) {
	w, ok := parseCustomWeights(`{"reliability":2,"speed":1,"intelligence":1}`)
	if !ok || w.reliability != 0.5 || w.speed != 0.25 {
		t.Fatalf("custom weights %+v ok=%v", w, ok)
	}
	if _, ok := parseCustomWeights(`{"reliability":0}`); ok {
		t.Fatal("suma cero no es válido")
	}
	cfg := parsePeakHours("")
	peak := time.Date(2026, 12, 20, 20, 0, 0, 0, time.UTC)
	if !isPeakHours(cfg, peak) {
		t.Fatal("20 UTC debe ser pico 18-6")
	}
	if isPeakHours(cfg, time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)) {
		t.Fatal("12 UTC no es pico")
	}
	adjusted := peakAdjustedWeights(routingPresets["balanced"], "balanced", cfg, peak)
	if adjusted.speed >= routingPresets["balanced"].speed || adjusted.reliability <= routingPresets["balanced"].reliability {
		t.Fatalf("peak no desplazó pesos: %+v", adjusted)
	}
	exempt := peakAdjustedWeights(routingPresets["fastest"], "fastest", cfg, peak)
	if exempt != routingPresets["fastest"] {
		t.Fatal("fastest está exenta de peak")
	}
	if !ValidRoutingStrategy("custom") {
		t.Fatal("custom debe ser estrategia válida")
	}
}

func TestExploracionPromuevePocoMedido(t *testing.T) {
	svc := &Service{
		Store:       settingFakeStore{settings: map[string]string{"gollm_explore_chance": "1"}},
		ExploreRand: func() float64 { return 0 },
	}
	ordered := []Model{{DBID: 1, ModelID: "medido"}, {DBID: 2, ModelID: "nuevo"}, {DBID: 3, ModelID: "medido2"}}
	stats := map[int64]ModelStats{
		1: {Successes: 50}, 2: {Successes: 1}, 3: {Successes: 40},
	}
	got := svc.exploreOrder(context.Background(), ordered, stats)
	if got[0].ModelID != "nuevo" {
		t.Fatalf("exploración no promovió: %+v", got)
	}
	svc.Store = settingFakeStore{settings: map[string]string{"gollm_explore_chance": "0"}}
	got = svc.exploreOrder(context.Background(), ordered, stats)
	if got[0].ModelID != "medido" {
		t.Fatal("exploración apagada no debe tocar el orden")
	}
}

func TestReservaAtomicaKey(t *testing.T) {
	resetKeyRouting()
	release, ok := reserveKeyAtomic(9, 1)
	if !ok {
		t.Fatal("primera reserva debe pasar")
	}
	if _, ok := reserveKeyAtomic(9, 1); ok {
		t.Fatal("segunda reserva al tope debe fallar")
	}
	release()
	release() // idempotente
	if _, ok := reserveKeyAtomic(9, 1); !ok {
		t.Fatal("tras liberar debe reservar")
	}
	// Concurrencia: 20 goroutines, tope 3, nunca más de 3 dentro.
	resetKeyRouting()
	var wg sync.WaitGroup
	var mu sync.Mutex
	inside, maxInside := 0, 0
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rel, ok := reserveKeyAtomic(10, 3)
			if !ok {
				return
			}
			mu.Lock()
			inside++
			if inside > maxInside {
				maxInside = inside
			}
			mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			mu.Lock()
			inside--
			mu.Unlock()
			rel()
		}()
	}
	wg.Wait()
	if maxInside > 3 {
		t.Fatalf("reserva no atómica: %d dentro con tope 3", maxInside)
	}
	resetKeyRouting()
}
