package llmapi

import (
	"context"
	"encoding/json"
	"net/url"
	"strings"
)

// DisabledProvidersSetting guarda en settings (sin tablas nuevas,
// igualdad BD intacta) la lista JSON de providers desactivados
// por el dueño en Claves API: plataforma ("tokenharbor") o
// provider custom distinto ("custom:<nombre visible>"). Un
// provider desactivado no entra en auto general ni en perfiles,
// y su auto:<provider> responde 503 provider_disabled; el modelo
// exacto sigue funcionando si se pide por nombre.
const DisabledProvidersSetting = "gollm_disabled_providers"

// ParseDisabledProviders lee la lista guardada.
func ParseDisabledProviders(raw string) map[string]bool {
	out := map[string]bool{}
	var list []string
	if json.Unmarshal([]byte(raw), &list) == nil {
		for _, id := range list {
			if id = strings.TrimSpace(id); id != "" {
				out[id] = true
			}
		}
	}
	return out
}

func (s *Service) disabledProviders(ctx context.Context) map[string]bool {
	return ParseDisabledProviders(s.setting(ctx, DisabledProvidersSetting))
}

// VisibleProviderName es el nombre configurado de un provider
// custom (group_label, host de la URL o etiqueta); en plataformas
// oficiales devuelve la plataforma.
func VisibleProviderName(platform, label, groupLabel, baseURL string) string {
	if platform != "custom" {
		return platform
	}
	if name := strings.TrimSpace(groupLabel); name != "" {
		return name
	}
	if u, err := url.Parse(strings.TrimSpace(baseURL)); err == nil && u.Host != "" {
		return u.Host
	}
	if name := strings.TrimSpace(label); name != "" {
		return name
	}
	return "custom"
}

// ProviderID identifica un provider para el interruptor: la
// plataforma, o custom:<nombre visible> para customs distintos.
func ProviderID(platform, label, groupLabel, baseURL string) string {
	if platform != "custom" {
		return platform
	}
	return "custom:" + VisibleProviderName(platform, label, groupLabel, baseURL)
}

func providerIDForKey(k Key) string {
	base := ""
	if k.BaseURL != nil {
		base = *k.BaseURL
	}
	return ProviderID(k.Platform, k.Label, k.GroupLabel, base)
}
