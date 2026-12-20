// Package platformicons serves each provider platform's own
// favicon, downloaded from the platform's official domain and
// embedded in the binary (icons/), so the panel and the
// playground show the provider's mark next to its name without
// any CDN or hotlink — the VPS deployment stays autonomous.
// Platforms without a downloaded icon (custom endpoints and any
// unknown platform string a catalog sync may bring) get a
// generated fallback: the platform's initial in a lime circle.
package platformicons

import (
	"embed"
	"html"
	"net/url"
	"strings"
	"unicode"
)

//go:embed icons
var iconsFS embed.FS

// files maps a platform string (models.platform, api_keys.platform,
// media_models.platform) to its embedded favicon file. Chat
// platforms come from llmapi.Platforms, search platforms from
// llmapi.SearchPlatforms, and siliconflow is the media-only
// platform; embedding platforms are a subset of the chat ones.
// custom is deliberately absent: it is the owner's own endpoint,
// so it gets the generated fallback.
var files = map[string]string{
	// Chat (llmapi.Platforms).
	"groq":         "groq.svg",
	"cerebras":     "cerebras.png",
	"nvidia":       "nvidia.ico",
	"mistral":      "mistral.svg",
	"openrouter":   "openrouter.png",
	"huggingface":  "huggingface.svg",
	"ollama":       "ollama.png",
	"kilo":         "kilo.svg",
	"llm7":         "llm7.png",
	"opencode":     "opencode.png",
	"cohere":       "cohere.png",
	"zhipu":        "zhipu.png",
	"pollinations": "pollinations.png",
	"google":       "google.png",
	"cloudflare":   "cloudflare.svg",
	"tokenharbor":  "tokenharbor.svg",
	// Providers oficiales del dueño (§48), favicon oficial.
	"numes": "numes.svg",
	"naga":  "naga.ico",
	"xkiro": "xkiro.ico",
	// CommandCode (§57), favicon oficial de commandcode.ai.
	"commandcode": "commandcode.ico",
	// Providers free añadidos en §43 (favicon del dominio oficial;
	// los que no se pudieron descargar usan el fallback).
	"aclide":     "aclide.ico",
	"aihorde":    "aihorde.ico",
	"apinex":     "apinex.png",
	"beatapi":    "beatapi.ico",
	"blaze":      "blaze.svg",
	"blockrun":   "blockrun.png",
	"freemodel":  "freemodel.ico",
	"gizmo":      "gizmo.png",
	"inferbase":  "inferbase.ico",
	"jamai":      "jamai.svg",
	"kenari":     "kenari.svg",
	"kiosapi":    "kiosapi.png",
	"llmkiwi":    "llmkiwi.ico",
	"llmtr":      "llmtr.ico",
	"meldport":   "meldport.ico",
	"modelscope": "modelscope.ico",
	"moondream":  "moondream.ico",
	"nabh":       "nabh.ico",
	"novai":      "novai.ico",
	"plugsky":    "plugsky.ico",
	"router9":    "router9.ico",
	"simplellm":  "simplellm.svg",
	"speka":      "speka.ico",
	"zro":        "zro.png",
	"meganova":   "meganova.ico",
	"munito":     "munito.ico",
	// Search (llmapi.SearchPlatforms).
	"tavily":     "tavily.svg",
	"exa":        "exa.svg",
	"firecrawl":  "firecrawl.png",
	"linkup":     "linkup.png",
	"parallel":   "parallel.svg",
	"serpsearch": "serpsearch.svg",
	"keenable":   "keenable.png",
	"brave":      "brave.png",
	"outcrawl":   "outcrawl.svg",
	"tinyfish":   "tinyfish.png",
	// Media-only.
	"siliconflow": "siliconflow.png",
}

// URL is the public route serving platform's icon. It never 404s:
// unknown platforms get the generated fallback.
func URL(platform string) string {
	return "/assets/platforms/" + url.PathEscape(strings.TrimSpace(platform))
}

// Has reports whether platform has a downloaded favicon (false
// means the generated fallback is served).
func Has(platform string) bool {
	_, ok := files[strings.ToLower(strings.TrimSpace(platform))]
	return ok
}

// Serve returns platform's icon bytes and content type: the
// embedded favicon when there is one, else the generated
// initial-in-a-lime-circle SVG.
func Serve(platform string) ([]byte, string) {
	key := strings.ToLower(strings.TrimSpace(platform))
	if name, ok := files[key]; ok {
		if data, err := iconsFS.ReadFile("icons/" + name); err == nil {
			return data, contentType(name)
		}
	}
	return []byte(fallbackSVG(key)), "image/svg+xml"
}

func contentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".svg"):
		return "image/svg+xml"
	case strings.HasSuffix(name, ".ico"):
		return "image/x-icon"
	default:
		return "image/png"
	}
}

// fallbackSVG is the initial of the platform in a lime circle,
// matching the playground's lime accent. The initial is escaped
// and limited to one alphanumeric rune.
func fallbackSVG(platform string) string {
	initial := "?"
	for _, r := range platform {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			initial = string(unicode.ToUpper(r))
			break
		}
	}
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 64 64">` +
		`<circle cx="32" cy="32" r="30" fill="#a3e635"/>` +
		`<text x="32" y="42" font-family="system-ui,sans-serif" font-size="30" font-weight="700" fill="#1a2e05" text-anchor="middle">` +
		html.EscapeString(initial) + `</text></svg>`
}

// CellHTML is an <img> of platform's icon followed by text, for
// Halogen text columns rendered with .HTML(). Halogen sanitizes
// the HTML server-side and keeps img src/alt/width/height, so
// sizing rides on the attributes, not on style. The text is
// escaped here; callers pass it raw.
func CellHTML(platform, text string) string {
	return `<img src="` + URL(platform) + `" alt="" width="18" height="18"> ` +
		html.EscapeString(text)
}
