package llmapi

// SignupURL es la página oficial de registro / API keys de cada
// plataforma, para el botón «Crear cuenta / Obtener clave» de
// Claves API. URLs tomadas de la lista PLATFORMS del original
// (client/src/components/keys/shared.tsx), verificadas contra la
// referencia; TokenHarbor no está en el original y apunta a su
// sitio oficial. custom no tiene: es el endpoint del dueño.
var SignupURLs = map[string]string{
	"openai":         "https://platform.openai.com/api-keys",
	"groq":           "https://console.groq.com/keys",
	"cerebras":       "https://cloud.cerebras.ai",
	"nvidia":         "https://build.nvidia.com/settings/api-keys",
	"mistral":        "https://console.mistral.ai/api-keys/",
	"openrouter":     "https://openrouter.ai/keys",
	"huggingface":    "https://huggingface.co/settings/tokens",
	"ollama":         "https://ollama.com/settings/keys",
	"kilo":           "https://app.kilo.ai",
	"llm7":           "https://llm7.io",
	"opencode":       "https://opencode.ai/auth",
	"cohere":         "https://dashboard.cohere.com/api-keys",
	"zhipu":          "https://z.ai/manage-apikey/apikey-list",
	"pollinations":   "https://enter.pollinations.ai",
	"google":         "https://aistudio.google.com/apikey",
	"cloudflare":     "https://dash.cloudflare.com",
	"tokenharbor":    "https://tokenharbor.ai",
	"commandcode":    "https://commandcode.ai/studio",
	"numes":          "https://numes.ai/dashboard/keys",
	"naga":           "https://naga.ac/dashboard/api-keys",
	"agnes":          "https://platform.agnes-ai.com",
	"ainative":       "https://ainative.studio",
	"aion":           "https://www.aionlabs.ai",
	"airforce":       "https://api.airforce",
	"anyapi":         "https://anyapi.ai",
	"bai":            "https://b.ai",
	"bazaarlink":     "https://bazaarlink.ai",
	"cheapllm":       "https://cheapllm.shop/signup",
	"clod":           "https://app.clod.io",
	"dreamprompting": "https://dreamprompting.com",
	"experiential":   "https://platform.experientiallabs.ai",
	"logfare":        "https://logfare.ai",
	"longcat":        "https://longcat.chat/platform",
	"lucidity":       "https://composite.lucidity.sh",
	"nara":           "https://router.bynara.id",
	"navy":           "https://api.navy",
	"orcarouter":     "https://www.orcarouter.ai",
	"ovh":            "https://endpoints.ai.cloud.ovh.net",
	"powertokens":    "https://www.powertokens.ai",
	"qianfan":        "https://console.bce.baidu.com/qianfan/overview",
	"radeon":         "https://developer.amd.com.cn/radeon/tokenfactory",
	"reka":           "https://platform.reka.ai",
	"requesty":       "https://www.requesty.ai",
	"routeway":       "https://routeway.ai",
	"sealion":        "https://sea-lion.ai",
	"septor":         "https://septorlabs.com/dashboard",
	"siliconflow":    "https://siliconflow.com",
	"tokenreply":     "https://www.tokenreply.com/console/token",
	"unorouter":      "https://unorouter.com",
	"volcengine":     "https://console.volcengine.com/ark",
	"waterfall":      "https://getwaterfall.org",
	"xfyun":          "https://console.xfyun.cn",
	"xkiro":          "https://xkiro.com",
	"aclide":         "https://aclide.com/en/dashboard/api-keys",
	"aihorde":        "https://aihorde.net/register",
	"apinex":         "https://apinex.bond/keys",
	"beatapi":        "https://beatapi.io",
	"blaze":          "https://blazeapi.org/dashboard",
	"blockrun":       "https://user.blockrun.ai/dashboard/keys",
	"electronhub":    "https://app.electronhub.ai",
	"freeinference":  "https://freeinference.org",
	"freemodel":      "https://freemodel.in/dashboard",
	"gizmo":          "https://gizmoplatforms.com/developers",
	"inferbase":      "https://inferbase.ai",
	"iteracompute":   "https://iteracompute.com/free/",
	"jamai":          "https://cloud.jamaibase.com",
	"kenari":         "https://kenari.id",
	"kiosapi":        "https://kiosapi.id/dashboard/keys",
	"llmkiwi":        "https://llm.kiwi/dashboard",
	"llmtr":          "https://llmtr.com",
	"meldport":       "https://console.meldport.com",
	"modelscope":     "https://modelscope.cn/my/myaccesstoken",
	"moondream":      "https://moondream.ai/c/cloud/api-keys",
	"nabh":           "https://app.nabh.cloud",
	"novai":          "https://aiapi-pro.com",
	"onomeo":         "https://onomeo.com/dashboard",
	"plugsky":        "https://plugsky.com/dashboard",
	"router9":        "https://www.router9.com",
	"simplellm":      "https://app.simplellm.eu",
	"speka":          "https://speka.me/dashboard/keys",
	"typhoon":        "https://playground.opentyphoon.ai",
	"zro":            "https://zro.moonmath.ai/api-keys",
	"meganova":       "https://console.meganova.ai",
	"voidai":         "https://voidai.app/dashboard/settings",
	"munito":         "https://console.munito.ai/keys",
	"kado":           "https://kado.so/dashboard/keys",
	"sail":           "https://app.sailresearch.com",
	"puter":          "https://puter.com/dashboard",
	"nutrient":       "https://dashboard.nutrient.io",
	"silvr":          "https://dashboard.silvrai.net",
	// Búsqueda web (SEARCH_PROVIDERS del original): página oficial
	// de claves de cada provider de búsqueda.
	"tavily":     "https://app.tavily.com/home",
	"exa":        "https://dashboard.exa.ai/api-keys",
	"firecrawl":  "https://www.firecrawl.dev/app/api-keys",
	"linkup":     "https://app.linkup.so/api-keys",
	"parallel":   "https://platform.parallel.ai",
	"serpsearch": "https://serpsearch.com/dashboard/api-keys",
	"keenable":   "https://keenable.ai",
	"brave":      "https://api-dashboard.search.brave.com/app/keys",
	"outcrawl":   "https://outcrawl.ai/console/keys",
	"tinyfish":   "https://agent.tinyfish.ai/api-keys",
}

// SignupURL devuelve la URL oficial de registro/claves de la
// plataforma, o "" si no hay una verificada.
func SignupURL(platform string) string {
	if url := SignupURLs[platform]; url != "" {
		return url
	}
	if info, ok := SearchPlatform(platform); ok {
		return info.SignupURL
	}
	return ""
}
