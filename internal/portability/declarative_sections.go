package portability

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"strings"
	"time"

	"app/internal/freellmdb"
	"app/internal/gollmauth"
)

// Declarative admin/oidc/license sections (ronda B), mirroring
// services/declarative-config.ts apply order: admin first (inside
// the same apply), oidc and license after the DB sections.
//
//   - admin: creates the first dashboard account ONLY while users
//     is empty (scrypt hash in the original format via gollmauth);
//     once an account exists it degrades to the original's warning,
//     so config can never take over a claimed install. Schema
//     mirrors the original: valid email, password >= 8.
//   - oidc: validated with the original's strict schema and
//     stored in settings.gollm_oidc_config (clientSecret encrypted
//     with the Level B key, never in clear, never returned). The
//     original keeps it in memory from env each boot and serves
//     OIDC sign-in; gollm-api has no OIDC login yet, so storing +
//     validating is the exact deviation — the stored document is
//     what a future OIDC login will read, and nothing pretends
//     sign-in works today.
//   - license: validated against the catalog service exactly like
//     the original (POST /v1/license/activate); unreachable or
//     rejected leaves settings untouched with a warning, accepted
//     stores premium_license_key + premium_license_status (the
//     original's settings keys) so the next catalog sync rides
//     the live tier with Bearer. The original then kicks a sync;
//     gollm-api's sync stays manual (Datos button) — documented
//     deviation, the stored license is what the sync reads.

type declAdmin struct {
	Email    string `json:"email"`
	Password string `json:"password"`
}

func validateDeclAdmin(raw json.RawMessage) (declAdmin, error) {
	var admin declAdmin
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&admin); err != nil {
		return admin, fmt.Errorf("invalid declarative config: admin: %s", err.Error())
	}
	if _, err := mail.ParseAddress(strings.TrimSpace(admin.Email)); err != nil {
		return admin, fmt.Errorf("invalid declarative config: admin.email: Invalid email address")
	}
	if len(admin.Password) < 8 {
		return admin, fmt.Errorf("invalid declarative config: admin.password: Password must be at least 8 characters")
	}
	return admin, nil
}

// applyDeclAdmin returns created=true when it made the account.
func applyDeclAdmin(ctx context.Context, q Querier, admin declAdmin, warn func(string)) (bool, error) {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM users`).Scan(&count); err != nil {
		return false, err
	}
	if count > 0 {
		warn("admin: a dashboard account already exists — entry ignored")
		return false, nil
	}
	if _, err := gollmauth.CreateUser(ctx, q, admin.Email, admin.Password); err != nil {
		return false, err
	}
	return true, nil
}

type declOIDC struct {
	IssuerURL             string   `json:"issuerUrl"`
	ClientID              string   `json:"clientId"`
	ClientSecret          *string  `json:"clientSecret"`
	RedirectURI           *string  `json:"redirectUri"`
	Scopes                *string  `json:"scopes"`
	ProviderName          *string  `json:"providerName"`
	AllowedEmails         []string `json:"allowedEmails"`
	AllowedGroups         []string `json:"allowedGroups"`
	GroupsClaim           *string  `json:"groupsClaim"`
	AutoProvision         *bool    `json:"autoProvision"`
	AllowAnyUser          *bool    `json:"allowAnyUser"`
	DisablePasswordLogin  *bool    `json:"disablePasswordLogin"`
	AutoRedirect          *bool    `json:"autoRedirect"`
	RequireVerifiedEmail  *bool    `json:"requireVerifiedEmail"`
	PostLogoutRedirectURI *string  `json:"postLogoutRedirectUri"`
}

func validHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != ""
}

func validateDeclOIDC(raw json.RawMessage) (declOIDC, error) {
	var oidc declOIDC
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&oidc); err != nil {
		return oidc, fmt.Errorf("invalid declarative config: oidc: %s", err.Error())
	}
	if !validHTTPURL(oidc.IssuerURL) {
		return oidc, fmt.Errorf("invalid declarative config: oidc.issuerUrl: Invalid url")
	}
	if strings.TrimSpace(oidc.ClientID) == "" {
		return oidc, fmt.Errorf("invalid declarative config: oidc.clientId: Too small: expected string to have >=1 characters")
	}
	for field, value := range map[string]*string{
		"redirectUri": oidc.RedirectURI, "postLogoutRedirectUri": oidc.PostLogoutRedirectURI,
	} {
		if value != nil && !validHTTPURL(*value) {
			return oidc, fmt.Errorf("invalid declarative config: oidc.%s: Invalid url", field)
		}
	}
	for field, value := range map[string]*string{
		"clientSecret": oidc.ClientSecret, "scopes": oidc.Scopes,
		"providerName": oidc.ProviderName, "groupsClaim": oidc.GroupsClaim,
	} {
		if value != nil && strings.TrimSpace(*value) == "" {
			return oidc, fmt.Errorf("invalid declarative config: oidc.%s: Too small: expected string to have >=1 characters", field)
		}
	}
	return oidc, nil
}

const settingOIDCConfig = "gollm_oidc_config"

// applyDeclOIDC stores the validated config; the secret rides
// encrypted. Returns the stored document's public summary.
func applyDeclOIDC(ctx context.Context, q Querier, oidc declOIDC) error {
	stored := map[string]any{
		"issuerUrl": strings.TrimSpace(oidc.IssuerURL),
		"clientId":  strings.TrimSpace(oidc.ClientID),
		"storedAt":  time.Now().UTC().Format(time.RFC3339),
	}
	put := func(key string, value any, present bool) {
		if present {
			stored[key] = value
		}
	}
	putStr := func(key string, value *string) {
		if value != nil {
			stored[key] = strings.TrimSpace(*value)
		}
	}
	putStr("redirectUri", oidc.RedirectURI)
	putStr("scopes", oidc.Scopes)
	putStr("providerName", oidc.ProviderName)
	putStr("groupsClaim", oidc.GroupsClaim)
	putStr("postLogoutRedirectUri", oidc.PostLogoutRedirectURI)
	put("allowedEmails", oidc.AllowedEmails, oidc.AllowedEmails != nil)
	put("allowedGroups", oidc.AllowedGroups, oidc.AllowedGroups != nil)
	putBool := func(key string, value *bool) {
		if value != nil {
			stored[key] = *value
		}
	}
	putBool("autoProvision", oidc.AutoProvision)
	putBool("allowAnyUser", oidc.AllowAnyUser)
	putBool("disablePasswordLogin", oidc.DisablePasswordLogin)
	putBool("autoRedirect", oidc.AutoRedirect)
	putBool("requireVerifiedEmail", oidc.RequireVerifiedEmail)
	if oidc.ClientSecret != nil && strings.TrimSpace(*oidc.ClientSecret) != "" {
		enc, iv, tag, err := freellmdb.EncryptSecret(strings.TrimSpace(*oidc.ClientSecret))
		if err != nil {
			return err
		}
		stored["clientSecretEncrypted"] = map[string]string{
			"encrypted": enc, "iv": iv, "authTag": tag,
		}
	}
	encoded, err := json.Marshal(stored)
	if err != nil {
		return err
	}
	return setSetting(ctx, q, settingOIDCConfig, string(encoded))
}

// StoredOIDCConfig returns the public (secret-free) stored OIDC
// summary, or nil when none was applied.
func StoredOIDCConfig(ctx context.Context, q Querier) map[string]any {
	raw, ok := getSetting(ctx, q, settingOIDCConfig)
	if !ok {
		return nil
	}
	var stored map[string]any
	if json.Unmarshal([]byte(raw), &stored) != nil {
		return nil
	}
	delete(stored, "clientSecretEncrypted")
	return stored
}

type licenseActivation struct {
	Valid     bool    `json:"valid"`
	Plan      *string `json:"plan"`
	Status    *string `json:"status"`
	ExpiresAt *string `json:"expiresAt"`
	Reason    *string `json:"reason"`
}

// validateLicenseKey mirrors catalog-sync validateLicenseKey:
// nil,nil = service unreachable (distinct from rejected).
func validateLicenseKey(ctx context.Context, key string) (*licenseActivation, error) {
	body, _ := json.Marshal(map[string]string{"key": key})
	reqCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		catalogBaseURL()+"/v1/license/activate", bytes.NewReader(body))
	if err != nil {
		return nil, nil
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, nil
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, nil
	}
	var activation licenseActivation
	if json.Unmarshal(raw, &activation) != nil {
		return nil, nil
	}
	return &activation, nil
}

// applyDeclLicense returns activated=true when the license is
// stored (or already was, idempotent like the original).
func applyDeclLicense(ctx context.Context, q Querier, rawKey string, warn func(string)) (bool, error) {
	key := strings.TrimSpace(rawKey)
	if len(key) < 8 {
		return false, fmt.Errorf("invalid declarative config: license: Too small: expected string to have >=8 characters")
	}
	if stored, ok := getSetting(ctx, q, "premium_license_key"); ok && stored == key {
		return true, nil
	}
	activation, _ := validateLicenseKey(ctx, key)
	if activation == nil {
		warn("license: could not reach the license service — key left unconfigured")
		return false, nil
	}
	if !activation.Valid {
		reason := "invalid"
		if activation.Reason != nil && *activation.Reason != "" {
			reason = *activation.Reason
		}
		warn(fmt.Sprintf("license: key rejected (%s) — left unconfigured", reason))
		return false, nil
	}
	if err := setSetting(ctx, q, "premium_license_key", key); err != nil {
		return false, err
	}
	plan := any(nil)
	if activation.Plan != nil && (*activation.Plan == "annual" || *activation.Plan == "lifetime") {
		plan = *activation.Plan
	}
	status := map[string]any{
		"valid":       activation.Valid,
		"plan":        plan,
		"status":      activation.Status,
		"expiresAt":   activation.ExpiresAt,
		"checkedAtMs": time.Now().UnixMilli(),
	}
	if activation.Reason != nil {
		status["reason"] = *activation.Reason
	}
	encoded, _ := json.Marshal(status)
	if err := setSetting(ctx, q, "premium_license_status", string(encoded)); err != nil {
		return false, err
	}
	return true, nil
}

// ApplyDeclarativeConfigFromEnv mirrors applyDeclarativeConfigFromEnv:
// FREEAPI_CONFIG_JSON inline wins over FREEAPI_CONFIG_PATH. Called
// on serve boot; a config error is returned for the caller to log
// (the original throws and stops boot — gollm-api warns and keeps
// serving, documented deviation: a typo must not brick the VPS).
func ApplyDeclarativeConfigFromEnv(ctx context.Context, q Querier) (DeclarativeResult, bool, error) {
	if inline := strings.TrimSpace(os.Getenv("FREEAPI_CONFIG_JSON")); inline != "" {
		result, err := ApplyDeclarativeConfig(ctx, q, []byte(inline))
		return result, true, err
	}
	if path := strings.TrimSpace(os.Getenv("FREEAPI_CONFIG_PATH")); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return DeclarativeResult{}, true, err
		}
		result, err := ApplyDeclarativeConfig(ctx, q, raw)
		return result, true, err
	}
	return DeclarativeResult{Warnings: []string{}}, false, nil
}
