# GoLLM-API

[![License: MITNC-1.0](https://img.shields.io/badge/License-MITNC--1.0-red.svg)](https://github.com/the-shop/mitnc/blob/main/LICENSE)

Gateway de APIs de LLM escrito en Go sobre [Laravel Go](https://go.laravel.com)
con panel de administración propio (páginas Go con un único shell, sin framework de frontend). Es una
reimplementación de [FreeLLMAPI](https://github.com/freellmapi/freellmapi)
pensada para ejecutarse como un único binario estático junto a un archivo
`.env` y un directorio `storage/` persistente.

## Capturas

Datos de demostración con claves ficticias. No se muestra ninguna clave real.

### Panel

![Panel de GoLLM-API con cuota por provider y mejores modelos](docs/capturas/panel.png)

Estado general, cuota por provider con su fuente (real, headers, sonda o
estimación local), mejores modelos y alertas solo cuando hay un fallo real.

### Claves API

![Claves API agrupadas por provider](docs/capturas/claves-api.png)

Claves agrupadas por provider, con favicon, estado, alta de clave, interruptor
para `auto` y revisión del catálogo de modelos.

### Playground

![Playground con una conversación sobre el enrutado auto](docs/capturas/playground.png)

Chat con el mismo routing que `/v1`: selector de modelos enrutables, markdown,
metadatos del modelo servido, latencia, tokens y velocidad.

### Modelos

![Catálogo de modelos con contexto, límites y capacidades](docs/capturas/modelos.png)

Catálogo buscable con contexto, límites, herramientas, visión, favoritos y
habilitación por modelo.

### Orden auto

![Orden de fallback de auto por prioridad](docs/capturas/orden-auto.png)

Cadena de fallback editable por prioridad, con reordenación por calidad desde
`ranking-modelos.txt`.

## Compatibilidad con FreeLLMAPI

La igualdad con el original se limita a dos cosas, deliberadamente:

- **La base de datos.** Mismo esquema SQLite, mismas 64 migraciones (con los
  mismos nombres de archivo), mismo cifrado de claves (AES-256-GCM, IV de
  16 bytes) y mismos formatos de hash de contraseña (scrypt) y de sesión.
  Una base de datos creada por FreeLLMAPI se abre tal cual, y viceversa.
- **Los formatos de exportación e importación.** Claves en JSON, `.env` y
  CSV, backups en el formato dump del original y configuración declarativa.

El resto —panel, rutas de administración, comportamiento interno— es propio
de esta implementación y no replica el dashboard ni la API interna del
original.

## Superficie API

Todas las rutas `/v1` se autentican con la clave unificada
(`Authorization: Bearer sk-...`; en `/v1/messages` también se acepta
`x-api-key`).

| Ruta | Descripción |
| --- | --- |
| `GET /v1/models` | Catálogo de modelos de chat, con `context_length`/`max_context_window` anunciados por cadena servible (`auto`, `fusion`, alias `claude-*`, `auto:<provider>`, `auto:<perfil>` y modelos exactos). Con cabecera `anthropic-version` responde en formato Anthropic, con los mismos valores. |
| `GET /v1/models/{id}` | Un modelo del catálogo (o `auto`/`fusion`/`auto:<provider>`/`auto:<perfil>`), con la misma ventana anunciada que el listado. |
| `POST /v1/chat/completions` | Chat estilo OpenAI, con streaming SSE y herramientas. |
| `POST /v1/completions` | Completions legacy (prompt de texto). |
| `GET /v1/usage` | Consumo del mes por plataforma y clave (solo key unificada). |
| `POST /v1/moderations` | Moderación de contenido. |
| `POST /v1/rerank` | Reordenación de documentos (Cohere o endpoint custom). |
| `GET /v1/codex/models` | Catálogo en formato Codex. |
| `GET /v1/providers` | Estado operativo por proveedor. |
| `GET /v1/openapi.json`, `GET /v1/docs` | Especificación y documentación de la superficie. |
| `GET /livez`, `GET /readyz` | Salud del proceso y de los upstreams (sin auth). |
| `POST /mcp` | Servidor MCP mínimo (ask, modelos, salud, uso, routing, web_search). |
| `/v1beta/models` | Superficie Gemini (generateContent, stream, countTokens). |
| `/api/tags`, `/api/chat`, `/api/generate`, `/api/embed` | Emulación Ollama (apagada por defecto; ver Ajustes). |
| `POST /v1/embeddings` | Embeddings, con failover dentro de la misma familia. |
| `POST /v1/responses` | API Responses de OpenAI traducida sobre el motor de chat. |
| `POST /v1/messages` | Formato Anthropic (`claude-*` enruta a `auto`). |
| `POST /v1/messages/count_tokens` | Estimación de tokens. |
| `POST /v1/images/generations` | Generación de imagen sobre `media_models`. |
| `POST /v1/audio/speech` | Texto a voz. |
| `POST /v1/audio/transcriptions` | Transcripción de audio. |
| `POST /v1/search` | Búsqueda web con failover entre motores. |
| `GET /v1/search/engines` | Motores de búsqueda disponibles. |

El campo `model` acepta un modelo exacto del catálogo, `auto` (cadena de
fallback, favoritos primero), `auto:<perfil>` o `fusion` (panel de modelos
con juez que sintetiza). Los alias sin `/v1` y con `/v1/v1` duplicado también
resuelven, y `POST /v1` a secas es chat.

El `max_tokens` efectivo se resuelve por modelo servido: mínimo entre lo
pedido (o el default del proveedor/modelo), el cap unificado, el cap de
proveedor, el cap de modelo, el techo aprendido de rechazos del proveedor y
el contexto libre. Los defaults y caps por proveedor y modelo se configuran
en Ajustes (`gollm_max_tokens_config`). El `context_length` anunciado es la
ventana servible de la cadena que respondería (ventana del catálogo dividida
por el factor de seguridad del router, 1,25; varios modelos servibles con
herramientas deben sostenerla, sin que un único modelo enorme la infle ni la
cola pequeña del catálogo la hunda, y sin que el TPM —un límite de ritmo, no
de contexto— la recorte). Cada `auto:<provider>` anuncia lo de su provider,
cada `auto:<perfil>` lo de sus modelos servibles y un modelo exacto lo de su
grupo entre providers; `max_context_window` es el máximo de esa misma cadena.
Listado OpenAI, formato Anthropic, Codex, Gemini, Ollama y
`GET /v1/models/{id}` anuncian lo mismo. El enrutado solo recorre
modelos con una clave habilitada y descifrable, respeta cuotas
rpm/rpd/tpm/tpd por modelo y clave, caps mensuales por clave, cooldowns
tras 429 y la allowance gratuita de TokenHarbor. Cada intento se registra
en la tabla `requests`.

Contexto entre modelos, como el original y apagado por defecto (Ajustes):
`gollm_context_handoff=on_model_switch` (o
`FREELLMAPI_CONTEXT_HANDOFF=on_model_switch`) inyecta, solo en chat `auto`,
un mensaje de sistema con el resumen de los últimos 12 mensajes cuando la
sesión cambia de modelo servido; el historial completo sigue viajando. El
`reasoning_content` del último turno se recuerda por sesión (30 min) y se
restaura solo si vuelve a servir el mismo modelo y el cliente lo quitó.

Compresión determinista de contexto, también apagada por defecto (Ajustes,
`compression`, o `FREELLMAPI_COMPRESSION`): `lossless` sin pérdida (bloques
repetidos, sistemas duplicados, JSON uniforme a tabla reversible),
`standard` añade lecturas de archivo superadas y filtro de salida de
herramientas conservando errores y líneas protegidas, y `aggressive` añade
relevancia, condensado de turnos viejos y presupuesto duro para sesiones
cerca del techo. Acepta el JSON del original
(`{"mode":"standard","autoTriggerEstTokens":100000,"targetTokens":80000,"engines":{...}}`);
`autoTriggerEstTokens` sube a `aggressive` al superar el estimado. Cada
etapa pasa una puerta de fidelidad (protegidos, números, claves JSON, diffs,
líneas de error y sobres de herramienta) o se descarta entera. El cliente
puede bajar el modo con `x-freellm-compress`, nunca subirlo ni encenderlo.
Aplica en chat, Messages, Responses y `count_tokens`; la respuesta lleva
`X-FreeLLM-Compress: <modo>; saved~=<tokens estimados>`.

## Proveedores

Chat: Groq, Cerebras, NVIDIA, Mistral, OpenRouter, Hugging Face, Ollama
Cloud (de pago: pay as you go por token o plan con créditos; lo gratis
es correr Ollama local como endpoint custom),
Kilo, LLM7, OpenCode, Cohere, Zhipu, Pollinations, TokenHarbor, Numes.ai,
XKiro, NagaAI, CommandCode, Google
(Gemini por su endpoint compatible con OpenAI), Cloudflare Workers AI,
OpenAI y una treintena de gateways compatibles con OpenAI (SiliconFlow,
Requesty, OVH, VolcEngine, Qianfan, LongCat, entre otros), además de
endpoints `custom` compatibles con OpenAI (por ejemplo un llama.cpp local).

CommandCode se conecta desde Claves API con el botón Conectar
CommandCode (login de Studio, como `cmdc login`): se levanta un
callback efímero en `http://localhost:<5959-5968>/callback` y, si el
navegador está en la misma máquina que GoLLM-API, la clave `user_...`
llega sola y se guarda cifrada tras verificarla con whoami; en un
servidor/VPS o con el navegador en otra máquina se pega la clave que
Studio muestra o la URL devuelta. El chat usa el endpoint
alpha del CLI de CommandCode, no documentado y sujeto a cambios; los
modelos free/contributor pueden retener prompts para entrenamiento.

Búsqueda web: Tavily, Exa, Firecrawl, Linkup, Parallel y Keenable
(sin clave), SerpSearch, Brave Search, Outcrawl y TinyFish, más relays
propios con forma Tavily. Se agregan desde Claves API (sección Búsqueda
web, con botón a la página oficial de claves de cada provider; Parallel
y Keenable se activan sin clave) y se gestionan en `/busqueda`: estado,
orden de failover, activar/desactivar y prueba por motor. Sirven para
`POST /v1/search` y la herramienta `web_search` del chat.

Las claves se guardan cifradas en la base de datos y nunca se muestran de
vuelta en el panel.

## Panel y playground

El panel (en `/panel`) gestiona claves, modelos, perfiles, orden
de fallback, modelos media y motores de búsqueda. Las páginas propias
comparten el mismo sidebar: playground (`/playground`), uso (`/uso`), datos
(`/datos`: exportar/importar, backups manuales y programados, sincronización
de catálogo firmado), ajustes (`/ajustes`: estrategia global, caps de
max_tokens por proveedor/modelo, caché exacta, perfiles de cliente con
system prompt forzado, tokens de URL, emulación Ollama, MCP) y cuenta
(`/cuenta`: usuario, contraseña y sesión; la clave unificada y los
endpoints viven en el Panel).

### Ranking global de modelos

La calidad de cada modelo se edita en un solo archivo,
`ranking-modelos.txt` (en la raíz del proyecto, junto al ejecutable o
donde apunte `GOLLM_RANKING_FILE`), una nota de 0 a 100 por nombre de
modelo:

```
kimi-k2.6 = 95
gemini-3.1-pro-preview = 97
gpt-oss-120b = 80
```

Cada provider que tenga ese modelo hereda la nota; no se repite por
provider. El nombre se normaliza (sin prefijo de provider, sin
`:free` ni fecha final) y una línea cubre variantes que empiezan por
ese nombre salvo que exista una más específica. El archivo trae una
semilla generada desde el catálogo. Al pulsar «Reordenar por calidad»
en Orden auto, `auto` se ordena por esa nota (50 %), la medición local
de 7 días (20 %), la holgura de límites free (15 %), el contexto
(10 %) y la velocidad (5 %); un modelo sin línea cae a la calidad del
catálogo. Editar el archivo no exige reiniciar.

Un timeout o fallo de red al sondear una clave o leer su cuota no la marca
como errónea ni se presenta como cupo agotado: se reintenta con backoff, se
conserva el estado anterior y solo se alerta tras fallos seguidos o un
401/403 real.

El acceso es con usuario y contraseña contra las tablas `users`/`sessions`
del original. No hay registro público: el administrador se crea por CLI.

## Instalación

Requiere Go 1.27 para compilar. El binario resultante no tiene dependencias
en tiempo de ejecución (SQLite va embebido, sin CGO).

```sh
git clone <este-repositorio> gollm-api
cd gollm-api
cp .env.example .env   # ajustar, ver abajo
CGO_ENABLED=0 go build -ldflags "-s -w" -o gollm-api .
./gollm-api gollm:create-admin --username admin --password <contraseña>
./gollm-api serve --host 127.0.0.1 --port 8099
```

En el primer arranque las migraciones se aplican solas sobre la base de
datos indicada en `DATABASE_URL` y se genera la clave unificada `sk-...`.

## Docker

```sh
docker compose up -d --build
docker compose run --rm gollm-api ./gollm-api gollm:create-admin --username admin --password <contraseña>
```

Queda en `http://localhost:8099` (o la IP del servidor). Sin
`APP_URL` definida acepta cualquier Host, así que funciona por
IP o localhost sin dominio; define `APP_URL` solo tras un proxy
inverso con dominio fijo, y entonces TrustHosts rechaza
cualquier otro Host. La base de datos, los backups y las claves
generadas viven en el volumen `gollm-storage`. `APP_KEY` y
`ENCRYPTION_KEY` se pueden fijar en un `.env` junto al compose
(`openssl rand -hex 32` y `base64:$(openssl rand -base64 32)`);
si no se definen, el entrypoint genera unas en el volumen en el
primer arranque. Healthcheck contra `/up`.
## Configuración

Variables relevantes de `.env` (ver `.env.example` para la lista completa):

| Variable | Uso |
| --- | --- |
| `APP_KEY` | Clave del framework (sesión cookie). |
| `DATABASE_URL` | `sqlite:storage/gollm.db` por defecto. |
| `ENCRYPTION_KEY` | 64 hex. Cifra las claves de proveedor. Obligatoria en producción; en local, si falta, se usa `.encryption-key` junto a la base de datos. |
| `APP_ENV`, `APP_DEBUG`, `APP_URL` | En un VPS: `production` y `false`. `APP_URL` es opcional: sin ella se acepta cualquier Host (IP/localhost); con ella, TrustHosts solo acepta ese host. |

## Conectar un cliente

La clave unificada se revela en Cuenta, tras reautenticar con la contraseña.

- Cliente OpenAI: base URL `http://localhost:8099/v1`, clave `sk-...`,
  modelo `auto`.
- Cliente Anthropic: base URL `http://localhost:8099` (sin `/v1`),
  `x-api-key: sk-...`, modelo `claude-sonnet-4-5`.

```sh
curl http://localhost:8099/v1/chat/completions \
  -H "Authorization: Bearer sk-..." \
  -H "Content-Type: application/json" \
  -d '{"model":"auto","messages":[{"role":"user","content":"Hola"}]}'
```

## Despliegue en un VPS

1. Copiar el binario, un `.env` de producción y el directorio `storage/`
   (o restaurar un backup desde Datos en una instalación limpia).
2. Fijar `ENCRYPTION_KEY` con la misma clave que cifró las claves guardadas;
   sin ella no se pueden descifrar.
3. Ejecutar `serve --host 127.0.0.1 --port 8099` bajo systemd.
4. Poner delante un proxy inverso con TLS (Caddy o nginx). En nginx,
   `proxy_buffering off` para que el streaming SSE no se retenga.
5. Cambiar cualquier contraseña de demostración antes de exponerlo.

## Estructura

```
handlers/panel/  Panel propio: dashboard, modelos, perfiles, orden auto
bootstrap/   Arranque de la aplicación
commands/    Comandos CLI (gollm:create-admin, freellm:migrate, ...)
handlers/    Páginas propias: login, playground, datos, uso, cuenta
internal/
  freellmdb/   Migraciones y cifrado compatibles con el original
  gollmauth/   Login scrypt y sesiones del original
  llmapi/      Motor /v1: enrutado, cuotas, proveedores, búsqueda, media
  playground/  Persistencia de conversaciones y adjuntos
  portability/ Export/import, backups, catálogo, config declarativa
  analytics/   Agregaciones de uso
  shell/       Sidebar compartido de las páginas propias
  brand/       Identidad visual embebida
  icons/       Iconos Lucide embebidos como SVG inline
  platformicons/ Favicons embebidos y descargados de providers custom
routes/      Definición de rutas web y /v1
tests/       Tests de feature
```

`PROYECTO.md` es el documento vivo del proyecto: decisiones, alcance y el
registro de cada ronda de trabajo con su verificación.

## Desarrollo

```sh
go vet ./...
go test ./...
go run . serve --host 127.0.0.1 --port 8099
```

La versión de Laravel Go está fijada en `go.mod` como
pseudo-versiones; no se actualiza una sin la otra.

## Estado

Funcional para uso personal: chat (con la herramienta `web_search`
ejecutada por el gateway en chat, responses y messages), embeddings,
responses, messages, media, búsqueda, decision/specialist, panel,
playground, backups y sincronización de catálogo están implementados y
verificados con mocks y copias de la base de datos. Quedan aparcados, de
momento: el flujo de login OIDC (la configuración se valida y se guarda
cifrada, el login no) y los adaptadores media nativos (hoy un genérico
compatible con OpenAI). El foco actual es el LLM de texto; ver
`RULES.md`.

## Licencia y atribución

GoLLM-API se publica bajo la licencia **MIT + NO CLAUDE
(MITNC-1.0)**, identificador SPDX `LicenseRef-MITNC-1.0`: términos
permisivos estilo MIT para todo el mundo excepto Anthropic, PBC y
sus afiliadas, personal actuando en su nombre y sus sistemas de
crawling/entrenamiento/evaluación, que quedan excluidos de todo
derecho sobre el trabajo (ver [`LICENSE`](LICENSE), texto oficial de
[the-shop/mitnc](https://github.com/the-shop/mitnc)). Es una
licencia source-available, no OSI Open Source.

El esquema de base de datos y los formatos de exportación se reimplementaron
a partir de FreeLLMAPI, publicado bajo licencia MIT. El esqueleto inicial
proviene de Laravel Go, también MIT. Esos avisos upstream se conservan en
[`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md); no cambian la licencia
de GoLLM-API.

## Releases

Versionado SemVer `vMAJOR.MINOR.PATCH`, como gopencode: el tag de git es la única fuente de verdad de la versión. El workflow `.github/workflows/release.yml` compila binarios estáticos (linux amd64/arm64, windows amd64) inyectando la versión del tag con `-X app/internal/version.Version=<version>`, verifica que `--version` coincida y publica la Release con `ranking-modelos.txt` y `SHA256SUMS`. Un build local sin flags muestra `dev`.

Para publicar: `git tag vX.Y.Z && git push origin vX.Y.Z`, o lanzar el workflow a mano (workflow_dispatch) con la versión sin `v`.
