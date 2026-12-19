package models

// Models over the original FreeLLMAPI tables (Level B database
// equality, PROYECTO.md sections 11 and 14). Column names are the
// original's; fields with a database default, or set by a panel hook
// instead of the form, carry db:",default" so Halogen's required
// column check knows a create may leave them out.

// CatalogModel is one row of the original models table: a provider
// model in the seeded catalog. The catalog owns these rows; the
// panel only toggles Enabled.
type CatalogModel struct {
	ID                 int64    `json:"id"`
	Platform           string   `json:"platform" db:",default"`
	ModelID            string   `json:"model_id" db:",default"`
	DisplayName        string   `json:"display_name" db:",default"`
	IntelligenceRank   int64    `json:"intelligence_rank" db:",default"`
	SpeedRank          int64    `json:"speed_rank" db:",default"`
	SizeLabel          string   `json:"size_label" db:",default"`
	RPMLimit           *int64   `json:"rpm_limit"`
	RPDLimit           *int64   `json:"rpd_limit"`
	TPMLimit           *int64   `json:"tpm_limit"`
	TPDLimit           *int64   `json:"tpd_limit"`
	MonthlyTokenBudget string   `json:"monthly_token_budget" db:",default"`
	ContextWindow      *int64   `json:"context_window"`
	Enabled            bool     `json:"enabled" db:",default"`
	SupportsVision     bool     `json:"supports_vision" db:",default"`
	KeyID              *int64   `json:"key_id"`
	SupportsTools      bool     `json:"supports_tools" db:",default"`
	PaidInputPerM      *float64 `json:"paid_input_per_m"`
	PaidOutputPerM     *float64 `json:"paid_output_per_m"`
	Source             string   `json:"source" db:",default"`
	EndpointScope      string   `json:"endpoint_scope" db:",default"`
}

func (CatalogModel) TableName() string { return "models" }

// APIKey is one row of the original api_keys table. The provider key
// itself is never a column in clear: EncryptedKey/IV/AuthTag hold
// the AES-256-GCM triple (internal/freellmdb), and the panel takes
// the clear key through an extra form input that encrypts on save
// and is never shown back.
type APIKey struct {
	ID              int64   `json:"id"`
	Platform        string  `json:"platform"`
	Label           string  `json:"label" db:",default"`
	EncryptedKey    string  `json:"-" db:",default"`
	IV              string  `json:"-" db:",default"`
	AuthTag         string  `json:"-" db:",default"`
	Status          string  `json:"status" db:",default"`
	Enabled         bool    `json:"enabled" db:",default"`
	CreatedAt       string  `json:"created_at"`
	LastCheckedAt   *string `json:"last_checked_at"`
	BaseURL         *string `json:"base_url"`
	LastHealthError *string `json:"last_health_error"`
	ModelScopeJSON  *string `json:"model_scope_json"`
	GroupLabel      *string `json:"group_label"`
	// Monthly caps are pointers so the panel form can leave them
	// empty (optional: empty = no cap). The column stores 0 for
	// no cap, like the original; the save path converts nil to 0.
	MonthlyRequestCap *int64  `json:"monthly_request_cap" db:",default"`
	MonthlyTokenCap   *int64  `json:"monthly_token_cap" db:",default"`
	LastHealthyAt     *string `json:"last_healthy_at"`
	VerificationBasis *string `json:"verification_basis"`
}

func (APIKey) TableName() string { return "api_keys" }

// Profile is one row of the original profiles table.
type Profile struct {
	ID                   int64   `json:"id"`
	Name                 string  `json:"name" db:",default"`
	Emoji                string  `json:"emoji" db:",default"`
	Color                string  `json:"color" db:",default"`
	Type                 string  `json:"type" db:",default"`
	IsFavorite           bool    `json:"is_favorite" db:",default"`
	SortOrder            int64   `json:"sort_order" db:",default"`
	AutoSort             *string `json:"auto_sort"`
	LayoutConfig         *string `json:"layout_config"`
	CreatedAt            string  `json:"created_at"`
	AutoIncludeNewModels bool    `json:"auto_include_new_models" db:",default"`
	RoutingStrategy      *string `json:"routing_strategy"`
	IncludeKeywords      *string `json:"include_keywords"`
	ExcludeKeywords      *string `json:"exclude_keywords"`
}

func (Profile) TableName() string { return "profiles" }

// ProfileModel is one row of profile_models: a model's place in
// one profile's chain (auto:<profile> routing order).
type ProfileModel struct {
	ID                   int64 `json:"id"`
	ProfileID            int64 `json:"profile_id" db:"profile_id,default"`
	ModelDBID            int64 `json:"model_db_id" db:"model_db_id,default"`
	Priority             int64 `json:"priority" db:",default"`
	Enabled              bool  `json:"enabled" db:",default"`
	DisabledByRetirement bool  `json:"disabled_by_retirement" db:",default"`
}

func (ProfileModel) TableName() string { return "profile_models" }

// FallbackEntry is one row of the original fallback_config table:
// the priority order auto routing walks. Reordered from the panel
// with the up/down actions (admin/block2.go).
type FallbackEntry struct {
	ID                   int64 `json:"id"`
	ModelDBID            int64 `json:"model_db_id" db:"model_db_id,default"`
	Priority             int64 `json:"priority" db:",default"`
	Enabled              bool  `json:"enabled" db:",default"`
	DisabledByRetirement bool  `json:"disabled_by_retirement" db:",default"`
}

func (FallbackEntry) TableName() string { return "fallback_config" }

// MediaModel is one row of the original media_models table:
// image/audio/transcription models routed by /v1/images and
// /v1/audio (internal/llmapi/media.go). Catalog rows arrive via
// catalog sync; user rows are custom endpoints (key_id pinned) or
// hand-registered provider models.
type MediaModel struct {
	ID             int64   `json:"id"`
	Platform       string  `json:"platform" db:",default"`
	ModelID        string  `json:"model_id" db:",default"`
	DisplayName    string  `json:"display_name" db:",default"`
	Modality       string  `json:"modality" db:",default"`
	Priority       int64   `json:"priority" db:",default"`
	Enabled        bool    `json:"enabled" db:",default"`
	QuotaLabel     string  `json:"quota_label" db:",default"`
	KeyID          *int64  `json:"key_id"`
	MetaJSON       *string `json:"meta_json"`
	EndpointScope  string  `json:"endpoint_scope" db:",default"`
	Source         string  `json:"source" db:",default"`
	DecisionFormat *string `json:"decision_format"`
}

func (MediaModel) TableName() string { return "media_models" }
