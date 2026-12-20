package llmapi

import (
	"context"
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Red inestable: timeout/5xx en sondeos y lecturas de cuota se
// reintenta con backoff, conserva el estado previo y solo alerta
// tras fallos seguidos o un 401/403 real. Nunca se presenta como
// cupo agotado ni bloquea el routing.

func sinBackoffTransitorio(t *testing.T) {
	t.Helper()
	previous := transientRetryDelays
	transientRetryDelays = []time.Duration{0, 0}
	t.Cleanup(func() { transientRetryDelays = previous })
}

func limpiarCachesCuota() {
	quotaCache.Lock()
	quotaCache.entries = map[string]quotaCacheEntry{}
	quotaCache.Unlock()
	allowanceCache.Lock()
	allowanceCache.entries = map[string]allowanceCacheEntry{}
	allowanceCache.Unlock()
	quotaTransientFailures.Lock()
	quotaTransientFailures.counts = map[string]int{}
	quotaTransientFailures.Unlock()
}

func TestProbeTransitorioReintentaYRecupera(t *testing.T) {
	sinBackoffTransitorio(t)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, `{"error":{"message":"internal server error"}}`)
			return
		}
		io.WriteString(w, `{"data":[]}`)
	}))
	defer upstream.Close()

	verdict := testService(&fakeStore{}).ProbeKey(context.Background(), customKey(7701, upstream.URL))
	if verdict.Status != "healthy" || verdict.Attempts != 2 || calls.Load() != 2 {
		t.Fatalf("verdict %+v calls %d, want healthy tras reintento", verdict, calls.Load())
	}
}

func TestProbe401NoReintenta(t *testing.T) {
	sinBackoffTransitorio(t)
	var calls atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"message":"invalid api key"}}`)
	}))
	defer upstream.Close()

	verdict := testService(&fakeStore{}).ProbeKey(context.Background(), customKey(7702, upstream.URL))
	if verdict.Status != "invalid" || verdict.Transient || calls.Load() != 1 {
		t.Fatalf("verdict %+v calls %d, want invalid sin reintento", verdict, calls.Load())
	}
}

func TestPersistTransitorioConservaYDegradaAlTercero(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	if _, err := db.Exec(`INSERT INTO api_keys
		(id, platform, label, encrypted_key, iv, auth_tag, status, enabled, verification_basis)
		VALUES (7703, 'google', 'principal', 'enc', 'iv', 'tag', 'healthy', 1, 'chat'),
		       (7704, 'tokenharbor', 'legacy', 'enc', 'iv', 'tag', 'error', 1, NULL)`); err != nil {
		t.Fatal(err)
	}
	transient := ProbeResult{Status: "error", Transient: true,
		Error: transientMessage("sin respuesta del proveedor: context deadline exceeded")}
	key := Key{ID: 7703, Platform: "google", Status: "healthy"}

	for attempt := 1; attempt < TransientFailureLimit; attempt++ {
		effective, err := PersistProbeResult(ctx, db, key, transient)
		if err != nil || effective != "transitorio" {
			t.Fatalf("intento %d effective=%q err=%v", attempt, effective, err)
		}
		var status, health string
		if err := db.QueryRow(`SELECT status, COALESCE(last_health_error, '')
			FROM api_keys WHERE id = 7703`).Scan(&status, &health); err != nil {
			t.Fatal(err)
		}
		if status != "healthy" || !IsTransientHealthError(health) {
			t.Fatalf("intento %d status=%q health=%q, want healthy conservado", attempt, status, health)
		}
	}
	effective, err := PersistProbeResult(ctx, db, key, transient)
	if err != nil || effective != "error" {
		t.Fatalf("tercer fallo effective=%q err=%v", effective, err)
	}
	var status, health, basis sql.NullString
	if err := db.QueryRow(`SELECT status, last_health_error, verification_basis
		FROM api_keys WHERE id = 7703`).Scan(&status, &health, &basis); err != nil {
		t.Fatal(err)
	}
	if status.String != "error" || !strings.HasPrefix(health.String, TransientRepeatedPrefix) {
		t.Fatalf("tercer fallo status=%q health=%q", status.String, health.String)
	}
	if IsTransientHealthError(health.String) {
		t.Fatalf("fallo repetido no debe clasificarse como falsa alarma: %q", health.String)
	}

	// Un éxito limpia contador/diagnóstico y conserva la base previa.
	if effective, err := PersistProbeResult(ctx, db, key, ProbeResult{Status: "healthy"}); err != nil || effective != "healthy" {
		t.Fatalf("healthy effective=%q err=%v", effective, err)
	}
	if err := db.QueryRow(`SELECT status, last_health_error, verification_basis
		FROM api_keys WHERE id = 7703`).Scan(&status, &health, &basis); err != nil {
		t.Fatal(err)
	}
	if status.String != "healthy" || health.Valid || basis.String != "chat" {
		t.Fatalf("healthy status=%q health=%v basis=%v", status.String, health, basis)
	}

	// Legacy en error por el mismo timeout: queda sin confirmar.
	legacy := Key{ID: 7704, Platform: "tokenharbor", Status: "error"}
	if effective, err := PersistProbeResult(ctx, db, legacy, transient); err != nil || effective != "transitorio" {
		t.Fatalf("legacy effective=%q err=%v", effective, err)
	}
	if err := db.QueryRow(`SELECT status FROM api_keys WHERE id = 7704`).Scan(&status); err != nil {
		t.Fatal(err)
	}
	if status.String != "unknown" {
		t.Fatalf("legacy status=%q, want unknown", status.String)
	}

	// 401 real invalida al instante y limpia verification_basis.
	if effective, err := PersistProbeResult(ctx, db, key,
		ProbeResult{Status: "invalid", Error: "HTTP 401: invalid api key"}); err != nil || effective != "invalid" {
		t.Fatalf("invalid effective=%q err=%v", effective, err)
	}
	if err := db.QueryRow(`SELECT status, verification_basis FROM api_keys WHERE id = 7703`).
		Scan(&status, &basis); err != nil {
		t.Fatal(err)
	}
	if status.String != "invalid" || basis.Valid {
		t.Fatalf("invalid status=%q basis=%v", status.String, basis)
	}
}

func TestAllowanceTransitoriaReintentaRepetidaYAuth(t *testing.T) {
	sinBackoffTransitorio(t)
	limpiarCachesCuota()
	t.Cleanup(limpiarCachesCuota)
	var recoverCalls, failCalls, authCalls atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/recover", func(w http.ResponseWriter, r *http.Request) {
		if recoverCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, `{"error":"service unavailable"}`)
			return
		}
		io.WriteString(w, `{"used_pct":10,"exhausted":false,"activated":true,"models":[]}`)
	})
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) {
		failCalls.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"error":"internal server error"}`)
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		authCalls.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":"unauthorized"}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()
	svc := testService(&fakeStore{})

	svc.AllowanceURL = upstream.URL + "/recover"
	status := svc.TokenHarborAllowanceFor(context.Background(), tokenHarborKey(7711, upstream.URL+"/v1"))
	if status.Allowance == nil || status.Err != "" || recoverCalls.Load() != 2 || status.Failures != 0 {
		t.Fatalf("recover status=%+v calls=%d", status, recoverCalls.Load())
	}

	svc.AllowanceURL = upstream.URL + "/fail"
	key := tokenHarborKey(7712, upstream.URL+"/v1")
	for want := 1; want <= TransientFailureLimit; want++ {
		limpiarCachesCuota()
		// limpiarCachesCuota también borra el contador; se restaura el
		// acumulado para simular lecturas reales tras expirar la caché.
		for i := 1; i < want; i++ {
			RecordQuotaTransientFailure(quotaFailureScope("tokenharbor", key.ID, svc.AllowanceURL))
		}
		status = svc.TokenHarborAllowanceFor(context.Background(), key)
		if status.Allowance != nil || !status.Transient || status.AuthError || status.Failures != want {
			t.Fatalf("fallo %d status=%+v", want, status)
		}
	}
	if failCalls.Load() != int64(TransientFailureLimit*TransientFailureLimit) {
		t.Fatalf("fail calls=%d, want reintentos por lectura", failCalls.Load())
	}

	svc.AllowanceURL = upstream.URL + "/auth"
	status = svc.TokenHarborAllowanceFor(context.Background(), tokenHarborKey(7713, upstream.URL+"/v1"))
	if !status.AuthError || status.Transient || authCalls.Load() != 1 {
		t.Fatalf("auth status=%+v calls=%d", status, authCalls.Load())
	}
}

func TestCuotaTransitoriaReintentaRepetidaYAuth(t *testing.T) {
	sinBackoffTransitorio(t)
	limpiarCachesCuota()
	t.Cleanup(limpiarCachesCuota)
	var recoverCalls, failCalls, authCalls atomic.Int64
	mux := http.NewServeMux()
	mux.HandleFunc("/recover", func(w http.ResponseWriter, r *http.Request) {
		if recoverCalls.Add(1) == 1 {
			w.WriteHeader(http.StatusBadGateway)
			io.WriteString(w, `{"error":{"message":"bad gateway"}}`)
			return
		}
		io.WriteString(w, `{"data":{"disabled":false,"limit":10,"limit_remaining":5,"usage":5}}`)
	})
	mux.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) {
		failCalls.Add(1)
		w.WriteHeader(http.StatusGatewayTimeout)
		io.WriteString(w, `{"error":{"message":"gateway timeout"}}`)
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		authCalls.Add(1)
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"error":{"message":"forbidden"}}`)
	})
	upstream := httptest.NewServer(mux)
	defer upstream.Close()

	key := Key{ID: 7721, Platform: "openrouter", EncryptedKey: "plain"}
	reading := quotaService("openrouter", upstream.URL+"/recover").
		ProviderQuotaFor(context.Background(), key, false)
	if !reading.Known || reading.Err != "" || recoverCalls.Load() != 2 || reading.Failures != 0 {
		t.Fatalf("recover reading=%+v calls=%d", reading, recoverCalls.Load())
	}

	key.ID = 7722
	for want := 1; want <= TransientFailureLimit; want++ {
		quotaCache.Lock()
		quotaCache.entries = map[string]quotaCacheEntry{}
		quotaCache.Unlock()
		reading = quotaService("openrouter", upstream.URL+"/fail").
			ProviderQuotaFor(context.Background(), key, false)
		if reading.Known || !reading.Transient || reading.AuthError ||
			reading.Failures != want || reading.BlockedFor("modelo") {
			t.Fatalf("fallo %d reading=%+v", want, reading)
		}
	}
	if failCalls.Load() != int64(TransientFailureLimit*TransientFailureLimit) {
		t.Fatalf("fail calls=%d, want reintentos por lectura", failCalls.Load())
	}

	key.ID = 7723
	reading = quotaService("openrouter", upstream.URL+"/auth").
		ProviderQuotaFor(context.Background(), key, false)
	if !reading.AuthError || reading.Transient || authCalls.Load() != 1 || reading.BlockedFor("modelo") {
		t.Fatalf("auth reading=%+v calls=%d", reading, authCalls.Load())
	}
}
