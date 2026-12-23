# gollm-api — Documento del proyecto

> Versión de FreeLLMAPI escrita 100% en Go sobre **Laravel Go oficial**
> (`go.laravel.com`), con **Halogen** (https://halogenhq.dev/) para el dashboard.
> Todo el trabajo vive en la ThinkPad, en `C:\Users\Admin\Desktop\gollm-api`,
> y se opera por su MCP. Nada del proyecto vive fuera de esta máquina.

Fecha de definición: 2026-12-18. Estado: esqueleto descargado, sin código propio aún.

## 1. Qué es

Un gateway self-hosted, compatible con la API de OpenAI, que agrega los
free tiers de muchos proveedores LLM detrás de un solo endpoint `/v1`:

- El cliente apunta cualquier SDK OpenAI a `http://localhost:<puerto>/v1`
  con un único token propio (`gollm-...`) y deja de saber qué proveedor responde.
- Un router elige el mejor modelo disponible por petición y hace **failover
  automático** cuando un proveedor devuelve 429, 5xx o timeout, con cooldown
  por key y rotación de keys.
- Tracking de cuota por `(proveedor, modelo, key)`: RPM, RPD, TPM, TPD,
  para no pasarse de los límites gratuitos de cada proveedor.
- Las API keys de los proveedores se guardan **cifradas (AES-256-GCM)** en la
  base de datos y solo se descifran en memoria al momento de la petición.
- Dashboard de administración con **Halogen**, declarado en código Go tipado
  y protegido por policies.

Es una herramienta de uso personal / experimentación: los free tiers cambian
de modelos y límites sin aviso, no hay SLA y ninguna cuota se promete.

Referencia de comportamiento: FreeLLMAPI (https://github.com/tashfeenahmed/freellmapi).
Se reimplementa el concepto en Go; no se copia su código.

## 2. Reglas del proyecto

1. **100% Go en código propio.** Backend, lógica, CLI y declaración del panel
   en Go. Sin Inertia, React ni TypeScript propios: el starter oficial los
   trae y se retiran. La única excepción es el renderer React **precompilado**
   de Halogen (`halogenhq.dev/halogen/react`), que es una dependencia, no
   código del proyecto, y no requiere build de frontend.
2. **Sin CLI de Laravel.** El esqueleto se baja directo de GitHub
   (`laravel/go`); los comandos se corren con `go run . <comando>`.
3. **Binario 100% estático** (decisión del dueño, 2026-12-18):
   `CGO_ENABLED=0 go build -ldflags='-s -w'`, sin dependencias de runtime
   ni librerías del sistema. Solo lo acompañan `storage/` (SQLite) y `.env`.
   Verificado: el driver SQLite de Laravel Go v0.4.0
   (`go.laravel.com/db/sqlite`) usa `modernc.org/sqlite`, Go puro sin cgo,
   así que el binario estático no se rompe por la base de datos.
4. **Versiones fijadas.** Laravel Go y Halogen son beta 0.x: cada minor puede
   romper APIs. Halogen y Laravel Go avanzan en la misma minor
   (Halogen 0.4 ↔ `go.laravel.com v0.4.0`). No se actualiza una minor sin
   leer las guías de upgrade de ambos.
5. **Preguntar antes de decidir.** Cualquier decisión de alcance, proveedores,
   base de datos o despliegue se pregunta al dueño antes de implementarla.

## 3. Estado verificado al crear la carpeta (2026-12-18)

- Esqueleto clonado directo de https://github.com/laravel/go (rama `0.x`,
  commit `595768d`), sin usar el CLI de Laravel. El remoto quedó renombrado
  a `upstream` para no confundirlo con el repo propio.
- `go.mod`: módulo `app`, Go 1.27, **`go.laravel.com v0.4.0`** — coincide con
  la minor que exige Halogen 0.4.
- ThinkPad: Go 1.27.4, git 2.54, Node v26.5.0. El CLI de Laravel no está
  instalado y no se usará.
- El esqueleto trae driver Postgres, Inertia y frontend React/TS: todo eso
  se ajusta en la Fase 0 (ver §8) según las decisiones de §9.
- Halogen para Go aún no tiene release etiquetado (paridad Go en curso):
  se instala desde `main` y queda fijado por pseudo-versión en `go.mod`/`go.sum`
  (`go get halogenhq.dev/halogen/console@main`, según su guía de instalación
  para Go). Su API puede cambiar entre minors: se verifica contra el código
  del módulo y la documentación `main` de Halogen, no de memoria.

## 4. La skill de Laravel Go (referencia, no verdad de API)

El dueño aportó una skill de Laravel Go verificada en una app real, fijada a
`go.laravel.com v0.2.0` + Go 1.27. Queda por detrás de la línea actual (0.4),
así que se usa como **patrones y pitfalls**, y cada API se confirma en el
código del módulo instalado. Lecciones que aplican a este proyecto:

- Migraciones registradas **a mano** en `database/migrations/migrations.go`;
  no hay autodescubrimiento.
- `model.Create` infiere la tabla desde el struct: declarar `TableName()`
  cuando no coincida, o el INSERT va a otra tabla sin error de compilación.
- Las rutas de API necesitan **exención CSRF**
  (`middleware.ValidateCSRFToken{Except: [...]}`) o un cliente real recibe
  **419**. El panel sí lleva CSRF.
- `m.Replace` empareja middleware **por tipo**: para sustituir `TrustHosts`
  hay que pasar el tipo del framework y validar hosts en middleware propio.
- `r.PathInt` devuelve `(int64, error)`; la query se lee con
  `r.URL.Query().Get(...)` (no existe `r.QueryValue`).
- Sesión + bcrypt para el admin, cookie HttpOnly, límite de intentos de
  login propio por IP.
- Comandos CLI: struct con `Name()/Description()/Run(...)`, argumentos con
  `Arguments()`, registro en `commands.All`, tareas en `commands.Schedule`.
- Pruebas feature con el cliente de pruebas del framework **más** HTTP crudo
  o navegador real para CSRF, cookies y streaming (el cliente de pruebas no
  reproduce todo).
- Timeout por petición (~30 s en v0.2.0): **verificar en 0.4**, porque un
  streaming LLM largo puede chocar con él. Laravel Go es un `http.Handler`
  sobre `net/http`, así que si el framework corta, el handler `/v1` se monta
  como handler estándar vía adaptadores. Es el punto central del spike.
- Despliegue: binario estático `CGO_ENABLED=0`, `storage/` persistente,
  backups de SQLite con `VACUUM INTO`, assets propios con hash en el nombre.

## 5. Arquitectura propuesta

```
gollm-api/
  main.go                  arranque (go run . serve / migrate / ...)
  bootstrap/app.go         wiring: rutas, middleware, drivers, Halogen
  routes/
    api.go                 /v1/* (sin CSRF, auth por token)
    web.go                 panel Halogen + login
  handlers/                handlers delgados (HTTP -> servicios)
  models/                  structs + consultas (User, Provider, ...)
  internal/
    llm/                   tipos OpenAI, normalización petición/respuesta
    providers/             interfaz Provider + adaptadores por proveedor
    router/                scoring, estrategias, cadena de failover
    ratelimit/             ledger RPM/RPD/TPM/TPD + cooldowns
    catalog/               catálogo de modelos/endpoints y su sync
    crypto/                AES-256-GCM de keys, hash de tokens
    usage/                 registro de uso (sin prompts por defecto)
  panel/                   recursos Halogen (declaración en Go)
  database/migrations/     migraciones registradas a mano
  commands/                CLI propia (catalog:sync, keys:check, ...)
  tests/feature/           pruebas feature
  storage/                 SQLite + archivos (persistente, fuera del binario)
```

### Flujo de una petición `POST /v1/chat/completions`

1. Auth: token `gollm-...` contra su hash en BD; scopes y expiración.
2. Validar y normalizar la petición (mensajes, tools, `response_format`...).
3. Resolver el modelo pedido: concreto, alias, `auto`, `auto:<perfil>`.
4. Candidatos = endpoints que cumplen capacidad (tools/visión/contexto),
   con cuota disponible y sin cooldown; ordenados por score
   (salud, latencia, cuota restante, capacidad).
5. Intentos con timeout por proveedor y presupuesto total de tiempo.
   Failover solo en errores reintentables (429, 5xx, timeout, red);
   nunca en un 400 de validación. En streaming no se reintenta después
   del primer token enviado al cliente.
6. Registrar uso: proveedor/modelo/key, tokens, latencia, resultado.
   Actualizar contadores y, si hubo 429, aprender el límite reportado
   y poner la key en cooldown.
7. Si todo falla: error en formato OpenAI con el detalle de intentos.

### Superficie API por fases

- MVP: `POST /v1/chat/completions` (streaming SSE + tool calling),
  `GET /v1/models`.
- Después: `POST /v1/responses` (lo que pide Codex CLI),
  `POST /v1/embeddings` (failover **solo** entre el mismo modelo),
  superficie Anthropic `POST /v1/messages` (Claude Code),
  imágenes/audio si se decide.

## 6. Modelo de datos (borrador)

- `users` — admin del panel (sesión Laravel Go).
- `providers` — proveedor, tipo de adaptador, base URL, activo.
- `provider_keys` — ciphertext + nonce + últimos 4 caracteres, estado,
  cooldown hasta. El valor nunca se muestra en el panel (write-only).
- `model_families` / `model_endpoints` — modelo lógico y cada
  `(proveedor, modelo)` concreto con capacidades, contexto y límites.
- `routing_profiles` / `profile_entries` — cadenas ordenadas con nombre
  (p. ej. `coding`, `vision`), seleccionables con `auto:<perfil>`.
- `api_tokens` — token del cliente: hash, nombre, scopes, expiración,
  último uso. El valor solo se muestra al crearlo.
- `usage_events` — un registro por intento (sin prompt por defecto),
  retención configurable (p. ej. 90 días).
- `rate_counters`, `cooldowns` — estado del ledger de cuotas.
- `catalog_syncs`, `audit_logs` — sincronizaciones y auditoría del panel.

Base de datos: **SQLite rápido** (decisión del dueño, 2026-12-18; sin
Postgres). Driver `go.laravel.com/db/sqlite` (Go puro, sin cgo, compatible
con el binario estático) y afinado para velocidad:

- `journal_mode=WAL`, `synchronous=NORMAL`, `busy_timeout` generoso,
  `cache_size` amplio, `mmap_size`, `temp_store=MEMORY`,
  `foreign_keys=ON`.
- Ledger de cuotas con **ventanas en memoria** para el camino caliente
  (chequeos RPM/RPD/TPM/TPD sin tocar disco) y SQLite como registro
  durable, igual que hace el original.
- Escrituras de uso en lote / cola de un solo escritor; lecturas del
  panel por WAL sin bloquear al router.
- Índices en `(platform, model_id, key_id, created_at)` y retención con
  agregados por hora para que las tablas de uso no crezcan sin control.

## 7. Dashboard con Halogen

Recursos declarados en Go, cada uno con su policy:

- **Providers** y **ProviderKeys** (secreto write-only, probar key con acción).
- **Models/Endpoints** con capacidades y límites; activar/desactivar.
- **RoutingProfiles** con su cadena ordenada.
- **ApiTokens** (crear/revocar; el valor se ve una sola vez).
- **UsageLogs** solo lectura: tablas con búsqueda/filtros en SQL,
  widgets de consumo, latencia y fallos por proveedor.
- **Users** y acceso al panel por policy.

Halogen aporta tablas, formularios validados en servidor, acciones con
policy, dashboard/widgets y exports, sin escribir frontend propio.

## 8. Fases

- **Fase 0 — Spike (antes de construir):** fijar Halogen `@main` +
  Laravel Go v0.4.0, panel vacío que bootea y deja entrar, SQLite
  funcionando, y streaming SSE de más de 60 s sin corte. Si algo de esto
  falla, se decide el ajuste antes de seguir.
- **Fase 1 — MVP:** chat completions + models + streaming + tools,
  adaptador genérico OpenAI-compatible y los primeros proveedores que
  se decidan, keys cifradas, token único, failover con cooldown,
  panel Halogen CRUD, uso básico, binario único.
- **Fase 2:** Responses API, embeddings, perfiles de routing, scoring,
  sync de catálogo, superficie Anthropic.
- **Fase 3 (si se pide):** imágenes/audio, multiusuario con cuotas por
  token, instaladores.

Criterios de aceptación verificables (MVP): un 429 del primer proveedor
responde desde el segundo sin que el cliente lo note; el streaming llega
token a token; un tool call hace round-trip; ninguna key aparece en logs,
panel ni respuestas; `/v1` no devuelve 419 y el panel sí exige CSRF;
todo corre desde un solo binario.

## 9. Decisiones abiertas (preguntar al dueño)

1. ~~Base de datos~~ **Resuelta:** SQLite rápido + binario 100% estático.
2. **Proveedores del MVP:** p. ej. genérico OpenAI-compatible + Groq +
   Gemini + OpenRouter, u otra lista.
3. **Alcance:** uso personal local (recomendado para empezar) o multiusuario.
4. **Git:** el clon conserva el historial de `laravel/go` con remoto
   `upstream`. ¿Se borra `.git` y se inicia repo propio, o se conserva
   para traer actualizaciones del esqueleto?
5. **Puerto y nombre del binario** para uso diario.

## 10. Seguridad

- Keys de proveedores cifradas AES-256-GCM; clave maestra en `.env`,
  nunca en el repo. Rotación prevista.
- Tokens del cliente guardados como hash; comparación en tiempo constante.
- Endpoints custom (Ollama/llama.cpp locales): validar esquema y destino
  contra SSRF; permitir red local solo en modo explícito.
- Límites de tamaño de cuerpo, timeouts por proveedor y totales,
  CORS configurable, admin solo con sesión + policy.
- Sin prompts en logs por defecto; el uso guarda metadatos, no contenido.

## Fuentes

- Halogen: https://halogenhq.dev/ y su política de versiones
  (Halogen 0.4 ↔ Laravel Go v0.4.0; módulo Go sin release, sigue `main`).
- Laravel Go oficial: https://laravel.com/go/docs/main/installation
  y el esqueleto https://github.com/laravel/go (descargado directo,
  sin CLI).
- Referencia de concepto: https://github.com/tashfeenahmed/freellmapi
- Skill de Laravel Go aportada por el dueño (v0.2.0): patrones y pitfalls.


## 11. Compatibilidad con el FreeLLMAPI original (análisis 2026-12-18)

Pregunta del dueño: ¿es viable mantener la estructura de base de datos y
todo, para ser compatible con el original? Respuesta: **sí, por niveles**,
y el nivel se decide antes de la Fase 1 porque condiciona el esquema.

El original ya es SQLite (`server/data/freeapi.db`, configurable con
`FREEAPI_DB_PATH`), con más de 20 tablas definidas por migraciones
TypeScript en `server/src/db/migrations/` y una tabla `migrations` que
registra las aplicadas. Tablas conocidas: `models`, `embedding_models`,
`media_models`, `quirks`, `quirk_targets`, `api_keys`, `users`, `sessions`,
`client_profiles`, `requests`, `request_attempts`, `request_hourly`,
`response_cache`, `rate_limit_usage`, `rate_limit_cooldowns`, `backups`,
ajustes y perfiles de routing. Las keys van cifradas AES-256-GCM con
`ENCRYPTION_KEY` (64 hex) o archivo `.encryption-key` junto a la BD;
el formato exacto (IV, tag, codificación) se verifica en el código fuente
en un commit fijado, porque las fuentes secundarias se contradicen.

### Nivel A — Compatibilidad de API (recomendado como base)

Misma superficie `/v1` (chat, responses, messages, models, embeddings),
mismo token unificado `freellmapi-...`, mismos nombres de modelo y
`auto`/`auto:<perfil>`, mismos encabezados de respuesta. Esquema propio
en SQLite. Es lo que los clientes notan; coste bajo.

### Nivel B — Compatibilidad de base de datos (viable, coste medio)

Abrir el mismo `freeapi.db` del original y trabajar sobre sus tablas:
mismos nombres/columnas, misma tabla `migrations` con los mismos nombres
de migración, mismo cifrado de keys con la misma `ENCRYPTION_KEY`,
mismos ajustes y perfiles. Permite migrar una instalación existente
cambiando solo el binario, y volver atrás.

Condiciones y fricciones conocidas:

- **Colisión de tablas del framework:** el esqueleto Laravel Go trae
  migraciones `users`, `sessions`, `cache`, `jobs` y el original ya tiene
  `users` y `sessions` con otras columnas. Solución: no usar las
  migraciones del esqueleto tal cual; mapear los modelos a las tablas del
  original (`TableName()`) y crear las tablas extra del framework con
  prefijo propio (p. ej. `gollm_jobs`, `gollm_cache`) o adaptar columnas.
- **Migraciones:** las del original son TypeScript; en Go se reescriben
  como migraciones equivalentes que producen el mismo esquema y registran
  los mismos nombres, para que una BD creada por uno arranque en el otro.
  El catálogo semilla de modelos también hay que reproducirlo o importarlo.
- **Auth del panel:** el original usa su propio login/sesión; con Halogen
  el panel es otro, así que la compatibilidad de BD no implica reusar su
  dashboard React ni sus rutas `/api/*` de administración, salvo que se
  implementen también (Nivel C).
- **Deriva del upstream:** el original cambia esquema y catálogo seguido
  (decenas de proveedores, sync firmado de catálogo). Mantener el Nivel B
  exige fijar una versión/commit de referencia y seguir sus migraciones;
  es un compromiso de mantenimiento, no un trabajo de una vez.

### Nivel C — Drop-in total (viable, coste alto)

Nivel B + rutas `/api/*` de administración compatibles + mismo
comportamiento de router/estrategias/quirks + sync de catálogo. En la
práctica, un clon fiel: posible, pero convierte el proyecto en seguir al
upstream función a función.

### Decisión: Nivel B (dueño, 2026-12-18)

Se mantiene la misma base de datos que el original. Referencia clonada en
la ThinkPad, fuera de este repo, en
`C:\Users\Admin\Desktop\freellmapi-referencia` (shallow, commit fijado
`c40b958` — "Keep digits in Cloudflare Workers AI answers (#2480)").
De ese commit se verificó directamente en su código:

- **64 migraciones** TypeScript en `server/src/db/migrations/`, desde
  `20260101_000000_legacy_baseline` hasta
  `20261216_000001_tombstone_catalog_ack`.
- **40 tablas** creadas por esas migraciones: `models`, `api_keys`,
  `requests`, `rate_limit_usage`, `rate_limit_cooldowns`,
  `fallback_config`, `profiles`, `profile_models`, `settings`, `users`,
  `sessions`, `provider_quota_state`, `provider_quota_observations`,
  `embedding_models`, `media_models`, `quirks`, `quirk_targets`,
  `catalog_model_tombstones`, `model_overrides`, `request_hourly`,
  `request_attempts`, `url_tokens`, `client_profiles`,
  `custom_model_tombstones`, `playground_conversations`, `server_logs`,
  `backups`, `idempotency_claims`, `response_cache`, `key_monthly_usage`,
  `model_probe_status`, `search_requests`, `decision_requests`,
  `cloudflare_neuron_usage`, `model_monthly_usage`,
  `user_oidc_identities`, `model_egress`, `playground_attachments`
  (más tablas temporales de rebuild y la tabla `migrations` del runner).
  El modelo de datos de §6 queda **sustituido** por este esquema: no se
  inventan tablas paralelas para lo que el original ya modela.
- **Cifrado exacto** (`server/src/lib/crypto.ts`): AES-256-GCM, clave de
  32 bytes en hex (64 caracteres) desde `ENCRYPTION_KEY` o, fuera de
  producción, archivo `.encryption-key` junto a la BD; IV aleatorio de
  **16 bytes** por secreto; ciphertext, IV y tag de 16 bytes guardados
  en **hex** en columnas separadas (`encrypted_key`, `iv`, `auth_tag`).
  En Go exige `cipher.NewGCMWithNonceSize(block, 16)` (el nonce estándar
  de Go es 12). Fingerprint de clave: `sha256:` + primeros 16 hex del
  SHA-256 de la clave. Replicable al 100%: una BD del original abre en
  gollm-api con la misma clave, y viceversa.
- Licencia del original: MIT. El esquema y los formatos se reimplementan
  en Go dejando constancia de la referencia; no se copia código TypeScript.

Trabajo que esto implica en Fase 0/1: reexpresar las 64 migraciones en Go
con los mismos nombres y el mismo esquema resultante (verificable
comparando `sqlite_master` contra una BD creada por el original), sembrar
el catálogo igual, y resolver la colisión `users`/`sessions` del
esqueleto Laravel Go mapeando a las tablas del original y prefijando las
tablas extra del framework.
## 12. Fase 0 — resultados (2026-12-18, ThinkPad)

Spike ejecutado y verificado en vivo, todo en
`C:\Users\Admin\Desktop\gollm-api`:

- **Versiones fijadas**: Halogen `v0.0.0-20261219022427-3ae0985a7637`
  (main, pseudo-versión) arrastró Laravel Go a
  `v0.4.1-0.20261217164652-b0e5362cfb23`. Quedan pineadas en
  `go.mod`/`go.sum`; no actualizar una sin la otra.
- **SQLite**: driver `go.laravel.com/db/sqlite` (modernc, Go puro);
  `DATABASE_URL=sqlite:storage/freeapi.db`. El driver ya activa WAL,
  foreign keys, busy_timeout 5 s y transacciones de escritura inmediatas.
  Migraciones del esqueleto corrieron (users/sessions/cache/jobs) — BD de
  spike desechable; el esquema Nivel B las sustituye en Fase 1.
- **Sin Inertia**: middleware Inertia retirado, `/` redirige a `/admin`.
  Los archivos `resources/js|css` del esqueleto quedan sin uso, pendientes
  de borrado con OK del dueño.
- **Panel Halogen**: `halogen:install` generó `admin/panel.go` +
  `admin/panel_test.go`; `TestThePanelBoots` pasa. Usuario de spike:
  `admin@gollm.local` (clave temporal de spike, cambiar). Verificado con
  el binario: `/up` 200, `/` 302→`/admin`, `/admin` 302→`/admin/login`,
  `/admin/login` 200.
- **SSE > 60 s**: endpoint temporal `GET /spike/stream`
  (`handlers/spike`, `route.Timeout(5m)`, `web.StreamEvents`) emitió 13
  ticks cada 5 s + `[DONE]`, 200, sin corte a los 60 s. Quirk: el
  framework añade un evento final `update` con `</stream>`; tenerlo en
  cuenta al escribir el streaming de `/v1` (quizá `web.Stream` crudo).
- **Binario estático**: `CGO_ENABLED=0 go build -ldflags "-s -w"` →
  `storage/gollm-api.exe`, 67.7 MB (renderer de Halogen embebido).
  Servido en `127.0.0.1:8099` para la verificación y detenido después.
- **Operación MCP**: comandos >~100 s pegan en el timeout 524 de
  Cloudflare del MCP de la ThinkPad; usar `.bat` con redirección a log
  en `storage/` y revisar el log (quedan `phase0-*.bat` de referencia).
  Las comillas en comandos `cmd` vía MCP se mutilan: meter lo complejo
  en `.bat` escritos con `write_file` (campo `data`).

Pendiente de decisión del dueño: proveedores del MVP, alcance
personal/multiusuario, historial git (¿repo propio o seguir sobre el
clon de `laravel/go`?), puerto y nombre del binario, borrado del
frontend del esqueleto.


## 13. Fase 1 — migraciones Nivel B portadas a Go (2026-12-18, ThinkPad)

Las 64 migraciones del original (commit fijado `c40b958`, MIT) están
portadas a Go en `internal/freellmdb/` (15 archivos, ~233 KB), con el
baseline legado completo (seed + V1-V25 + embeddings/media/quirks +
pricing + unified key + perfiles) y `model-pricing.ts`. Comando:
`go run . freellm:migrate [--db ruta] [--status] [--limit n]`
(ruta por defecto: `FREEAPI_DB_PATH`, si no `DATABASE_URL`, si no
`storage/freeapi.db`).

Diseño:

- **Runner propio**, réplica del original
  (`server/src/db/migrate/runner.ts`): tabla `migrations`
  (id/filename/applied_at, SQL idéntico), filenames exactos con sufijo
  `.ts`, orden exacto de `DEFAULT_MIGRATIONS` (= orden de filename; una
  entrada, `20261028_000001`, va como literal en defaults.ts), cada
  migración + su registro en una transacción, idempotente. No se usa el
  migrador de Laravel Go: su tabla `migrations` (id/migration/batch)
  colisiona en nombre con esquema incompatible.
- **Solo `up()`**. Los `down()` no se portaron: varios son lossy o
  irreversibles por diseño (el baseline lanza error) y nada en
  gollm-api hace rollback todavía. Documentado en el paquete; no se
  finge reversibilidad.
- **Crypto** (`crypto.go`): AES-256-GCM, clave hex 64 desde
  `ENCRYPTION_KEY` o `.encryption-key` junto a la BD (con migración de
  la fila legacy de `settings`), IV 16 bytes
  (`NewGCMWithNonceSize(block, 16)`), hex en
  `encrypted_key`/`iv`/`auth_tag`. Vector de Node verificado en test.
- Transacciones anidadas del original (`db.transaction` dentro de una
  migración) se omiten: la migración ya corre dentro de una transacción.
  `PRAGMA foreign_keys` dentro de transacción es no-op en SQLite; se
  portó tal cual donde aparecía.

Verificación en vivo (BDs en `storage/`, sin tocar la BD spike
`freeapi.db` ni el clon de referencia):

- BD de referencia creada corriendo las migraciones **originales**
  (Node 26 type-stripping + loader `.js`->`.ts` + shim `Db` sobre
  `node:sqlite` con savepoints; scripts `storage/run-original-migrations.mjs`,
  `ts-loader.mjs`): 64 aplicadas.
- BD fresca con el port Go (`storage/freellm-fresh.db`): 64 aplicadas.
  **Diff contra la referencia: schema idéntico** (`sqlite_master`
  completo: 40 tablas incl. `migrations`+`sqlite_sequence`, 63 índices,
  4 triggers) **y datos idénticos** fila a fila enmascarando solo
  valores volátiles (applied_at, unified_api_key, timestamps de
  seed). Conteos: models 108, fallback_config 108, profile_models 108,
  embedding_models 10, quirks 11, quirk_targets 13, settings 12,
  profiles 1. Dumps: `storage/schema-reference.txt`,
  `storage/schema-fresh.txt`.
- Idempotencia: segunda corrida = "Nothing to migrate", 64/64.
- Reanudación: `--limit 20`, filas dummy en `api_keys`/`settings`,
  corrida completa aplica las 44 restantes y preserva las dummy.
- Cruce: el runner original sobre la BD creada por Go = no-op (64), y
  el runner Go sobre la BD creada por el original = no-op. Las BDs son
  intercambiables.
- `go vet` limpio, `go test ./internal/freellmdb/... ./commands/... ./admin/...`
  OK, binario estático `CGO_ENABLED=0` OK (68.0 MB).

Huecos conocidos:

- `down()` no portado (arriba).
- Colisión `users`/`sessions` con el esqueleto Laravel Go sigue
  abierta: las migraciones del esqueleto y el auth de Halogen aún no se
  recablearon a las tablas del original (`SESSION_TABLE=gollm_sessions`
  es la salida investigada para sesiones). No correr `freellm:migrate`
  sobre la BD spike del esqueleto hasta resolverlo.
- El catálogo sembrado es el del commit fijado; en el original los
  datos de modelos post-V25 llegan por catalog-sync (firmado, con
  retraso para instalaciones free), no por migraciones. Sincronizar el
  catálogo vivo queda fuera de esta fase.
- `storage/.encryption-key` se generó durante la verificación (clave
  dev junto a las BDs de prueba); las BDs de prueba en `storage/`
  (freellm-*.db) son desechables.
- Sin commit: la decisión de historial git sigue abierta.

## 14. Alcance confirmado por el dueño (2026-12-18)

- **Igual al original solo en dos cosas**: (1) la base de datos
  (esquema, datos, cifrado, migraciones — Nivel B, ya verificado en §13)
  y (2) el formato de lo exportado/importado: export de keys
  (json|env|csv, con reauth) e import (archivo multipart, preview,
  import-selected) y backups (descarga/restauración) deben ser
  intercambiables con el original.
- **Todo lo demás es Laravel Go + Halogen**, a la manera del framework:
  no se replica el dashboard React del original, ni sus rutas admin
  /api/*, ni su comportamiento interno exacto de router/quirks más allá
  de lo que la BD y los formatos exigen.
- **Inicio de sesión con sesión para protegerlo, pensado para VPS**:
  el panel y la administración quedan tras login; el binario estático
  se despliega en un VPS (reverse proxy/TLS delante, ENCRYPTION_KEY y
  APP_KEY por entorno, storage persistente). Para no romper la igualdad
  de BD, el login usa las tablas del original: users (email,
  password_hash scrypt$saltHex$hashHex, has_local_password) y sessions
  (token_hash SHA-256, user_id, expires_at_ms, auth_source) — verificado
  en server/src/lib/password.ts y services/auth.ts del original. Nada de
  bcrypt ni de la tabla users/sessions del esqueleto Laravel en la BD
  compartida; si el framework necesita tablas propias van prefijadas
  (gollm_*) o fuera de esta BD.

- **API key unificada en formato OpenAI**: las keys generadas por
  gollm-api son `sk-` + 48 hex (24 bytes, misma entropía que el
  original), no `freellmapi-`. Se guarda en la misma fila
  settings.unified_api_key, así que la BD sigue siendo intercambiable
  (el original compara el valor exacto, no el prefijo). Al autenticar
  se acepta el valor guardado tal cual, de modo que una BD importada
  con key `freellmapi-...` sigue funcionando; solo la generación y
  regeneración emiten `sk-...`. Aplicado en baseline_d.go.

## 15. Login con sesión sobre la BD del original (2026-12-18, ThinkPad)

El panel queda protegido por inicio de sesión con sesión, pensado
para VPS, usando las tablas del original tal cual (igualdad de BD,
§14). Sin registro público: la primera cuenta se crea en el servidor.

Diseño:

- **Modelo** (`models/user.go`): remapeado a la tabla del original
  `users(id, email UNIQUE, password_hash, created_at,
  has_local_password)`. `AuthPassword()` devuelve el hash scrypt
  (solo fingerprint de sesión del framework); sin `remember_token`,
  remember desactivado. El panel muestra el email como nombre
  (`UserNameFunc`).
- **Paquete `internal/gollmauth/`**: réplica byte a byte del auth del
  original (`lib/password.ts`, `services/auth.ts`): scrypt
  `scrypt$saltHex$hashHex` (salt 16 B, key 64 B, N=16384 r=8 p=1,
  comparación en tiempo constante), email normalizado trim+minúsculas,
  sesiones con token de 32 bytes hex del que solo se guarda el
  SHA-256 en `sessions.token_hash`, TTL 30 días en `expires_at_ms`,
  `auth_source='password'`, expiración que borra la fila.
  `golang.org/x/crypto` ya estaba en el grafo; pasó a dependencia
  directa con `go mod tidy`.
- **Provider `auth.Users` propio** registrado en bootstrap: lee la
  tabla del original. `UpdatePassword` rechaza el hash bcrypt del
  framework (rompería la compatibilidad scrypt; el cambio de
  contraseña irá por flujo propio) y `UpdateRememberToken` es no-op
  documentado. Sin reset/profile/registro de Halogen.
- **Login propio** (`handlers/login/`): `GET /login` (ruta nombrada
  `login`, formulario Go con CSRF `_token`), `POST /login`,
  `POST /logout`. Verifica scrypt exigiendo `has_local_password=1`,
  crea la fila en `sessions`, cookie `gollm_session` HttpOnly,
  SameSite=Lax, Path=/, MaxAge 2592000 (30 d); `Secure` si la
  petición es HTTPS o `APP_ENV=production` (tras el reverse proxy del
  VPS el navegador debe mandarla solo por HTTPS; en local
  http://127.0.0.1 sigue usable). Puente al guard con
  `auth.Login(r, user, false)` + `accounts.RecordLogin`, redirect
  intended o `/admin`. La cookie va en claro (token crudo, como el
  bearer del original): se exceptúa de `EncryptCookies` en bootstrap.
- **Lockout** como el original (`routes/auth.ts`): 5 fallos bloquean
  15 minutos con 429 + `Retry-After`, en memoria, mapa acotado a
  10.000 claves; la clave es email normalizado + IP (el original solo
  email; con IP un atacante no bloquea al dueño desde todas partes).
- **Middleware de vigencia** (`gollmauth.Middleware`): la tabla
  `sessions` es la fuente de verdad. Usuario del framework con cookie
  ausente/inválida/expirada/de otro usuario → logout + redirect a
  `/login`. Invitado con cookie válida → puente de vuelta al guard
  (`auth.Login` + usuario en el contexto de la petición), así la
  sesión de 30 días sobrevive a la cookie del framework. Excluye
  `/login`, `/logout`, `/up`. Va en el stack web **y** en
  `Panel.Middleware(...)`: las rutas del panel corren en su propio
  stack, no en el web (verificado en vivo: sin esto, expiración y
  revocación no se aplicaban en `/admin`).
- **Panel**: `WithoutLogin()` (invitados a la ruta `login` de la app),
  ability = cualquier usuario autenticado (un solo operador por
  ahora; las cuentas solo nacen con `gollm:create-user`).
- **Sesión del framework sin colisión**: driver **cookie** (cifrada
  con `APP_KEY`) y caché **memory**, los defaults del framework, así
  ninguna tabla del framework toca la BD compartida.
  `SESSION_LIFETIME=43200` (30 d) en `.env`/`.env.example` y como
  default en bootstrap si no se configura. Si algún día se configuran
  drivers database, bootstrap fuerza nombres `gollm_sessions`,
  `gollm_cache`, `gollm_cache_locks` y `gollm:setup` los crea con
  `session.CreateTable`/`cache.CreateTables`; el original los ignora.
- **Comandos**: `gollm:setup [--db]` (migraciones Nivel B + tablas del
  framework solo si los drivers las piden) y
  `gollm:create-user --email --password [--db]` (scrypt, falla si el
  email existe, mínimo 8 caracteres).
- **Arranque**: bootstrap aplica las migraciones Nivel B pendientes
  al arrancar (como el `initDb` del original; una lectura de estado si
  ya están). Una BD que no es Nivel B (la spike de Fase 0, con la
  tabla `migrations` del esqueleto Laravel) solo avisa por log y no
  bloquea los comandos; hay que apuntar `DATABASE_URL` a un archivo
  Nivel B (uno nuevo se migra solo). Las migraciones/seeders/schema
  del esqueleto quedaron **desregistradas** en bootstrap (sus tablas
  colisionan); los archivos siguen en disco sin uso, igual que el
  frontend del esqueleto. `database/factories` y `seeders` se
  ajustaron al nuevo modelo para que compilen.
- `.env` y `.env.example`: `SESSION_DRIVER=cookie`,
  `SESSION_LIFETIME=43200`, `CACHE_STORE=memory`, con comentarios;
  `DATABASE_URL=sqlite:storage/freeapi.db` sin cambio.

Verificación en vivo (BD fresca `storage/auth-verify3.db`, binario
estático `CGO_ENABLED=0` de 67.863.552 bytes servido en
127.0.0.1:8099 y detenido después; script
`storage/auth-verify.cjs`, 24/24 checks):

- `freellm:migrate` en archivo propio: 64 migraciones. Arranque con
  BD nueva: 64 aplicadas automáticamente. `gollm:setup`: al día,
  sin tablas del framework (40 tablas exactas, ninguna `gollm_*`).
- `gollm:create-user` creó admin (id 1) y lockme (id 2); duplicado
  rechazado con exit 1.
- **Compatibilidad cruzada de hash**: Node verificó el hash scrypt
  creado por Go, y el login de Go aceptó un usuario cuyo hash creó
  Node (`crypto.scryptSync`, formato del original) y llegó a
  `/admin` con 200. Vector Node fijo también en test unitario.
- HTTP: `GET /up` 200; `GET /admin` invitado → 302 a `/login`;
  `GET /login` 200 con CSRF; password mala → 401; correcta → 302 a
  `/admin` + cookie `gollm_session` HttpOnly/SameSite=Lax/
  Max-Age=2592000 sin Secure en local; fila en `sessions` con
  `token_hash` = SHA-256 del token de la cookie y expiración a
  30,0000 días; `GET /admin` con sesión 200 (11.962 bytes); solo con
  cookie `gollm_session` (sin cookies del framework) puentea y entra
  200.
- Lockout: 5 fallos 401 y el intento correcto siguiente → 429 con
  `Retry-After: 900`.
- Expiración a mano (`expires_at_ms` al pasado) → siguiente
  `GET /admin` 302 a `/login` y fila borrada. Revocación (borrar la
  fila) → 302 a `/login`. Logout → 302 a `/login`, fila borrada, y
  `GET /admin` vuelve a redirigir.
- `go vet ./...` limpio; `go test` de `gollmauth` (roundtrip, vector
  Node, ciclo de sesión expira/revoca, cuenta sin password local,
  lockout), `freellmdb` y `admin` en verde.

Pendiente: la BD spike `storage/freeapi.db` sigue siendo la del
esqueleto; para usar el login en la ThinkPad hay que apuntar
`DATABASE_URL` a una BD Nivel B (o mover la spike) y crear el primer
usuario con `gollm:create-user`. Sin commit (historial git sigue
abierto). Siguiente paso natural: adaptador genérico + `/v1` contra
el llama.cpp local, o recursos del panel para keys/modelos.

- **Admin por CLI con username** (dueño, 2026-12-18): el flujo es
  crear el admin por CLI pasando nombre de usuario y password, y
  después iniciar sesión. Comando: `gollm:create-admin --username <u>
  --password <p>` (alias --email). El username se guarda normalizado
  en la columna email de users (la BD sigue intercambiable; un email
  también vale como username). El formulario /login pide Usuario +
  Contraseña. Verificado en vivo: create-admin --username Yahir,
  POST /login username=yahir -> 302 /admin, GET /admin 200.

## 16. Panel con contenido + /v1 generico (2026-12-19, ThinkPad)

Al iniciar sesion el panel estaba vacio: sin recursos y sin API.
Esta ronda construye ambas cosas.

### Panel (Halogen, datos reales de las tablas del original)

- Modelos Go en `models/catalog.go` sobre `models`, `api_keys`,
  `profiles`, `fallback_config` (TableName explicito).
- **Dashboard** (`admin/dashboard.go`): widget StatsOverview con
  modelos habilitados/total, keys habilitadas/total, peticiones y
  tokens de hoy (desde `requests`) y la key unificada enmascarada
  (maskKey del original). Acciones de cabecera **Revelar** y
  **Regenerar** la key unificada tras reauth de contrasena scrypt
  (como el gate del original); regenerar emite `sk-` + 48 hex.
- **API Keys** (`/admin/api-keys`): lista con key enmascarada
  (descifra en memoria, nunca en claro en listados), crear con
  select de plataforma (registro + google/cloudflare para guardar
  keys por adelantado + custom), etiqueta, key en claro por input
  extra que se cifra al guardar con el AES-256-GCM del original
  (`freellmdb.EncryptSecret`, wrappers exportados en
  `crypto_export.go`; la clave se carga al arrancar con
  `LoadEncryptionKey`: ENCRYPTION_KEY o `.encryption-key` junto a la
  BD), base_url obligatoria si custom, editar etiqueta/enabled/
  base_url (key vacia = conservar), borrar con confirmacion. La
  escritura es custom (CreateRecordFunc/SaveRecordFunc) para que el
  triple cifrado nunca viaje en props al navegador.
- **Modelos** (`/admin/models`): tabla buscable/ordenable con
  filtro de plataforma, toggle `enabled` editable en lista y form;
  el resto es dato del catalogo (solo lectura, crear/borrar
  denegados por policy).
- **Perfiles** y **Orden auto (fallback)**: solo lectura; el
  fallback resuelve nombre/plataforma del modelo y ordena por
  priority. Reordenar queda para otra ronda.
- Policies: cualquier autenticado (un operador); lecturas
  denegadas donde el catalogo manda.

### /v1 generico OpenAI-compatible (`internal/llmapi/`)

- Rutas en el grupo web (el grupo API monta bajo /api y los
  clientes esperan /v1 en raiz): `GET /v1/models`,
  `POST /v1/chat/completions`, sin CSRF, timeout 10 min. El
  middleware de vigencia de sesion excluye /v1 (auth por bearer).
- Auth: Bearer comparado en tiempo constante contra
  `settings.unified_api_key`, valor guardado tal cual (sk- o
  freellmapi- importado). Mala/ausente: 401 formato OpenAI.
- `GET /v1/models`: `auto` + catalogo habilitado (id=model_id,
  owned_by=platform, deduplicado por model_id).
- Chat: modelo exacto habilitado o `auto`/`auto:<perfil>` =
  cadena fallback_config por priority. Keys: la fijada por
  `models.key_id` o las habilitadas de la plataforma, saltando
  cooldowns. Adaptador generico: POST {base}/chat/completions con
  la key descifrada, reescribe `model`, passthrough del resto
  (messages, tools, temperature). Registro de plataformas con base
  URLs del original: groq, cerebras, nvidia, mistral, openrouter,
  huggingface, ollama, kilo, llm7, opencode, cohere y zhipu (sus
  endpoints de compatibilidad OpenAI, como el original),
  pollinations y custom (base_url de la key). google (Gemini
  nativo) y cloudflare (URL por cuenta) sin adaptador todavia:
  501 claro si es el unico candidato.
- Failover: 429/401/403/5xx/timeout/red -> siguiente key y, en
  auto, siguiente modelo; 400 del proveedor se devuelve tal cual
  sin failover; nunca tras el primer token (el stream se entrega
  solo cuando el upstream acepta). 429 deja cooldown de 1 min en
  `rate_limit_cooldowns`.
- Streaming SSE passthrough con flush por chunk via `web.Stream`
  crudo (no StreamEvents, cuyo evento final corromperia el SSE);
  se pide `stream_options.include_usage` si el cliente no lo trae.
- Cada intento se registra en `requests` (platform, model_id,
  key_id, status success/error, tokens, latency_ms, error,
  requested_model, served_model, model_db_id, request_type=chat).
- Errores siempre `{error:{message,type,code}}`.

### Verificacion en vivo (copia de la BD real, `storage/verify16.db`)

Para no dejar filas mock en la BD del dueno, la verificacion corrio
sobre una copia de `storage/gollm.db` (mismo admin demo, misma key
unificada) con una key custom sembrada por SQL cifrada con Node
AES-256-GCM (compatible) apuntando a un mock OpenAI local
(`storage/mock16.cjs`, puerto 18099) y un modelo custom en el
fallback con priority 0:

- `go vet ./...` limpio; tests: llmapi 6/6 (exito+reescritura de
  modelo, 429->failover+cooldown, 400 tal cual, SSE+usage, auto,
  sin key 503/desconocido 404/google 501), admin boot, gollmauth.
- Login demo/demo 302; `/admin`, `/admin/models`,
  `/admin/api-keys`, `/admin/profiles`, `/admin/fallback` 200 con
  navegacion Modelos/API Keys/Perfiles; widget `overview`
  registrado en props del dashboard; filas del catalogo y la key
  mock enmascarada en props de sus listas.
- `GET /v1/models` sin auth 401; con la key real 200, 95 entradas
  (auto + 94 model_id unicos habilitados, incluido mock-model).
- Chat mock-model 200 ("hola desde el mock", usage 4/3), chat
  `auto` 200 resuelto al mock por fallback, chat stream 200 con
  chunks SSE + [DONE], modelo desconocido 404 formato OpenAI.
- 3 filas en `requests` (success, tokens y requested/served
  correctos, incluido requested=auto).
- llama.cpp: no se pudo intentar, la unidad D: (SSD USB con
  D:\LLM) no estaba presente en la ThinkPad durante la ronda. El
  camino custom queda verificado contra el mock; contra llama.cpp
  es crear la key custom con base_url http://127.0.0.1:8080/v1 y un
  modelo custom, o apuntar una key existente.

Pendiente: adaptadores nativos google/cloudflare, reordenar
fallback/perfiles desde el panel, cuotas RPM/RPD y rate_limit_usage
en el router, embeddings/responses/messages, export/import.

## 17. TokenHarbor + estrellas/favoritos + iconos (2026-12-18, ThinkPad)

Pedido del dueno: falta tokenharbor.ai, sistema de estrellas
(favoritos del usuario + los que mejor funcionan) e iconos distintos
en el sidebar.

### TokenHarbor

- Plataforma `tokenharbor` en el registro del adaptador generico
  (`https://tokenharbor.ai/v1`, key `thk_live_...` de cuenta gratis)
  y en el select de API Keys del panel.
- Siembra idempotente al arrancar (`llmapi.EnsureTokenHarborModels`,
  llamada desde bootstrap tras las migraciones): deepseek-v4.1-flash:free,
  deepseek-v4-flash:free, mimo-v2.6-flash:free, mimo-v2.5:free (ids
  segun docs publicas de TokenHarbor 2026-12-18, sin confirmar contra
  su /v1/models por no tener key). Filas en `models` con
  platform='tokenharbor', source='gollm' (el original no las posee:
  las ignora o las muestra sin conocer la plataforma), enabled=1,
  rpm_limit=60 (techo free documentado ~60 req/min), resto de
  limites NULL. Cada modelo entra al final de fallback_config
  (priority tras las existentes). Clave de idempotencia
  platform+model_id y UNIQUE(model_db_id) en fallback.
- Sin key real no se probo chat contra TokenHarbor: el adaptador
  queda verificado por unit test con transporte stub (auto llama a
  https://tokenharbor.ai/v1/chat/completions con Bearer thk_live_...)
  y contra el mock de la ronda 16 para el resto del camino custom.

### Estrellas y favoritos

- **Favorito manual ★**: accion de registro en Modelos
  (☆ Marcar favorito / ★ Quitar favorito), columna ★ en la tabla y
  filtro "Solo favoritos ★" (QueryFilter). Persiste en settings
  `gollm_favorite_models` (JSON array de models.id): fila propia que
  el original ignora, sin tabla ni columna nueva (igualdad de BD).
- **Estrellas automaticas**: desde `requests` de los ultimos 7 dias
  por model_db_id. Formula: score 0-5 =
  5*(0.7*tasa_exito + 0.3*clamp(1-log10(latencia_media_ms/100)/2,0,1))
  (velocidad 1 a <=100 ms, 0 a >=10 s). Sin peticiones: "—", no cero
  estrellas. Columna "Estrellas 7d" en Modelos (★★★★☆ 4.1 (n)) y
  widget **Mejores modelos** en el dashboard (top 5 por score,
  desempate por nº peticiones, ★ si es favorito; sin trafico lo dice
  en vez de inventar ranking). Favoritos y ratings se cachean 5 s
  en proceso para las columnas computadas; el toggle invalida.
- **Routing**: en `auto`/`auto:<perfil>` los favoritos habilitados
  van primero (orden de fallback entre ellos), despues el resto de
  la cadena; el failover sigue recorriendo todo. Modelo exacto sin
  cambio. Texto de ayuda en la descripcion de la tabla de Modelos.
- `GET /v1/models` anade `favorite: true/false` por modelo (campo
  extra que los clientes OpenAI ignoran; un model_id servido por
  varias plataformas es favorito si alguna fila lo es).

### Iconos del sidebar

NavigationIcon por recurso (Lucide, constantes schema.Icon*):
API Keys `key-round`, Modelos `brain`, Perfiles `layers`, Orden auto
`list-ordered`. El dashboard lleva NavigationLabel "Dashboard" +
`layout-dashboard` + sort 0, pero el panel no lista el dashboard
home en la navegacion (solo recursos; el home es la marca), asi que
ese icono no se ve: desviacion documentada, no hay via soportada
mas cercana sin crear una pagina duplicada.

### Verificacion en vivo (BD real, server dejado corriendo)

- go vet ./... limpio; tests llmapi (siembra idempotente sobre BD
  migrada real, favorito persiste en settings, rating con requests
  sembradas 9/10 exito 500 ms = 4.1 ★★★★☆, auto favorito primero +
  registro tokenharbor, favorite flag en /v1/models) y admin en verde.
- Conteos: models 108->112 (97->101 habilitados), fallback 108->112
  con tokenharbor en priority 138-141. Segundo arranque: mismos
  conteos (idempotente en vivo).
- Login demo/demo 302; /admin, /admin/models, /admin/api-keys,
  /admin/profiles, /admin/fallback 200. Navegacion en props con
  iconos distintos: key-round/brain/layers/list-ordered con sus
  iconNodes. Widgets del dashboard: overview + best-models.
- Filtro platform=tokenharbor en Modelos muestra deepseek/mimo.
  Accion real por HTTP POST /admin/models/153/actions/toggle-favorite
  (XSRF): settings paso a [153], /v1/models marco
  deepseek-v4-flash:free favorite=true, filtro favoritos lo listo con
  etiqueta "Quitar favorito"; al desmarcar volvio a [] y 0 favoritos
  (queda como estaba para que el dueno marque los suyos).
- GET /v1/models 200 con 98 entradas, las 4 tokenharbor con
  favorite=false. Binario estatico 71.243.776 bytes, servidor
  corriendo en 127.0.0.1:8099 al terminar la ronda.

Pendiente sin cambio: bloque 1 (google/cloudflare nativos) y
siguientes; providers de busqueda solo cuando el dueno lo pida.

## 18. Bloque 1: Google (Gemini) y Cloudflare Workers AI (2026-12-19)

- **Google, vía (a) endpoint OpenAI-compatible oficial**
  (`https://generativelanguage.googleapis.com/v1beta/openai`), no
  nativo generateContent. Evidencia: ese endpoint cubre chat,
  streaming SSE, function calling, structured output e imágenes
  con los model_id del catálogo (gemini-2.5-flash, gemma-4-31b-it,
  ...), y la thought signature de Gemini 3+ viaja en el
  `extra_content` que el propio endpoint emite, así que el
  multi-turn con tools funciona si el cliente devuelve el mensaje
  assistant tal cual. El nativo del original son ~40KB de quirks
  (cache de thought signatures, fold de system en Gemma, thinking
  budgets); no se replica hasta que un quirk real rompa una
  petición real. Caveats: la capa es beta y puede ignorar campos
  OpenAI no soportados. Guard ASCII de la key como el original.
- **Cloudflare Workers AI** como el original: endpoint
  OpenAI-compatible account-scoped
  `https://api.cloudflare.com/client/v4/accounts/{account_id}/ai/v1/chat/completions`,
  key guardada como **`account_id:api_token`** (solo el token va
  en Bearer). Normalización de mensajes (content null -> "",
  envelope array -> texto salvo user con imagen) y textify de
  content escalar en respuesta y stream (Workers AI streamea
  tokens numéricos como JSON number). El panel valida el formato
  y lo explica en el helper; Google también valida ASCII al guardar.
  Un base_url en la key reemplaza la base account-scoped (tests).
- Mismo routing: exacto, auto con favoritos, failover
  429/401/403/5xx, cooldown 429, registro en requests con tokens.
  Ya no hay 501 para estas plataformas; sin key -> 503.
- Verificación: go vet limpio; llmapi 15/15 tests (4 nuevos:
  google chat+tools+stream, google 429 failover + guard ASCII,
  cloudflare normalize+textify stream/no-stream, formato key +
  URL por cuenta), admin boot OK. Binario estático 71.257.600
  bytes. En vivo con copia de BD + keys mock cifradas con Node
  contra mock local: /v1/models 200 (98 entradas, gemini y @cf
  presentes), chat gemini-2.5-flash 200, chat
  @cf/meta/llama-3.3-70b-instruct-fp8-fast 200 con content
  numérico textificado a "2024", mock vio Bearer correcto en
  ambas rutas. Sin keys reales de Google/Cloudflare en la BD: no
  hubo prueba contra los proveedores reales, solo mocks con
  fixtures según docs/original.
- Pendiente del bloque: prueba real cuando el dueño meta keys;
  neuron metering de Cloudflare y quota diaria de Gemini quedan
  para el bloque 2 (cuotas).

## 19. Playground de chat en el panel (2026-12-19)

- **Elección de UI, con evidencia**: página propia servida por Go
  en `/admin/playground` (HTML+JS inline, sin build), enlazada
  desde el sidebar de Halogen con `NavigationItems`
  (`navigation.NewItem("Playground").URL("/admin/playground")`,
  icono `schema.IconMessageSquare` = `message-square`, sort 1;
  recursos desplazados a sort 2-5). No es Halogen CustomPage:
  `CustomPageDefinition.Component()` exige un componente React del
  host registrado en un asset module (React propio + build, fuera
  de alcance) y `PageHandler` responde un solo JSON, sin
  streaming. La página propia sí streamea token a token por SSE.
- **Auth**: misma sesión del panel (`auth.Authenticate` +
  vigencia gollmauth en el grupo web, CSRF del grupo). El endpoint
  de chat llama al motor llmapi en proceso
  (`llmapi.DBService().Chat`): mismo routing exacto/auto con
  favoritos primero, failover, cooldowns y registro en
  `requests`. La key unificada nunca llega al navegador.
- **Rutas**: `GET /admin/playground` (página),
  `GET /admin/playground/models` (selector: auto primero,
  favoritos ★, resto habilitados deduplicados por model_id con
  plataforma, estrellas medidas y marca sin-key),
  `GET/DELETE /admin/playground/conversations[/{id}]`,
  `POST /admin/playground/chat` (SSE `start`/`delta`/`done`/
  `error`). Parámetros: temperatura y system prompt opcionales.
  Cada respuesta muestra modelo servido, plataforma, latencia y
  tokens; sin key para el modelo -> burbuja de error legible.
- **Persistencia, formato del original**: fila en
  `playground_conversations` (title, messages_json, model,
  system_prompt, created_at_ms, updated_at_ms) con messages_json
  como ChatMessage[] del original (role, content, reasoning,
  isError, meta{platform, model, latency}); título automático del
  primer mensaje (primera línea, 40 chars), errores como burbuja
  isError que no se reinyecta como turno assistant, tope 20 MB.
  Una conversación guardada aquí se lee en el original y al revés.
- Dos bugs cazados por los tests y corregidos: `Models()` pedía
  favoritos/ratings con las filas de modelos abiertas (deadlock
  con pool de 1 conexión) y `auth.Check/User` panica sin
  autenticación en contexto (ahora invitado, no 500).
- **Verificación**: `go vet ./...` limpio; tests playground 4/4
  (stream+persistencia formato original, error sin key, selector,
  título), handlers/playground 2/2 (sesión requerida, página y
  modelos con sesión), llmapi 15/15, admin 1/1. Binario estático
  CGO_ENABLED=0 de 96.020.480 bytes. En vivo con copia de BD
  (keys TokenHarbor deshabilitadas en la copia, key custom mock
  cifrada formato original contra mock local SSE): invitado
  302 -> /login; login demo/demo; página 200; modelos 99 entradas
  (auto primero, mock con key, las 4 tokenharbor sin key en la
  copia); chat mock-model streameado (reasoning + 2 deltas, done
  platform=custom model=mock-model latencia 191 ms tokens 11/5);
  segundo turno con auto en la misma conversación (185 ms);
  modelo sin key -> error legible en el chat; fila en
  playground_conversations con título automático, system_prompt y
  messages_json en formato original; lista 2, carga 4 mensajes,
  borrado de ambas 200 y lista en 0; `requests` registró los 2
  intentos. /admin 200 con Playground + message-square en la
  navegación. No se gastó cuota TokenHarbor del dueño.
- **Pendiente**: adjuntos/imágenes (`playground_attachments`
  intacta, sin uso todavía; las imágenes guardadas por el
  original se conservan en el JSON pero no se reinyectan al
  modelo), campos meta desconocidos del original (fusion/web
  search se pierden al guardar desde gollm-api, igual que el
  schema estricto del original pierde los que no conoce),
  render markdown en burbujas, renombrar conversación.
  Siguiente en la cola: bloque 2 (cuotas/routing); búsqueda solo
  cuando el dueño lo pida.

## 20. Métricas TokenHarbor + router consciente + playground rediseñado con adjuntos e iconos CDN (2026-12-19)

### TokenHarbor: hechos (docs oficiales) y métricas

- Plan $0 permanente: allowance free por valor a precio de lista,
  ventana rodante personal 7×24 h desde la primera petición free,
  se reinicia completa, no acumula; agotada, los `:free` paran sin
  cobrar wallet; 60 rpm / 1.800 rph cuenta free; alineación rota;
  campañas temporales aparte; prompts free pueden retenerse/leerse.
- `GET https://tokenharbor.ai/api/cli/free-tier` con Bearer thk_:
  plan_name/on_plan/plan_used_pct/plan_exhausted, used_pct,
  exhausted, free_unavailable(+note), models, models_enabled,
  activated, reset_at/period_ends_at. Porcentajes, no montos.
  Solo lectura, gratis, sin rate limit, caché upstream 15 s;
  gollm-api cachea 60 s por key en proceso (clave de caché:
  endpoint + id + hash de la key, nunca la key en claro).
- **Hallazgo en vivo**: la respuesta real trae `models` SIN sufijo
  `:free` (ids pelados = rutas pagadas), contra el ejemplo de la
  docs. El cliente normaliza a `:free`; sin eso, sembrar/rutear el
  id pelado podría cobrar del wallet. La primera lectura sembró 4
  filas peladas por error: quedaron **deshabilitadas** (enabled=0
  en models y fallback, sin borrar, ids 156-159) y la normalización
  + test lo cubren.
- Widget **TokenHarbor** en el dashboard, por key habilitada
  (etiqueta + key enmascarada): barra de texto + % free usado,
  agotada sí/no, reset con cuenta atrás legible, modelos vigentes,
  Pass si on_plan. Sin keys lo dice; error de lectura degrada a
  "sin datos" sin romper el dashboard. Leer la allowance sincroniza
  la alineación: settings `gollm_tokenharbor_free_models` (JSON,
  fila propia, igualdad BD intacta), modelos nuevos sembrados
  idempotente (source='gollm'), retirados señalizados **no vigente**
  en la columna TokenHarbor de Modelos sin tocar enabled/fallback.
- **Router**: modelo tokenharbor `:free` con allowance agotada /
  free_unavailable / models_enabled=false según caché fresca se
  salta esa key (failover a otra key/modelo, en auto y en exacto);
  si es la única vía, 429 `tokenharbor_allowance_exhausted` con
  reset_at en el mensaje, no un 429 opaco. Modelos pagados
  tokenharbor (sin `:free`) nunca se bloquean por la allowance
  free ni la consultan. Error de red al leer allowance =
  desconocido, no bloquea. La sincronización de alineación también
  ocurre al rutear (Store opcional), best-effort.
- **Estado real de su cuenta (2026-12-19, vía widget)**: 2 keys.
  La de `uno@novalink.us.kg` (thk_...GpvQ): **0% free usado**,
  ventana activada, **reset 2026-12-26 06:37 UTC** (en 6 d 23 h al
  leer), vigentes los 4 sembrados (deepseek-v4.1-flash:free,
  deepseek-v4-flash:free, mimo-v2.6-flash:free, mimo-v2.5:free).
  La otra key (`yahircuentadehost@gmail.com`) **no descifra** con la
  clave de cifrado actual: widget "sin datos", y en routing su
  intento falla al descifrar y hace failover; hay que re-pegarla en
  API Keys si sigue vigente. No se gastó cuota de chat: free-tier
  es gratis.

### Playground: ruta propia, diseño, iconos CDN (enmienda a §19)

- **Causa del modal sin diseño, con evidencia**: el renderer de
  Halogen trata las URLs del sidebar bajo el path del panel
  (`/admin/...`) como visitas Inertia (`Fe(url, panelPath)` en su
  JS: mismo origen + prefijo del panel ⇒ Inertia Link); la página
  HTML propia no es una respuesta Inertia y se renderizaba rota en
  una lámina, sin su CSS. Fuera del panel, el item es un enlace
  normal. **El playground vive ahora en `/playground`** (top-level,
  misma sesión), el sidebar enlaza ahí y `/admin/playground`
  redirige 302 a `/playground`. Endpoints bajo `/playground/...`.
- **Diseño**: tema oscuro con acento lima del panel (#a3e635),
  sans del sistema, sidebar de conversaciones 300 px con marca y
  navegación (Panel/Playground/Modelos/API Keys), colapsable con
  backdrop en móvil; mensajes en columna centrada con avatares y
  burbujas diferenciadas, metadatos discretos, indicador de
  escribiendo (tres puntos), estado vacío con hero, composer
  tarjeta redondeada fijo abajo con textarea que crece, selector
  de modelo estilizado (marca favoritos, estrellas, visión y
  sin-key), scroll suave, hover/disabled/focus visibles. Login
  propio reestilizado a juego (oscuro lima).
- **Iconos CDN**: Lucide fijado `unpkg.com/lucide@0.525.0/dist/umd/lucide.min.js`
  (verificado 200) con `data-lucide` + `createIcons()` en
  playground y login: layout-dashboard, messages-square, sparkles,
  key-round, square-pen, trash-2, panel-left, sliders-horizontal,
  paperclip, file-text, x, arrow-up, log-in. Sin emoji/glifos como
  iconos de UI (★ queda solo como dato de favorito). Fallback: si
  el CDN no carga, `refreshIcons()` no hace nada y las etiquetas de
  texto sostienen la UI. **Nota VPS/offline**: el CDN exige
  internet en el navegador del usuario; la alternativa autónoma es
  embeber los SVG del mismo set en el binario (opción presentada,
  no implementada: se implementó CDN como se pidió).
- **Sidebar del panel**: no hay CDN dentro del renderer. Los
  iconos custom exigen dibujos embebidos vía `halogen.IconSet`
  (JSON tipo lucide-static icon-nodes, `custom:<nombre>`) o un
  asset module React del host (build propio, fuera de alcance).
  Se usan los mejores nombres Lucide del catálogo schema.Icon*
  (mismo set que el CDN, consistencia): Playground
  `messages-square`, API Keys `key-round`, Modelos `sparkles`,
  Perfiles `users`, Orden auto `route`, Dashboard
  `layout-dashboard` (sigue sin listarse en navegación).

### Adjuntos en el playground (formato del original)

- Original verificado en la referencia: `playground_attachments`
  (sha256 PK, mime, data BLOB, size, created_at_ms); el transcript
  guarda `images: ["attachment:<sha256>"]` en el mensaje; tipos
  png/jpeg/webp/gif; máx **1.200.000 bytes** decodificados por
  imagen (el composer reescala/re-codifica hasta caber); misma
  imagen una sola vez por SHA-256; al modelo se reinyecta como
  data URI; bytes servidos por GET autenticado; huérfanos se
  limpian al borrar conversación. Todo replicado tal cual.
- UI: botón paperclip, drag & drop con overlay, pegar del
  portapapeles; chips con miniatura (imagen) o icono+nombre+tamaño
  (archivo), quitar antes de enviar; reescalado en cliente
  (canvas, máx 1568 px, JPEG) hasta el tope; máx 8 imágenes.
- Envío: imágenes como partes `image_url` data URI; historial
  reinyectado conserva imágenes (refs resueltas a data URI).
  **Visión**: el picker marca modelos con `supports_vision`; con
  imagen adjunta y modelo exacto sin visión, aviso visible (se
  envía igual, el proveedor decide); en `auto`, el router filtra
  a modelos con visión y si no hay ninguno, 503 claro
  `no_vision_model` (también aplica a clientes /v1 con image_url).
  En el catálogo real hay 9 modelos con visión en el picker.
- Archivos de texto (txt/md/csv/json/código, máx 100 KB): contenido
  inline nombrado y cercado en el mensaje (queda en el transcript;
  el original no tiene archivos, esto no toca esquema). Binarios y
  PDF: error claro en la UI, **PDF pendiente documentado**.
- Servido: `GET /playground/attachments/{sha}` con sesión, mime
  real, caché privada; al recargar, las burbujas muestran las
  miniaturas desde esa ruta.

### Verificación (números exactos)

- `go vet ./...` limpio; **28 tests PASS**: llmapi 20/20 (5 nuevos
  allowance: parse+normalización :free+caché 1 llamada, exhausted
  salta en auto, exacto agotado 429 con reset, pagado no bloqueado
  ni consulta, error de red degrada), admin 1/1, handlers/playground
  2/2 (página con CDN/paperclip/diseño), internal/playground 5/5
  (adjunto imagen+texto: image_url al mock, fila en
  playground_attachments, transcript con ref sin base64, recarga,
  segundo turno reinyecta, borrado limpia huérfano, PDF rechazado).
- Binario estático CGO_ENABLED=0: 71.388.160 bytes.
- En vivo BD real (login demo/demo): widget con datos reales de
  arriba; `/admin/playground` 302 → `/playground`; `/playground`
  200 (29.110 bytes, CDN, paperclip, drop, paste, chips, aviso
  visión, oscuro lima, sin emoji de navegación); picker 98
  entradas, 9 con visión; adjunto desconocido 404; `/v1/models`
  200/98; counts models 116 (101 habilitados: 112 de antes + 4
  peladas deshabilitadas), fallback 116, attachments 0 en la real.
- En vivo con **copia** de BD + mock custom con visión (keys
  TokenHarbor deshabilitadas en la copia, sin gastar cuota): chat
  con imagen+archivo 200 streameado, el mock vio `image_url` data
  URI y el texto inline; fila attachment image/png 68 bytes;
  transcript con ref y sin base64; GET adjunto 200 image/png;
  recarga muestra la ref. Copia y mock apagados después.
- **Sin captura visual**: no hay navegador headless en la ThinkPad
  (where/dir sin Edge/Chrome); verificación en markup servido +
  descripción. El dueño prueba en vivo en 8099.
- Servidor real corriendo al entregar: 127.0.0.1:8099 PID 27644.
  Sin commit/push.

## 21. Bloque 2: cuotas y routing editable (2026-12-19)

### Cuotas en el router

- Semántica portada del original (`services/ratelimit.ts` +
  `key-budget.ts`, c40b958; comportamiento, no código): ventanas
  deslizantes por (platform, model_id, key_id) sobre
  `rate_limit_usage` con filas `kind='request'|'tokens'` en el
  mismo formato. rpm/tpm: 60 s deslizantes; rpd/tpd: 24 h
  deslizantes, salvo google, cuya ventana diaria empieza a
  medianoche Pacífico (DST calculado sin tzdata, binario
  estático). Límite NULL = sin límite. Bloqueo: peticiones
  `count >= límite`; tokens `usado + estimación > límite`
  (estimación de admisión ≈ texto/4 + max_tokens; lo registrado
  es el usage real del proveedor, solo en éxitos, con poda de
  filas >24 h).
- Caps mensuales por key (`monthly_request_cap` /
  `monthly_token_cap`, 0 = sin cap, editables en el formulario
  de API Keys): se leen de `key_monthly_usage` (la mantiene el
  trigger del original sobre `requests`) para el mes UTC en
  curso; bloqueo al llegar al cap de peticiones o si
  usado+estimación pasa el de tokens.
- **Orden de filtros** en `Chat`: orden de candidatos (prioridad
  fallback, o prioridad del perfil en `auto:<perfil>`; favoritos
  ★ primero solo en `auto` pelado) → filtro visión → cooldown
  429 (KeysFor) → allowance TokenHarbor → cuotas. Candidato en
  cuota se salta (failover); si nada se pudo intentar, 429
  `quota_exceeded` con cabecera `Retry-After` estimada (rpm/tpm:
  hasta que la fila más vieja sale del minuto; rpd/tpd: hasta que
  rueda la ventana diaria; mensual: hasta el mes UTC siguiente).
  La cuota es por key: otra key del mismo modelo puede seguir.

### Orden auto y perfiles editables

- **Orden auto**: acciones ↑ Subir / ↓ Bajar (intercambian
  prioridad con el vecino, sin renumerar la cadena) y toggle
  habilitado por fila, más edición de prioridad. Se aplica al
  instante: el motor lee `fallback_config` por petición.
- **Perfiles**: CRUD completo con las reglas del original
  (nombre 1-20, `[A-Za-z0-9_-]`, reservados rechazados, duplicado
  case-insensitive rechazado, el default no se renombra). Un
  perfil nuevo nace como copia de la cadena auto (como el create
  del original sin fuente). **Modelos de perfil**: recurso nuevo
  para asignar modelos con prioridad (ids numéricos de Perfiles/
  Modelos, nombres resueltos en tabla), subir/bajar acotado al
  perfil y toggle.
- **`auto:<perfil>`** en /v1 y playground (selector tras `auto`):
  recorre la cadena del perfil en su orden, sin reordenar por
  favoritos; perfil inexistente = 404 `profile_not_found`.
  `GET /v1/models` lista `auto:<nombre>` por perfil.
- `routing_strategy` se guarda con el enum del original
  (priority/balanced/smartest/fastest/reliable) pero el routing
  sigue siendo por prioridad: el scoring del original no se
  replica en esta ronda. Keywords include/exclude se guardan sin
  aplicar (el original las aplica a la cadena; pendiente).

### Health check de keys

- Acción **Probar** en API Keys: llamada autenticada más barata
  por plataforma — `GET {base}/models` (custom con su base_url,
  cloudflare con el token de `account_id:token`, google con su
  guard ASCII) y para tokenharbor la lectura free-tier (gratis).
  Persiste como el original: `status` healthy/invalid (401/403
  confirmado)/error (inconcluso), `last_checked_at` siempre,
  `last_healthy_at` + `verification_basis='models_only'` solo en
  sano (sin degradar `inference_verified`), basis limpio en
  invalid, diagnóstico en `last_health_error` (columnas visibles
  en la tabla). No se probaron las keys reales del dueño: solo
  mocks en copia.

### Verificación (números exactos)

- `go vet ./...` limpio; **34 tests PASS** (6 nuevos: cuota
  bloquea y salta en auto + RecordUsage, exacto en cuota 429 con
  Retry-After, orden `auto:<perfil>` gana a favoritos + 404 +
  `/v1/models`, probe healthy/invalid/error, ventana diaria
  Pacífico PST/PDT + estimación).
- En vivo con **copia** de BD + mock custom (keys TokenHarbor
  deshabilitadas en la copia, sin gastar cuota): `auto`→mock-a
  200; segundo `auto` salta mock-a (rpm=1) →mock-b 200; exacto
  mock-a 429 `quota_exceeded` Retry-After 60; `auto:rapido`→
  mock-b (orden del perfil); exacto mock-c 429 por
  `monthly_request_cap` con Retry-After al mes siguiente;
  `auto:noexiste` 404; `/v1/models` 200/103 con `auto:rapido`;
  login demo, `/admin`, `/admin/profiles`, `/admin/fallback`,
  `/admin/profile-models`, `/admin/api-keys`, `/playground` y
  picker con `auto:rapido` en 200. Acciones por HTTP real:
  move-fallback-down intercambió prioridades (-2/-1 → -1/-2) y
  Probar dejó la key buena `healthy` (basis `models_only`,
  last_healthy_at) y la mala `invalid` con error guardado.
  `rate_limit_usage` con las 6 filas request/tokens esperadas.
- Binario estático CGO_ENABLED=0: 72.596.480 bytes. Servidor
  real relanzado en 127.0.0.1:8099 con BD real (conteos solo
  lectura). Sin commit/push.

### Corrección: auto = solo providers con key utilizable

- **Bug del dueño (playground)**: `auto` con imagen adjunta
  respondió "No hay API key habilitada para este modelo".
  Diagnóstico con su BD (solo lectura): conversación `auto` con
  1 imagen; el filtro de visión dejaba solo los 9 modelos con
  `supports_vision` (google/groq/nvidia/openrouter/zhipu), ninguno
  con key, y excluía TokenHarbor (sin flag de visión) pese a ser
  el único provider configurado. Sin imagen, auto ya respondía
  vía TokenHarbor; el modelo exacto con imagen también.
- **Semántica, como el original**: en `auto` y `auto:<perfil>`
  (playground y /v1) los candidatos se filtran primero a modelos
  cuya plataforma (o key fijada) tenga al menos una key
  habilitada **y descifrable**; favoritos sin key se saltan en
  silencio y una key que no descifra no hace ruteable a su
  modelo (en API Keys se ve como "(no descifra)" y Probar la
  marca). La visión pasa a ser **preferencia** entre modelos con
  key: si ninguno con key tiene visión, auto responde con los
  providers que sí tiene en vez de fallar. El error de auto sin
  ninguna key utilizable lo dice así ("ningún modelo de auto
  tiene una API key utilizable…"); el exacto sin key conserva su
  error claro, y exacto con key indescifrable lo nombra.
- **Picker**: modelos sin key utilizable quedan deshabilitados
  (no solo marcados); `hasKey` exige que la key descifre. Una
  selección guardada sin key vuelve a `auto`.
- Regresión: catálogo con visión/favorito sin key + solo
  TokenHarbor (una key corrupta, una buena) y petición con
  imagen → auto responde vía TokenHarbor; sin ninguna key
  utilizable → 503 claro. Verificado también en copia con mock:
  `auto`+imagen 200.

## 22. Bloque 3: embeddings, responses y messages (2026-12-19)

Tres superficies LLM adicionales sobre el mismo motor. Igualdad
con el original solo en BD y formatos (§14): la semántica de
familias de embeddings y los mapeos de superficie siguen al
original (c40b958) como comportamiento, no como código.

### POST /v1/embeddings

- **Unidad de routing = familia** (`embedding_models.family`,
  identidad + dimensión), como el original: el failover solo
  recorre proveedores de la **misma familia** en orden de
  prioridad y, dentro de cada uno, sus keys utilizables. Nunca
  entre familias: vectores de modelos distintos no se mezclan.
  Filas cuya dimensión difiere de la primera fila habilitada de
  la familia quedan fuera de la cadena.
- `model: "auto"` (u omitido/vacío) → familia por defecto de
  `settings.embeddings_default_family` (sembrada
  `gemini-embedding-001`); nombre de familia → esa familia;
  `model_id` de proveedor → su familia. Desconocido = 400
  `model_not_found` (forma OpenAI); familia sin proveedores
  habilitados = 503; sin keys utilizables = 503
  `no_key_available`; cadena agotada = 502 `upstream_error`.
- `input` string o array de strings (arrays de tokens: 400
  claro), `dimensions` (override MRL reenviado a
  google/nvidia/openrouter/custom/genéricos; cloudflare/hf/cohere
  devuelven su ancho nativo), `encoding_format` float|base64
  (float32 little-endian, como OpenAI), `input_type`
  query/passage con sinónimos (`search_query`/`search_document`/
  `document`; valor desconocido se ignora, nunca 400).
- Adaptadores: endpoint OpenAI-compat `/embeddings` para
  google, nvidia (con `input_type`, default `query`), openrouter,
  cloudflare (account-scoped, key `account_id:token`;
  `@cf/google/embeddinggemma-2` por la ruta nativa `ai/run`),
  custom (`base_url` de la key; el `input_type` del cliente solo
  sobrescribe uno guardado en la fila) y cualquier otra
  plataforma del registro genéricamente; huggingface por
  feature-extraction y cohere por `/v2/embed` nativo, como el
  original. Plataforma sin adaptador: se salta en el failover y,
  si nada se pudo intentar, 501 `platform_not_supported` claro.
  Vectores validados (conteo = inputs, ancho uniforme, finitos):
  una respuesta malformada es error de ese intento y hace
  failover dentro de la familia, nunca llega al cliente.
- Cuotas/cooldown como chat: límites rpm/rpd/tpm/tpd de la fila
  de embedding sobre `rate_limit_usage` con el id de ledger
  namespaced del original (`embedding:<model_id>`), caps
  mensuales por key, cooldown 1 min tras 429 upstream (vía
  `KeysFor`). Todo en cuota = 429 `quota_exceeded` +
  `Retry-After`.
- Registro en `requests` con `request_type='embedding'`
  (platform/model_id/key/status/tokens/latencia/error;
  `model_db_id`/`requested_model`/`served_model` NULL, como el
  original). Respuesta OpenAI: `{object:list, data:[{object:
  embedding,index,embedding}], model:<familia>, provider,
  usage:{prompt_tokens,total_tokens}}` (usage del proveedor o
  estimación ~4 chars/token).
- Catálogo actual (10 filas, 9 habilitadas): familias
  gemini-embedding-001 (google), bge-m3 (cloudflare+huggingface),
  embeddinggemma-300m y qwen3-embedding-0.6b (cloudflare),
  llama-nemotron-embed-1b-v2 (nvidia),
  llama-nemotron-embed-vl-1b-v2 (nvidia+openrouter),
  nv-embedqa-e5-v5 (nvidia), embed-v4.0 (cohere, deshabilitada).
  Sin keys de esos proveedores todavía: con las keys actuales
  (solo TokenHarbor) embeddings responde 503 claro hasta añadir
  una key google/nvidia/cloudflare/etc. en API Keys.

### POST /v1/responses (OpenAI Responses API)

Traducción a chat-completions interno y vuelta: mismo routing
(exacto/auto/auto:<perfil>, favoritos, visión-preferencia,
cooldown, allowance TokenHarbor, cuotas, failover, `requests`).

- Soportado: `input` string o items (`message`,
  `function_call`, `function_call_output`; items `reasoning` se
  aceptan y se descartan — gateway sin estado, no se puede
  reproducir la traza de otro modelo), `instructions` → system,
  rol `developer` → system, partes `input_text`/`output_text`/
  `refusal`/`input_image` (image_url https o data:), tools de
  función (formato plano Responses), `tool_choice`
  auto/none/required/{type:function,name}, `parallel_tool_calls`,
  `temperature`/`top_p`, `max_output_tokens` → `max_tokens`,
  `text.format` json_object/json_schema → `response_format`,
  `reasoning.effort` → `reasoning_effort`, streaming.
- Respuesta: objeto `response` con `output` (item `message`
  con `output_text`, items `function_call`, item `reasoning`
  con summary si el proveedor manda `reasoning_content`),
  `output_text`, `usage` (input/output/total + detalles
  cached/reasoning cuando el proveedor los da), `status`
  completed/incomplete (`incomplete_details.reason`
  max_output_tokens/content_filter según finish_reason),
  `model` = modelo servido.
- Streaming SSE con eventos `response.created`,
  `response.in_progress`, `response.output_item.added`,
  `response.content_part.added`, `response.output_text.delta/
  done`, `response.content_part.done`,
  `response.function_call_arguments.delta/done`,
  `response.reasoning_summary_*`, `response.output_item.done`,
  `response.completed`/`response.incomplete`/`response.failed`,
  con `sequence_number`. El failover ocurre antes de entregar el
  stream (como chat); un corte a mitad emite `response.failed`.
- No soportado, 400 claro (no silencio): `previous_response_id`
  (no se guardan respuestas), `background`, tools built-in
  (web_search, file_search, computer, …), partes `input_file`,
  `input_image` con `file_id`, tipos de item desconocidos.
  `store`/`metadata` se aceptan y se ignoran: no hay
  recuperación de respuestas por id.

### POST /v1/messages (Anthropic Messages API)

Misma traducción sobre el motor de chat. Auth: `x-api-key` o
`Authorization: Bearer`, ambos con la key unificada (un cliente
Anthropic apuntando a la raíz del servidor funciona tal cual).
Errores en envoltorio Anthropic
`{type:"error",error:{type,message,code}}` con el tipo mapeado
por status (401 authentication_error, 404 not_found_error, 429
rate_limit_error, …).

- Modelo: `claude-*` → `auto` (nada aquí es Claude alojado; la
  respuesta reporta el modelo servido), `claude/<id>` fija ese
  id del catálogo, cualquier otro id (exacto/auto/auto:<perfil>)
  pasa tal cual; sin modelo = auto.
- Soportado: `system` string o bloques de texto, mensajes con
  bloques `text`/`image` (source base64 o url)/`tool_use`/
  `tool_result` (imágenes dentro de tool_result viajan en un
  mensaje user siguiente), bloques `thinking` de entrada se
  descartan (firma no verificable aquí), tools con
  `input_schema`, `tool_choice` auto/any/tool/none +
  `disable_parallel_tool_use`, `temperature`/`top_p`/
  `stop_sequences`, `max_tokens` (default 4096 si se omite),
  `thinking` budget → `reasoning_effort` (umbrales del
  original), `metadata.user_id` → `user`, streaming.
- Respuesta: `{id:msg_…, type:message, role:assistant,
  model:<servido>, content:[text|thinking|tool_use],
  stop_reason: end_turn|max_tokens|tool_use|stop_sequence|
  refusal, stop_sequence, usage:{input_tokens,output_tokens}}`
  (`reasoning_content` del proveedor → bloque `thinking` con
  signature vacía).
- Streaming SSE Anthropic: `message_start` (usage de entrada
  estimado) → `content_block_start/delta/stop` por bloque
  (text_delta, thinking_delta, input_json_delta) →
  `message_delta` (stop_reason + usage real) → `message_stop`;
  corte a mitad = evento `error` api_error.
- No soportado, 400 claro: bloques `document`, server tools
  (`web_search_*`, etc.), tipos de bloque desconocidos.
  `top_k` y `cache_control` se aceptan y se ignoran.
- Extra: `POST /v1/messages/count_tokens` con estimación
  ~4 chars/token sobre la conversación traducida + tools (no es
  un tokenizador real), misma auth.

### GET /v1/models

Sin cambios de fondo: lista el catálogo de **chat** (auto,
auto:<perfil>, modelos habilitados), como el original — las
familias de embeddings **no** se listan ahí (el original tampoco:
su listing sale de `models`, no de `embedding_models`; listarlas
mezclaría ids que chat no puede servir). Para descubrir
familias: la tabla de arriba / `embedding_models`. Con cabecera
`anthropic-version` responde en forma Anthropic
(`{data:[{type:model,id,display_name,created_at}], has_more,
first_id, last_id}`) incluyendo alias `claude-opus-4-5`,
`claude-sonnet-4-5`, `claude-haiku-4-5` (→ auto) y acepta
`x-api-key`; sin esa cabecera, forma OpenAI con Bearer como
antes.

### Archivos

- Nuevos: `internal/llmapi/embeddings.go`, `responses.go`,
  `messages.go`, `surfaces.go` (helpers de traducción y stream
  SSE), `surfaces_test.go` (10 tests).
- Tocados: `internal/llmapi/handler.go` (handlers nuevos, auth
  x-api-key, models Anthropic), `store.go` (catálogo de
  embeddings + familia por defecto; `RecordAttempt` con
  request_type y NULLs de embedding), `llmapi.go`
  (`Attempt.RequestType`), `routes/web.go` (4 rutas POST nuevas
  en el grupo /v1).

### Verificación (números exactos)

- `go vet ./...` limpio. Tests de paquetes relevantes:
  **51 PASS / 0 FAIL** (`internal/llmapi` 36, de ellos 10
  nuevos: embeddings failover misma familia/no mezcla/auto+
  base64/cuota namespaced, responses texto+tools/stream/errores
  claros, messages texto+tool+mapa claude/stream/errores
  Anthropic/count_tokens/auth x-api-key; admin 1, playground
  5+2, freellmdb 2, gollmauth 5). `go test ./...` tiene 1 fallo
  preexistente ajeno a esta ronda: `tests/feature`
  TestTheWelcomePageRenders espera una página Inertia y la raíz
  redirige a /login desde §15.
- En vivo con **copia** de la BD real (`storage/block3-verify.db`
  por VACUUM INTO; keys TokenHarbor deshabilitadas en la copia,
  sin gastar cuota real) + mock custom en 127.0.0.1:18099 y
  servidor copia en 18098: **18/18 checks PASS** — embeddings
  auto con failover key mala→buena dentro de la familia (200,
  2 vectores dim 4, usage 6), base64, desconocido 400, sin auth
  401; responses texto+tool 200 y stream con eventos
  created/delta/arguments/completed, previous_response_id 400;
  messages con x-api-key y alias claude-sonnet-4-5 → mock-chat
  200 stop tool_use, stream message_start→message_stop, key mala
  401 Anthropic, count_tokens 200; /v1/models OpenAI 200 (100
  entradas, sin familias de embeddings) y Anthropic 200 (103,
  con alias claude); chat regression 200; login (admin creado
  solo en la copia) 302, /admin y /playground 200. En la copia,
  `requests` quedó con 4 filas `embedding` (2 error + 2 success,
  model_db_id NULL) y ledger `embedding:mock-embed-good`
  (2 request + 2 tokens=12).
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  72.817.152 bytes. Servidor real relanzado en 127.0.0.1:8099
  con la BD real. Sin commit/push.

Pendiente: export/import de keys y backups (formatos del
original), search providers solo cuando el dueño lo pida (§14),
y probar embeddings contra un proveedor real cuando haya una
key google/nvidia/cloudflare en el panel.

## 23. Bloque 4 — export/import, backups, config declarativa y catálogo firmado (2026-12-19)

Igualdad con el original en la mitad (2) de §14: los **formatos**
export/import. La UI es propia: página `/datos` (nivel superior,
como `/playground`, enlazada en el sidebar como «Datos» con icono
database) con la misma sesión; export, backups (crear/descargar/
restaurar/borrar) y config declarativa exigen **reauth por
contraseña** (scrypt contra `users`); preview/import/import-selected,
listado de backups, schedule y catálogo solo sesión + CSRF.

### Export de keys (formato exacto del original, routes/keys.ts)

- Orden `platform, created_at`; `healthy=true` filtra
  `status='healthy'`; no descifrable exporta key vacía y se filtra
  salvo custom con baseUrl (el endpoint es el backup, `no-key`
  incluido). Cero exportables → 404 `No keys to export`.
- **json** `freellmapi-keys.json`:
  `{version:1, exportedAt:ISO, source:'freellmapi', keys:[{platform,key,label,baseUrl?}]}`.
- **env** `freellmapi-keys.env`: bloques separados por línea en
  blanco; custom como par indexado `CUSTOM_N_BASE_URL/KEY` con
  comentario de label; resto `{PLATFORM}_KEY` con sufijos `_2`, `_3`
  por repetición; label saneado (controles → espacio, 200 chars).
- **csv** `freellmapi-keys.csv`: cabecera `platform,key,label,base_url`,
  todo entrecomillado, comillas dobladas, guarda anti-fórmula
  (`'` ante `=`, `+`, `-`, `@`, tab, CR) en label/base_url.
- Extensión gollm: `tokenharbor` se exporta como
  `TOKENHARBOR_KEY` y se reimporta (el original no conoce la
  plataforma: su parser lo detecta como desconocido en env; en
  json/csv la plataforma declarada pasa el parser pero su
  import-selected la rechazaría por enum).

### Import de keys (parser replicado, lib/key-parser.ts)

- Subida multipart (mecanismo del framework: `Bind` con
  `[]*web.Upload`; el router ya consumió el body en ParseInput),
  5 MB/archivo, máx. 10, extensiones .env/.json/.jsonc/.md/.txt/.csv.
- Parser completo: dotenv (export, comillas, comentarios, duplicados
  último gana), JSONC (comentarios y comas finales), export JSON,
  credential_pool auth.json (49 proveedores), JSON plano, CSV
  RFC4180 con des-guarda anti-fórmula, pares `CUSTOM_N_*` con
  `_MODELS` (sufijos -TOOLS/-VISION), tríos
  `<PREFIX>_CUSTOM_MODELS+BASE_URL+KEY`, 152 prefijos con
  longest-match, especiales JAMAI/CLOUDINARY/NYCKEL/SPEECHFLOW,
  `looksLikeApiKey` y mensajes skipped del original. Plataformas:
  las 116 del original + tokenharbor.
- Preview marca duplicados por valor descifrado existente;
  import-selected (máx. 100) rechaza duplicados no-custom con
  `Duplicate key — already exists`; custom exige baseUrl, guarda
  SSRF reducida (metadata/link-local rechazados, loopback/LAN
  permitidos para llama.cpp), pooling por (base_url, secreto) sin
  fila duplicada, placeholder `no-key` reemplazado en sitio,
  modelos declarados registrados `source='user'` con semilla por
  mediana del catálogo, endpoint_scope y fallback/profile backfill.
  Cifrado al guardar con freellmdb (AES-256-GCM IV 16).
- Desviaciones documentadas: modelo embedding declarado en custom
  solo se registra si sus dimensiones ya constan (el original
  sondea el endpoint; gollm no llama al endpoint del operador en
  un import); clasificación media/video del original no replicada
  (superficies no construidas).

### Backups (dump formato 1 del original, services/backups.ts)

- SQL texto, no cifrado. Cabecera exacta: `-- freellmapi database
  backup`, `-- format: 1`, `-- created: ISO`, `-- schema: N
  migrations, latest <archivo>`, `-- key-fingerprint: sha256:<16hex>`,
  `-- tables: ...`, `-- excluded by policy: users, sessions,
  url_tokens`. Por tabla: `CREATE TABLE IF NOT EXISTS`, `DELETE`,
  un `INSERT` multi-fila. `settings` incluido (key unificada y
  routing viajan); credenciales de login no.
- Crear/descargar/restaurar por id/borrar con reauth; registro en
  `backups`, archivos en `storage/backups/` (junto a la BD),
  nombre `backup-YYYYMMDD-HHMMSS-<6hex>.sql`, modo 0600.
  **Restaurar desde archivo subido** es añadido gollm (el original
  solo restaura por id): misma validación y núcleo.
- Restore valida antes de tocar nada: cabecera, formato 1, schema
  idéntico, fingerprint idéntico (409 si no), y ninguna sentencia
  contra tablas excluidas (400). Después snapshot `pre-restore`,
  una transacción con FK off y triggers recreados; fallo = rollback
  y error que nombra el snapshot. Confirmación fuerte: escribir
  `RESTAURAR` + reauth.
- Schedule `backup_schedule` se lee/escribe (igualdad BD) pero el
  scheduler y la poda de auto-dumps **no se ejecutan** aún.
  `lib/db-backup.ts` (backup cifrado remoto FAPIBK1) es otro
  mecanismo del original, fuera de alcance.

### Config declarativa (services/declarative-config.ts)

Es formato de import config-as-code (env en el original:
FREEAPI_CONFIG_JSON/PATH al arrancar), no export. Se aplica el
subconjunto núcleo desde /datos con reauth: `keys` (upsert por
platform+label), `customProviders` (rotación declarativa + modelos
source=user), `models` (upsert + model_overrides), `fallback`,
`routing` (settings). `admin`/`oidc`/`license` se reportan como
avisos explícitos (admin ya va por CLI; OIDC/licencia son del
servicio original). Claves top-level desconocidas se rechazan.

### Catálogo firmado (services/catalog-sync.ts)

Feed público y verificable: `GET https://api.freellmapi.co/v1/latest`
(monthly gratis sin licencia; Bearer premium si consta), firma
Ed25519 en `x-catalog-signature` contra la clave pública fijada del
original; sin firma o firma mala se descarta. Sync **manual** con
botón en /datos (sin scheduler). Se aplican chat `models`,
`embedding_models` y `quirks` con las reglas del original
(source=user/gollm ganan y no se pisan, descubierto se adopta,
enabled: deshabilitar local gana y el catálogo nunca rehabilita,
tombstones respetados, fallback solo añade al final, favoritos en
settings intactos, poda solo source=catalog enrutables). Plataformas
que gollm no enruta se cuentan skippedUnknownPlatform; filas
media/search/decision/specialist no se aplican (superficies no
construidas; search sigue aparcado por orden del dueño) y se
cuentan en el detalle. Bookkeeping en settings como el original
(catalog_applied_version/tier/json, last_sync_ms, last_error).
Desviaciones: validación de forma más débil que la del original
(sin problemas por ruta) y capacidades por defecto vision=0/
tools=1 si el catálogo omite (el original rellena desde docs del
proveedor).

### Correcciones visuales de la misma entrega

- **Paginación**: Halogen no expone ventana de páginas. Evidencia:
  `table.Table` ofrece Paginated/SimplePaginate/CursorPaginate/
  ExtremePaginationLinks sin onEachSide; el framework
  `pagination.Paginator.OnEachSide` existe (defecto 3) y con
  `last < 14` muestra todas (1-12), pero Halogen nunca lo llama ni
  lo expone. Vía soportada más cercana aplicada a los 5 recursos
  (Modelos, API Keys, Perfiles, Orden auto, Modelos de perfil):
  `SimplePaginate().ExtremePaginationLinks()` = anterior/siguiente +
  primera página, **cero números** (dentro del máximo ~4 pedido).
  Coste: sin total ni salto por número ni enlace a última.
  Verificado en props servidos: sin `links` ni `total` en los 5.
- **Favorito solo icono**: acción `toggle-favorite` con
  `IconButton`, icono `star`, label solo `★`/`☆`, tooltip «Marcar o
  quitar favorito», color warning si favorito y gray si no.
  Verificado en props: `view:iconButton`, `icon:star`,
  `label:☆`, y el HTML no contiene «Marcar favorito» ni «Quitar
  favorito» como texto de botón.

### Verificación (números exactos)

- `go vet ./...` limpio. Tests nuevos `internal/portability`:
  **6 PASS** (golden env/csv/json byte a byte, parser, round-trip
  json/env/csv export→preview→import-selected en BD copia con
  descifrado igual incluido custom base_url y reimport sin
  duplicar custom, backup/restore + fingerprint 409 + sentencia
  excluida 400, declarativa, catálogo preserva estado local).
  Suite completa: todo PASS salvo el fallo preexistente
  TestTheWelcomePageRenders (§22).
- En vivo sobre **copia** de la BD real (keys falsas; las reales
  nunca exportadas) en 127.0.0.1:8100: invitado /datos 302→/login;
  export con contraseña mala 401; export json 496 B / env 299 B /
  csv 294 B con disposition correcta; healthy=1 key; preview del
  env exportado total 5, duplicados 5, plataformas
  custom/custom/groq/groq/tokenharbor; import-selected imported 2
  (custom pooled) + 3 errores Duplicate; backup creado 201
  (34 tablas, 448.035 B), descarga 447.998 B con cabecera exacta
  (schema 64 migrations, fingerprint sha256:42ad… de la copia);
  restore con fingerprint alterado 409 sin tocar datos; restore
  sin confirmación 400; restore subido 200 con snapshot
  pre-restore; declarativa 200 (1 key, routing); catálogo real
  firmado aplicado en la copia: versión 2026.12.19 monthly,
  updated 30, inserted 85, removed 88, skippedUnknownPlatform 483,
  quirks 226, 48 filas media/search/decision/specialist no
  aplicadas; modelos 116→101 (catalog 93 + gollm 8 intactas),
  keys 6, users 1, settings 20, backups 2.
- **Verificación cruzada con el código original** (Node, referencia
  c40b958, solo lectura): su `parseKeysFromFile` sobre los tres
  archivos exportados por gollm detecta
  json [custom,custom,groq,groq,tokenharbor],
  env [custom,custom,groq,groq,null] (tokenharbor desconocido,
  extensión documentada), csv [custom,custom,groq,groq,tokenharbor],
  skipped [] en los tres. El backup generado con código original
  no se ejecutó (services/backups.ts importa db/index completo);
  el formato se verificó por cabecera/dump dorado y restore propio.
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  73.164.800 bytes. Servidor real relanzado en 127.0.0.1:8099 con
  la BD real (sin sync de catálogo ni export sobre ella).
  Sin commit/push.

Pendiente: scheduler de backups + poda, sondeo de dimensiones
embedding en import custom, superficies media/search (search solo
cuando el dueño lo pida), y bloque 5 (analytics, cambio de
contraseña, despliegue VPS).

Correcciones visuales posteriores de la misma entrega (Modelos):
orden por defecto estable plataforma A→Z, nombre A→Z, id
(`DefaultSortBy`); sin columna Plataforma (el provider no va como
columna, como en el original; queda el filtro Plataforma y la
búsqueda encuentra por plataforma/model_id vía SearchableBy), sin
columna TokenHarbor y sin columna ★ duplicada (queda solo la acción
estrella solo-icono); el estado vigente/no vigente va como
descripción discreta bajo el nombre solo en filas TokenHarbor.
Verificado en props: columnas stars/id/display_name/contexto/RPM/
RPD/habilitado/tools/visión, primera página Cerebras→Cloudflare
alfabético, búsqueda tokenharbor = 8 filas con descripción
vigente/no vigente en `$cells.display_name`. Orden auto sigue por
prioridad ascendente y el picker del playground por plataforma/
nombre. Binario final 73.166.848 bytes, servidor real en
127.0.0.1:8099.

## 24. Bloque 5 acotado: analytics, cambio de contraseña, checklist VPS (2026-12-19)

### Uso (analytics)

Página propia `/uso` (sidebar «Uso», icono activity, sort 6; top-level
como Playground/Datos para navegar a pantalla completa), solo
lectura sobre `requests` sin tablas nuevas: ventana 7/30 días
(días UTC, `created_at` es datetime('now')), peticiones, tasa de
éxito, tokens entrada+salida, latencia media y p95 (nearest-rank,
en Go: SQLite no tiene percentil), por día con días sin tráfico en
cero, por plataforma, top 10 modelos servidos y últimos 10 errores.
Agregados en `internal/analytics` (una consulta por bloque).
Widgets del dashboard intactos.

### Cambio de contraseña

Página propia `/cuenta` (sidebar «Cuenta», icono user, sort 8):
contraseña actual + nueva + confirmación. Verifica scrypt contra
`users`, guarda hash nuevo en el formato original
`scrypt$saltHex$hashHex` (`gollmauth.ChangePassword`) y revoca las
demás sesiones del usuario en `sessions`, conservando la actual
(el guard del framework se refresca con la huella nueva). Mínimo 4
caracteres; menos de 8 avisa pero no bloquea (el demo local es
corto a propósito). Actual incorrecta: 401. Sin imprimir
contraseñas en ningún log.

### Checklist de despliegue VPS (documental, nada desplegado)

1. **Artefactos**: binario estático `CGO_ENABLED=0 go build
   -ldflags "-s -w"` (Linux amd64/arm64 según el VPS, cross-compile
   desde cualquier máquina) + `.env` + `storage/` persistente. Nada
   más: sin Node, sin CLI Laravel, sin build de frontend.
2. **Backup antes de mover**: en Datos, crear y descargar backup
   (formato original, §23) y guardar también el archivo
   `.encryption-key` actual o su valor: sin esa clave las API keys
   cifradas de la BD no descifran en el VPS.
3. **.env de producción**: `APP_ENV=production`, `APP_DEBUG=false`,
   `APP_URL=https://tu-dominio`, `APP_KEY` nuevo
   (`gollm-api key:generate` o copiar el actual si se mueven
   sesiones), `DATABASE_URL=sqlite:storage/gollm.db`,
   `SESSION_DRIVER=cookie`, `CACHE_STORE=memory` y
   **`ENCRYPTION_KEY` obligatoria** (64 hex = la misma clave con la
   que se cifraron las keys; en producción no se lee
   `.encryption-key` del disco). Permisos 600 al `.env`.
4. **Datos**: copiar `storage/gollm.db` (o restaurar el backup del
   paso 2 desde Datos) y dejar `storage/` escribible solo por el
   usuario del servicio. Las 64 migraciones se auto-aplican al
   arrancar; una BD Nivel B existente arranca tal cual.
5. **Admin**: si la BD va vacía, `gollm-api gollm:create-admin
   --username <u> --password <p>` antes del primer arranque
   público. Si se mueve la BD actual: entrar en `/cuenta` y
   **cambiar demo/demo por una contraseña larga** antes de exponer
   el puerto; el cambio revoca las demás sesiones.
6. **Proceso**: `gollm-api serve --host 127.0.0.1 --port 8099` bajo
   systemd (Restart=on-failure, User= sin privilegios,
   WorkingDirectory= la carpeta con .env y storage/). Solo
   localhost: el exterior entra por el proxy.
7. **Reverse proxy TLS** (ejemplo Caddy, HTTPS automático):
   ```
   tu-dominio {
       reverse_proxy 127.0.0.1:8099
   }
   ```
   Con nginx: `proxy_pass http://127.0.0.1:8099;` +
   `proxy_set_header Host $host;` +
   `proxy_set_header X-Forwarded-Proto $scheme;` y
   `proxy_buffering off;` (streaming SSE del playground y /v1).
   En producción la cookie de sesión sale Secure aunque el proxy
   hable HTTP con el binario.
8. **Comprobación**: `/up` 200, login, dashboard con widget
   TokenHarbor, `/playground` responde, `/v1/models` con la key
   unificada, `/uso` con números, backup nuevo descargado y
   guardado fuera del VPS.
9. **Pendientes conocidos al desplegar**: iconos Lucide por CDN en
   Playground/Datos/Uso/Cuenta/login exigen internet en el
   navegador (embeber los SVG es la alternativa autónoma);
   búsqueda sigue aparcada hasta que el dueño la pida.

### Verificación (números exactos)

- `go vet ./...` limpio. Tests: `internal/analytics` 1 PASS
  (agregados 7/30 días, buckets, plataforma/modelo, error
  reciente, p95), `internal/gollmauth` PASS con
  TestChangePassword nuevo (actual mala rechazada, revocada 1
  sesión ajena, la actual vive, hash formato original, vieja deja
  de verificar), `admin` PASS.
- Binario estático nuevo: 73.216.000 bytes.
- En vivo sobre **copia** de la BD real (puerto 8101, 2 requests
  sembradas, total 8): invitado /uso 302→/login; login demo 302;
  /uso?days=7 200 con 8 peticiones, plataforma y error sembrado
  visibles; /uso?days=30 200; /admin 200 con Uso y Cuenta en la
  navegación; /cuenta 200; cambio con actual mala 401; cambio
  correcto 200 y sesión conservada (/cuenta 200); logout;
  login con la vieja 401; login con la nueva 302→/admin. La
  contraseña real demo no se tocó: el cambio fue solo en la copia.

## 25. Sidebar en páginas propias, modal de key, endpoints, marca GoLLM-API y git (2026-12-19)

- **Shell común** (`internal/shell`): las páginas propias top-level (Datos, Uso, Cuenta) llevan el mismo sidebar que el panel Halogen — marca, mismas entradas y orden (Panel, Playground, API Keys, Modelos, Perfiles, Orden auto, Modelos de perfil, Uso, Datos, Cuenta), iconos Lucide CDN fijado, activo por página, cerrar sesión, drawer móvil con backdrop. Playground integra la navegación completa en su sidebar existente, encima de Conversaciones, sin romperla. Motivo de páginas propias: §19 (Halogen trata URLs bajo /admin como visitas Inertia).
- **Key unificada en modal con Copiar**: revelar/regenerar vive en Cuenta (`/cuenta#clave-revelar|#clave-regenerar`, acciones del dashboard redirigen ahí). Modal propio: reauth por contraseña (scrypt) → campo de solo lectura con la key + botón Copiar con confirmación «Copiada»; regenerar avisa que la actual muere al instante y muestra la nueva en el mismo modal. Evidencia Halogen: su modal de acción recoge la contraseña pero el resultado es una notificación sin botón copiar; `form.TextInput.Copyable()` existe pero pre-rellenarlo pondría la key en claro en los props antes del reauth. La key solo viaja en la respuesta JSON al POST reautenticado (`/cuenta/key/reveal|regenerate`); nunca en markup ni logs.
- **Endpoints de conexión** en la sección Key unificada de Cuenta, como en el original: Base URL OpenAI-compatible (origen actual + `/v1`) y Base URL Anthropic (origen actual sin `/v1`), cada una con botón Copiar, construidas en el navegador desde `location.origin` (localhost:8099 hoy, dominio en VPS mañana, nada hardcodeado), más la receta Base URL / API Key / Modelo `auto`.
- **Marca visible «GoLLM-API»** con esa capitalización: BrandName y título del dashboard, login, títulos y sidebar de Playground/Datos/Uso/Cuenta y shell. Carpeta, binario, módulo, comandos y rutas no se renombran.
- **Control de versiones (orden del dueño, 2026-12-19)**: repo git fresco propio de GoLLM-API, sin arrastrar el historial del esqueleto laravel/go (origen: clon de `laravel/go` rama `0.x` commit `595768d`, §12). Cada ronda/cambio verificado = commit; **sin push salvo orden expresa**. `.gitignore` excluye `.env`, `storage/` (BDs, binario, logs, `.encryption-key`, artefactos), `*.db*`, `*.exe`, `node_modules`.
## 26. Playground completo, estrategias de perfil y caps opcionales (2026-12-19)

### Markdown en el playground

- Render **server-side**: `POST /playground/render {text}` (con sesión,
  límite 1 MB) devuelve HTML saneado. Motor goldmark GFM (tablas,
  strikethrough, task lists, linkify) sin `html.WithUnsafe` —el HTML
  crudo del modelo se omite— más bluemonday con allowlist como
  segundo sanitizador: solo p/br/hr/h1-h6/ul/ol/li/blockquote/pre/code/
  em/strong/del/s/tabla/a/input checkbox deshabilitado; enlaces solo
  http/https/mailto con `rel="nofollow noreferrer noopener"`; **sin
  `<img>`** (píxel de rastreo; se pierde el alt, deliberado).
- La página pinta las burbujas del asistente (historial y streaming)
  vía ese endpoint; usuario y razonamiento siguen en texto plano y
  cualquier error de render vuelve a texto plano. En streaming se
  re-renderiza el acumulado con throttle de 300 ms y guard de
  secuencia, con render final al `done`, para no romper el formato al
  completar. Cada bloque de código lleva botón «Copiar»/«Copiado».

### Adjuntos PDF

- Parser mínimo puro Go, sin dependencia nueva
  (`internal/playground/pdf.go`): streams FlateDecode y sin comprimir,
  operadores Tj/TJ/`'`/`"`, saltos Td/TD/T*/Tm/ET, strings literales
  con escapes/octal y paréntesis anidados, hex strings, UTF-16BE con
  BOM, WinAnsi y **ToUnicode CMaps** (beginbfchar/beginbfrange,
  códigos de 1 y 2 bytes); en TJ un gap < −250 cuenta como espacio.
- Límites documentados en el código: sin OCR —un PDF escaneado sin
  capa de texto da error claro («no se encontró texto extraíble»)—,
  sin reconstrucción de layout (orden de stream), PDF cifrado
  (`/Encrypt`) rechazado y encodings exóticos sin ToUnicode pueden
  salir mal.
- Máx 4 PDF por mensaje y 10 MB decodificados por PDF; el texto
  extraído se capa a 100 KB (corte seguro en runes, con marca de
  truncado) y va inline igual que un archivo de texto
  (`[Adjunto: nombre.pdf]` + bloque), así que persiste en el transcript sin
  cambio de esquema —el original no tiene PDF—. Chip con icono
  `file-type`, nombre y tamaño; `accept` incluye
  `application/pdf,.pdf`.

### Renombrar conversación y meta round-trip

- Botón lápiz en cada fila de conversación; `PUT
  /playground/conversations/{id} {title}` (como el PUT del original):
  trim, vacío rechazado, máx 200 runes, mueve `updated_at_ms`,
  401/400/404 según el caso. Persiste en `playground_conversations`.
- `Message` y `Meta` conservan verbatim todo campo desconocido
  (`Extra map[string]json.RawMessage` con marshal/unmarshal propios):
  `fallbackAttempts`, `fusionPanel`, `fusionJudge`, `webSearch` y
  campos futuros sobreviven al guardar y recargar. Solo se descartan
  los efímeros que el original también quita al almacenar:
  `streaming`, `pauseInfo` y `meta.fusionStreaming`.

### Estrategias de perfil y keywords

- `routing_strategy` ya rutea en `auto:<perfil>` con la fórmula del
  original (`server/src/services/scoring.ts` + `router.ts`):
  presets balanced {.50,.25,.25}, smartest {.35,.10,.55}, fastest
  {.35,.55,.10}, reliable {.70,.15,.15} sobre
  (fiabilidad, velocidad, inteligencia);
  `effective = base × headroom × rateLimitFactor`. Fiabilidad =
  Thompson draw de Beta(éxitos+1, fallos+1) con stats de 7 días,
  decay half-life 2 días, excluyendo `canceled` y fallos
  `key_scoped`. Velocidad = throughput `1-exp(-tok/s/60)` (0.6) +
  TTFB (0.4; 1 si ≤300 ms, 0 si ≥5000 ms), prior 0.6 sin medir.
  Inteligencia = `tier*1000 - sqrt(rank)*31` normalizada min-max en
  la cadena. Headroom = el peor entre presupuesto mensual
  (`parseBudget(monthly_token_budget)` × keys utilizables vs tokens
  del mes; `parseBudget` portado con sus reglas de unidades) y
  ventana rate-limit (utilización rpm/rpd/tpm/tpd de la key con más
  headroom): 1 si queda ≥20%, lineal hasta 0.1 en 0. Penalización
  viva en memoria como el original: 429 = +3 posiciones, otro fallo
  upstream = +1, éxito = −1, cap 10, decay 1 cada 2 min;
  `rateLimitFactor` 1..0.4. `priority` (y vacío/desconocida) = rank
  denso + penalización. Después siguen el filtro de key utilizable y
  la preferencia de visión existentes, preservando el orden.
- Keywords include/exclude se aplican al elegir candidatos:
  substrings case-insensitive del `model_id`, sin regex; con include,
  solo rutean coincidencias; exclude veta siempre. Si la regla deja
  0 candidatos habiendo cadena, 503 `profile_keywords_empty`. El
  panel valida y normaliza al guardar (enum de estrategia,
  minúsculas, dedupe, máx 20 keywords de 40 chars, vacío = NULL).
- **Desviaciones frente al original** (documentadas en el código):
  solo el preset del perfil —sin estrategia global/custom/decision/
  peak-hours/task-type/community prior/explore/reliability floor;
  vacío = priority, no hereda el `balanced` global—; los timeouts no
  arrastran el eje de velocidad; las keywords filtran candidatos al
  rutear en vez de aplicar membresía de cadena (más estricto con
  filas manuales que no coinciden, no añade coincidencias ausentes;
  exclude solo sí filtra); la elegibilidad de keys para headroom es
  simplificada (habilitadas, sin scope de modelo).

### Caps mensuales opcionales (corrección del dueño)

- «Cap mensual de peticiones» y «Cap mensual de tokens» ya no
  bloquean el guardado: son opcionales, vacío = sin cap (se guarda
  0), con placeholder y ayuda «Opcional, vacío = sin límite», como
  el original, que no pide datos que el usuario no conoce (caso
  TokenHarbor). Mecanismo: los campos del modelo pasan a `*int64`
  (nullable ⇒ Halogen no exige valor en el number input; props
  verificadas `"nullable":true,"required":false`), `Integer().
  MinValue(0)`, y el guardado convierte nil/negativo a 0. La tabla
  muestra «sin límite».
- **Bug latente encontrado al verificar la edición**: Halogen pasa a
  `SaveRecordFunc` el registro **como está almacenado** más los
  valores nuevos del formulario en `db.Values`; el código ignoraba
  `values` y re-guardaba la fila vieja, así que editar una API key
  o un perfil no cambiaba nada (303 sin error). Corregido aplicando
  los valores del formulario sobre el registro antes de guardar
  (`applyAPIKeyValues`/`applyProfileValues` en `admin/resources.go`).

### Bug auto:Default sin key utilizable (diagnóstico y raíz)

- Síntoma en vivo: «Auto · perfil Default» respondía «ningún modelo
  del perfil Default tiene una API key utilizable» con key
  TokenHarbor válida, mientras el `auto` pelado sí ruteaba.
  Diagnóstico en BD real (solo lectura): Default
  (`auto_include_new_models = 1`) tenía cadena de 108 modelos —los
  del catálogo original— y **ningún** modelo TokenHarbor en
  `profile_models`; los 4 `:free` sembrados (ids 152-155) solo
  estaban en `fallback_config` (prioridades 138-141), y las únicas
  keys eran 3 de TokenHarbor. La cadena del perfil no veía ningún
  modelo con key.
- Raíz: faltaba el backfill del original
  (`services/profile-models.ts`: `ensureModelInProfiles` /
  `ensureAllModelsInProfiles`, llamados al registrar modelos y tras
  cada catalog sync). Existía en `internal/portability` para
  import/catalog, pero el sembrado TokenHarbor y el arranque no lo
  llamaban.
- Corrección: el backfill vive ahora en `internal/llmapi`
  (`profiles.go`, una sola implementación; portability delega) y se
  llama al sembrar cada modelo TokenHarbor (boot y sync de
  allowance en runtime) y en cada arranque
  (`EnsureAllModelsInProfiles` tras el sembrado), reparando BDs
  existentes. Semántica del original: entran las cadenas con
  `auto_include_new_models = 1` y las que tienen regla de keywords
  (solo coincidencias); una cadena curada sin regla no se rellena;
  las filas existentes no se tocan (apagado a mano sigue apagado);
  los nuevos se añaden tras las prioridades actuales con el
  `enabled`/`disabled_by_retirement` de su fila fallback.

### Editar mensajes y regenerar

- **Editar** (icono lápiz en cada mensaje propio): textarea en la
  burbuja, «Guardar y reenviar» trunca la conversación desde ese
  mensaje —DOM y servidor (`editIndex` en `POST /playground/chat`)—
  y responde de nuevo, como los chats. Los adjuntos de imagen del
  mensaje editado se conservan (`attachment:<sha256>` sigue en el
  transcript); el texto inline de archivos/PDF forma parte del
  contenido editable. Editar un mensaje que no es propio o fuera de
  rango es error claro.
- **Regenerar** (icono `refresh-cw` en la última respuesta):
  `regenerate: true` descarta solo la última respuesta del
  asistente y contesta la misma historia, reemplazándola sin
  duplicar el historial. Adjuntos/texto del composer no viajan.
- Todo persiste en `playground_conversations` en el formato
  original; al terminar cada turno la página recarga la
  conversación guardada para que índices y acciones queden exactos.

### Verificación (números exactos)

- `go vet ./...` limpio. `go test ./... -count=1`: todo `ok` salvo el
  fallo preexistente `TestTheWelcomePageRenders` en
  `app/tests/feature` (welcome/Inertia, §22). Paquetes tocados
  (`internal/playground`, `internal/llmapi`, `handlers/playground`,
  `admin`, `internal/portability`): **67 PASS, 0 FAIL**, incluidos
  markdown que sanitiza,
  PDF texto/ToUnicode/inline + escaneado con error, rename que
  persiste, meta round-trip, estrategias que ordenan distinto a
  prioridad, keywords que filtran, `ParseBudget`, ciclo de
  penalización, caps opcionales, sembrados que entran a la cadena
  Default (y backfill que respeta curados/keywords/apagados a
  mano), editar que trunca conservando adjuntos y regenerar que
  reemplaza sin duplicar.
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  **73.342.976 bytes** (copia y real, mismo tamaño).
- En vivo sobre **copia** de la BD real (puerto 8101, keys reales
  deshabilitadas en la copia, mock OpenAI-compatible en 18099; sin
  gastar cuota real): login demo 302; `/playground` 200 con
  marcadores `application/pdf`, `/playground/render`, «Renombrar»,
  `codewrap`, `file-type`; render sanitiza (`<h1>T</h1>`, sin
  `<script>` ni `javascript:`); chat con PDF en streaming hasta
  `done` y el mock vio el texto extraído y el nombre
  `informe.pdf`; rename por HTTP 200 y persiste en la lista;
  continuar una conversación con meta conserva `fusionPanel`,
  `fusionJudge`, `webSearch` y `fallbackAttempts` en BD;
  `auto:r26` (fastest + include `flash`) sirvió `mock-quick-flash`
  —reordenó sobre el orden manual y las keywords excluyeron al
  modelo Frontier sin «flash»—; crear key TokenHarbor sin caps
  guarda con caps 0/0; editar sin caps guarda, editar con caps
  100/5000 guarda y vaciarlos vuelve a 0/0; editar perfil guarda
  estrategia y keywords (y se restauró). Copia y mock apagados al
  terminar.
- BD real relanzada con el binario nuevo en 127.0.0.1:8099 y
  **dejada corriendo**: `/up` 200, login demo 302→/admin,
  `/playground` 200, `/admin` 200, `/admin/api-keys/create` 200 con
  «Opcional, vacío = sin límite». Sin chatear contra providers
  reales.
- Sin captura visual: no hay navegador headless en la ThinkPad;
  verificación en markup/props como en rondas previas. Pendientes:
  PDF sin OCR ni layout, estrategia global/custom/decision del
  original no implementadas, búsqueda sigue aparcada hasta que el
  dueño la pida.

## 27. Ronda B: backups automáticos, declarativa completa, media y correcciones del playground (2026-12-19)

### Backup scheduler

- Scheduler en proceso como el original (`services/backups.ts`):
  tick inmediato + cada 60 s solo en `serve`, lee
  `settings.backup_schedule` (`{enabled,time,intervalDays,backupPath}`,
  la clave del original: un schedule escrito por cualquiera de los
  dos binarios lo honra el otro), dispara a/después de la hora
  local una vez por `intervalDays`, marca `backup_last_run_day`
  antes de escribir (un fallo no reintenta cada minuto) y crea el
  dump formato 1 existente con source `scheduled`
  (`auto-backup-*`).
- Retención: poda solo `scheduled`+`pre-update`, nunca
  manual/pre-restore. Resolución: env `AUTO_BACKUP_DUMP_RETENTION`
  (original) > `settings.gollm_backup_retention` (nuevo, editable
  desde Datos; la clave `gollm_*` mantiene la igualdad Level B) >
  10; 0 conserva todos. La poda corre tras cada dump automático.
- Datos: controles de activado/hora/cada N días/retención, con
  último backup, último día y próximo disparo visibles
  (`GET/PUT /datos/backups/schedule`). Guardar desde la UI no
  borra un `backupPath` guardado (la UI no lo edita).

### Config declarativa completa (admin/oidc/license)

- `admin`: crea la primera cuenta solo con `users` vacía (scrypt
  formato original); si ya hay cuenta, warning exacto del
  original `admin: a dashboard account already exists — entry
  ignored`. Email válido + password ≥8, schema estricto.
- `oidc`: schema estricto del original completo, validado y
  almacenado en `settings.gollm_oidc_config` con el
  `clientSecret` cifrado (AES-256-GCM Level B, nunca en claro ni
  devuelto). **Desviación exacta:** no hay login OIDC portado; el
  documento almacenado es lo que leerá un futuro login OIDC y la
  UI/notas lo dicen sin fingir que funciona. El original lo guarda
  en memoria desde env en cada boot; aquí persiste en settings.
- `license`: validación como el original
  (`POST {catalogBase}/v1/license/activate`); misma key ya
  almacenada = idempotente sin red; inalcanzable o rechazada =
  warning y settings intactos; aceptada guarda
  `premium_license_key` + `premium_license_status` (claves del
  original), así el próximo sync de catálogo va por el tier live.
  **Desviaciones:** la activación es síncrona en el apply (con
  reauth en Datos o en boot), no desacoplada como el original, y
  no dispara catalog sync automático: el sync sigue manual desde
  Datos.
- Boot: `FREEAPI_CONFIG_JSON` gana sobre `FREEAPI_CONFIG_PATH`,
  aplicado solo en `serve`. **Desviación:** un error de config en
  boot avisa por log y sigue sirviendo; el original detiene el
  boot. Un typo no debe tumbar el VPS.

### Media (imagen/audio/transcripción)

- Endpoints del original sobre `media_models`:
  `POST /v1/images/generations` (`auto`/omitido recorre la cadena
  image, `model_id` concreto fija, `n` 1–4, `size`, `image` para
  edición, `response_format` url/b64_json con conversión entre
  ambos, respuesta `{created,data,model,provider}`),
  `POST /v1/audio/speech` (bytes crudos + `X-Provider`/`X-Model`)
  y `POST /v1/audio/transcriptions` (multipart, cap 25 MB,
  `whisper-1`/`auto` alias de cadena, json/text/verbose_json/vtt,
  `srt` rechazado 400 `unsupported_format`, temperature 0–1, sin
  filas 503 `no_transcription_models`).
- Routing como `services/media.ts`: cadena por modalidad en orden
  de prioridad, failover entre providers y entre keys solo en
  401/402/403/429, 429 con cooldown en `rate_limit_cooldowns`,
  cada intento en `requests` con `request_type` = modalidad y
  `media_model_db_id` (y `model_db_id` NULL, como el original).
  Sin key usable: 503 `no_key_available` claro; pin desconocido
  400 `unknown_model`; errores de cadena conservan 400/413/429 y
  el resto colapsa a 502.
- **Desviación de alcance:** el original trae ~30 adaptadores
  media nativos (Blaze, AI Horde, Speechify, Rime, Apify, HF
  Spaces…); GoLLM-API usa **un adaptador genérico
  OpenAI-compatible** (`{base}/images/generations`,
  `{base}/audio/speech`, `{base}/audio/transcriptions` con
  Bearer) para endpoints custom y plataformas del registry cuya
  API media habla esa forma (groq, mistral, pollinations, google,
  nvidia, cohere, cloudflare account-scoped, siliconflow,
  openrouter…). Una fila sin ruta genérica responde 501
  `media_adapter_unavailable` en vez de fingir. Video, search,
  decision y specialist siguen sin construir (search aparcado por
  el dueño).
- Catálogo: las filas media image/audio y `transcriptionModels`
  enrutables genéricamente ahora se aplican a `media_models`
  (priority de `intelligenceRank`/propia, `mediaNote`/`quotaLabel`
  a `quota_label`, `requestStyle` y metadatos de transcripción a
  `meta_json`); fila `user` intacta, disable local gana,
  tombstones `kind='media'` respetados, transcripción dedicada
  gana sobre el listing legacy audio, poda solo de filas catalog
  de modalidades gestionadas en plataformas enrutables. Las no
  enrutables cuentan como skipped; video/search/decision/
  specialist se siguen contando sin aplicar.
- Panel: recurso Halogen «Modelos media» (`/admin/media-models`,
  crear/editar/borrar/toggle, filtros por modalidad/enabled);
  custom exige key con `base_url` y guarda `endpoint_scope` =
  base_url; el sidebar de las páginas propias y del playground lo
  incluye entre Modelos de perfil y Uso.

### Import custom: clasificación + probe de embeddings

- Clasificación por tokens del id como el original (nunca
  substring crudo, salvo la regla `/embedding/i` del import):
  embedding/transcription/audio TTS/image van a
  `embedding_models`/`media_models` contra la key del endpoint
  (`source='user'`, `quota_label='custom endpoint'`); video se
  reporta por modelo con el error del original; chat sigue
  default (`sdk-…`, `tootsie` no se clasifican media).
- Probe de embeddings como el original: si el modelo ya está
  registrado se reutiliza la dimensión almacenada sin sondear; si
  es nuevo, `POST {base}/embeddings` con
  `input:["dimension probe"]` y la key del endpoint, dimensión =
  longitud del primer vector (float o base64 float32). Familia a
  otra dimensión = error por modelo, nunca se mezclan espacios.
  Un fallo salta ese modelo; la key ya importó.

### Playground: iconos, sin historial y SyntaxError

- **Causa raíz de los iconos desaparecidos** (consola del dueño):
  `Uncaught SyntaxError: Unexpected token '}'`. La ronda A dejó
  una cola huérfana del handler de envío duplicado tras el
  `onsubmit` del composer (2.604 bytes: el cuerpo viejo de
  streaming empezando a mitad de función), que mataba el script
  entero antes de `createIcons`: sin iconos Lucide (sidebar,
  adjuntar, enviar) y sin JS del playground. Eliminada la cola;
  queda un solo camino `streamReply`.
- Corrección de raíz y autonomía: **todos** los iconos del
  playground son SVG Lucide inline embebidos en el HTML Go
  (sidebar, adjuntar `paperclip`, enviar `arrow-up`, system,
  menú, Nueva, logout) y los creados por JS (editar `pencil`,
  regenerar `refresh-cw`, copiar `copy`/`check`, chips
  `file-type`/`file-text`/`x`) se sustituyen desde un mapa
  `ICON_SVG` embebido. Sin CDN: ningún icono depende de unpkg ni
  de que `createIcons` corra tras un re-render.
- **Sin historial:** eliminadas la lista de conversaciones, el
  renombrar en lista y su JS; solo queda «Nueva conversación»,
  que borra la anterior en el servidor (con sus adjuntos) y abre
  una limpia. La conversación actual sigue persistiendo en
  `playground_conversations` y se reabre al entrar; la API de
  conversaciones/rename/delete no se tocó.
- Verificación que lo hubiera cazado, añadida:
  `TestInlineJavaScriptParses` extrae cada `<script>` inline de
  las páginas propias (playground, datos, uso, cuenta, login,
  shell) y le pasa `node --check` (7 scripts); en vivo se
  extrajo el JS **servido** de login/playground/datos/uso/cuenta
  y se parseó igual. Sin errores de sintaxis es criterio de
  cierre.

### Verificación (números exactos)

- `go vet ./...` limpio. `go test ./...`: todo `ok` salvo el
  fallo preexistente `TestTheWelcomePageRenders`
  (welcome/Inertia, §22). Paquetes tocados (portability, llmapi,
  handlers/playground, admin, internal/playground): **76 PASS,
  0 FAIL**, incluidos scheduler due/next/retención/poda/tick,
  declarativa admin/oidc/license con mock (idempotencia sin
  segunda llamada, secreto nunca en claro, schema inválida sin
  escribir), catálogo media (user intacta, disable local,
  poda, no enrutable skipped), clasificación+probe de import
  (dimensión sondeada, reimport sin segundo probe), media
  imagen/audio/transcripción con failover 429, formatos y
  logging, y playground sin historial/iconos inline.
  `TestInlineJavaScriptParses`: 7 scripts inline parsean.
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  **74.113.536 bytes**.
- En vivo sobre **copia** de la BD real (puerto 8101, keys reales
  deshabilitadas en la copia, mock OpenAI-compatible en 8199 con
  images/speech/transcriptions/embeddings/chat/license; sin
  gastar cuota real): **60 checks OK, 0 FAIL** en tres fases —
  login/admin/media-models/datos/playground/uso/cuenta 200;
  declarativa de boot por env (oidc almacenado sin secreto en
  claro, license activada contra mock 1 llamada, admin no pisó
  la cuenta existente) y por Datos con reauth (oidc+license
  aplicados, notas de desviación, reauth mala 401); import
  custom con probe (dims=5, 1 probe, 3 filas media, video con
  error por modelo); `/v1` imagen auto con provider/model, pin
  desconocido 400, speech bytes+content-type+`X-Provider`,
  transcripción json/verbose_json/vtt/text 200 y `srt` 400, sin
  auth 401, `requests` con los tres tipos media y
  `media_model_db_id`; playground chat con adjunto persiste,
  Nueva (DELETE) borra conversación y adjuntos y el siguiente
  chat crea una nueva; scheduler con schedule due + retención 2
  al reiniciar la copia: creó `auto-backup-*.sql`, podó el
  scheduled viejo, manual intacto, `backup_last_run_day` de hoy
  y último/próximo visibles en Datos. Más **12 checks** de JS
  servido parseando en login/playground/datos/uso/cuenta e
  iconos inline presentes, y chat del playground OK tras el fix
  de sintaxis. Copia y mock apagados al terminar.
- BD real relanzada con el binario nuevo en 127.0.0.1:8099 y
  **dejada corriendo** (verificación al cierre de la ronda).
  Sin chatear contra providers reales ni sincronizar el catálogo
  real; la BD real no se tocó salvo relanzar el servidor.
- Pendientes/desviaciones que quedan: login OIDC no portado
  (config almacenada y validada), adaptadores media nativos no
  portados (genérico OpenAI-compatible), video/search/decision/
  specialist sin construir, catalog sync manual (la license no
  lo dispara), activación de license síncrona, error de config
  declarativa en boot avisa en vez de detener. Sin captura
  visual: no hay navegador headless en la ThinkPad; verificación
  en markup servido + JS parseado como en rondas previas.

## 28. Ronda C — providers de búsqueda + correcciones UI del playground (2026-12-19)

### Diseño (del original, reimplementado en Go)

- Endpoints públicos con la key unificada (mismo auth Bearer de
  `/v1`): `POST /v1/search` y `GET /v1/search/engines`.
  Request: `query` obligatorio no vacío; `max_results` opcional
  (default 5, clamp 1..20), `topic` `general|news`,
  `include_answer` bool, `engine` opcional (omitido/`auto` recorre
  la cadena; otro valor fija ese engine id). Respuesta:
  `{query, answer?, results:[{title,url,content,score}], provider,
  engine}`; contenido recortado a 1500 caracteres, entidades HTML
  decodificadas, motores sin score reciben score por rango
  (1.0 descendente). Engines: `{object:"list", data:[{id,
  object:"search_engine", provider, name, available}]}` solo
  habilitados; `available` = hay key sana. Errores con el sobre
  del original `{error:{message:"search error: ...", type,
  code?}}`: validación `invalid_request_error`, sin setup usable
  503 `no_search_keys` (con guía según estado local: keys rotas,
  key guardada sin motor instalado, motores apagados, catálogo
  vacío, remedio keyless), todo en cooldown 429
  `search_keys_cooling_down`, presupuesto mensual agotado 429
  `quota_exceeded`, fallo de cadena 502 (429 se conserva).
- Motores = filas `media_models` con `modality='search'`
  (`model_id` = engine id, p. ej. `tavily-search`); las keys viven
  en el pool normal `api_keys`. Plataformas del original, en su
  orden: tavily, exa, firecrawl, linkup, parallel, serpsearch,
  keenable, brave, outcrawl, tinyfish. Parallel y Keenable son
  keyless: la key centinela `no-key` usa el endpoint anónimo
  (Parallel por MCP `tools/call web_search` con unwrap SSE;
  Keenable `POST /search/public`) y una key real cambia a la API
  con key. Relays custom hablan la forma Tavily en
  `POST {base_url}/search`, atados por `media_models.key_id`.
- Adaptadores nativos por plataforma (forma exacta del original):
  Tavily/custom Bearer; SerpSearch GET `/search|/news` con
  validación estricta; Brave GET con `X-Subscription-Token`
  (422 `SUBSCRIPTION_TOKEN_INVALID` → 401, cuota 429 → 402,
  burst 429 reintento 1 s, plan no-Search 200 sin resultados →
  key inválida con mensaje de plan); Exa `x-api-key`; Firecrawl
  v2 agrupado y v1 plano tolerados; Linkup con modo respuesta
  citada; Parallel keyed `x-api-key`; Keenable keyed `X-API-Key`;
  Outcrawl `hits`; TinyFish GET con `domain_type`.
- Routing: relays custom primero, luego motores del catálogo en
  orden efectivo (override local
  `settings.search_engine_priority`, mapa JSON
  `"platform:engineId" -> prioridad`, sobre `media_models.priority`),
  luego keys habilitadas sanas/desconocidas de la plataforma.
  Failover entre keys y motores; gana el primer motor con hits;
  lista vacía = fallo upstream; HTTP 400 de un motor salta al
  siguiente motor sin quemar sus keys. Cooldowns por
  plataforma/motor/key: 401/403 → 1 h; 402/432/433 → 12 h con
  fuente `credit`; 429 → Retry-After o 60 s; custom solo 429.
  Caps mensuales por key se respetan antes de intentar.
- Logging en formato original: fila en `search_requests`
  (`engine_id, platform, key_id, status ok|error, latency_ms,
  result_count, client_agent, error`) más fila en `requests` con
  `request_type='search'` y tokens de entrada estimados
  `ceil(len(query)/4)`, para que caps mensuales y Uso vean el
  gasto. Búsqueda servida marca la key `healthy` /
  `inference_verified`.
- Probes de key (botón Probar de API Keys) espejan el original
  sin gastar créditos donde se puede: Tavily `GET /usage`, Exa
  search vacío, Firecrawl `GET /team/credit-usage`, Linkup
  `GET /credits/balance`, Parallel MCP initialize / search vacío,
  Keenable search vacío público/con key, Brave búsqueda de 1 hit
  (mismatch de plan = inválida), Outcrawl `GET /credits`,
  TinyFish fetch con lista vacía; SerpSearch nunca se prueba
  (pedido del mantenedor original). Contrato: 2xx u otro 4xx
  prueba auth; 401/403 inválida; 5xx/transporte inconcluso.
- Catalog sync aplica ahora `searchEngines` a `media_models`
  (meta JSON como el original: `creditsPerQuery`,
  `features{news,answer,fullContent}`, `premiumSince`): filas del
  usuario no se pisan, el apagado local gana, tombstones se
  respetan, poda solo de filas de catálogo cuando el snapshot
  trae la sección (ausente = no tocar), relays custom nunca se
  podan. El detalle de registros no aplicados queda en
  video/decision/specialist.
- Panel: recurso Halogen «Búsqueda» (`/admin/search-engines`,
  icono search, en sidebar y en el sidebar del playground) con
  crear/editar/borrar/habilitar, plataformas de búsqueda + custom
  (custom exige key custom atada con `base_url`), columnas motor,
  engine id, plataforma, keys, búsquedas del mes, prioridad,
  nota/cuota, origen, habilitado; acciones «Probar (1 búsqueda)»
  fijada por fila con `client_agent=dashboard`, ↑ Subir / ↓ Bajar
  (escriben el override de settings). API Keys ofrece las
  plataformas de búsqueda etiquetadas «· búsqueda» (keyless
  «· sin key») con ayuda del centinela `no-key`. Uso suma tarjeta
  «Búsqueda web» agregando `search_requests` (OK total/hoy,
  intentos, tasa de éxito, latencia media, por motor).

### Correcciones UI del playground (pedido del dueño, mismo commit)

- Sidebar reestructurado: 264 px, alto `100dvh`, navegación con
  scroll sin scrollbar visible (también en el shell compartido),
  «Nueva conversación» integrada bajo la marca a ancho completo,
  footer solo con salir; espaciados limpios.
- Temp y System prompt fuera de la barra superior: botón
  «Ajustes» (icono Lucide sliders-horizontal embebido, punto lima
  si hay valores) abre modal con temperatura (vacío = default
  del provider) y system prompt; Guardar aplica, Cancelar
  descarta, clic fuera/Escape cierra; el payload del chat usa
  esos valores igual que antes y cargar conversación restaura el
  system prompt guardado.
- Eliminado el mensaje «La conversación actual se guarda en la
  misma tabla que usa el FreeLLMAPI original; Nueva la borra y
  empieza limpia.»

### Desviaciones exactas

- **Decision y specialist NO implementados** (subsistema grande
  aparte, no fingido): el original expone `POST /v1/decisions`,
  `POST /v1/systemone`, `GET /v1/decisions/models` y gestión en
  dashboard sobre `media_models.modality='decision'` con log
  `decision_requests` y muchos adaptadores nativos (60db, Nyckel,
  Munito, MegaNova, Kilo/OpenRouter por tool-call, Nutrient,
  Tanod, Cloudflare Clairic/Clef, custom `decide`/`systemone`,
  etc.); specialist son modalidades de traducción/resumen del
  catálogo `specialistTextModels`. El catalog sync sigue contando
  video/decision/specialist como no aplicados.
- El dashboard original `/api/search/*` (status/engines/test/
  patch) no se replica como API: el recurso Halogen «Búsqueda»
  cubre listar/crear/editar/borrar/habilitar/reordenar/probar;
  los diagnósticos de status y la analítica del original no son
  exactos (Uso agrega `search_requests`).
- `searchAvailable` aproximado: sin intentos y con key sana se
  trata como cooldown; el original inspecciona el estado de
  cooldown directamente. El bloqueo solo por cap mensual va
  aparte como 429 `quota_exceeded`.
- Retry-After simplificado: segundos/fecha del header, campo
  `retryDelay` y prosa simple; el original parsea más formas y
  sigue hints entre intentos. El error de cadena usa el último
  valor 429.
- Contexto de cliente: solo la prueba del panel pone
  `client_agent=dashboard`; `/v1/search` público no registra IP,
  user-agent ni detección de agente como el original. La fila
  `requests` de búsqueda no lleva `media_model_db_id`,
  `model_db_id`, modelo pedido/servido, IP, UA ni caller (el
  original tampoco pone los ids de modelo en búsqueda).
- Sello de key sana en cada búsqueda servida; el original lo
  limita en memoria.
- Extensión deliberada: el `base_url` guardado en una key de
  plataforma de búsqueda se respeta (relay/mock), no solo en
  custom; el panel solo lo pide para custom. Parallel keyless
  con `base_url` añade `/mcp`; TinyFish con `base_url` reemplaza
  la raíz del host de búsqueda.
- Catalog sync sigue manual desde Datos (el original sincroniza
  solo): los motores aparecen tras sync manual o registro manual
  en el panel. La tabla del panel ordena por prioridad/id; el
  orden efectivo de settings manda en routing y reordenar, pero
  la tabla puede no reflejar visualmente el override.
- La acción Probar usa query fija `GoLLM-API` con 1 resultado
  (el original acepta query del operador); gasta una búsqueda
  del provider y loguea como dashboard.
- Sin integración de herramienta `web_search` en chat/Anthropic/
  Responses en esta ronda: solo `/v1/search`, lista de motores,
  panel, catálogo y Uso.
- Sin captura visual: no hay navegador headless en la ThinkPad;
  verificación en markup servido + JS parseado como en rondas
  previas.

### Verificación

- `gofmt` sobre archivos tocados, `go vet ./...` limpio.
- Tests de paquetes tocados (`internal/llmapi`,
  `internal/portability`, `internal/analytics`, `admin`,
  `handlers/playground`, `internal/shell`, `tests/feature`):
  **76 PASS, 1 FAIL** — el único FAIL es el preexistente
  `TestTheWelcomePageRenders` (welcome/Inertia). Incluye tests
  nuevos de búsqueda con mocks (forma Tavily con answer/entidades/
  score/logging, failover entre keys con cooldown y score por
  rango, relay custom primero con cooldown `credit`, sin key 503,
  catálogo vacío, validación, pin desconocido/apagado, formas de
  firecrawl/linkup/outcrawl/serpsearch/brave/tinyfish/keenable/
  parallel, keyless Parallel MCP y Keenable público, Brave key
  mala y mismatch de plan, lista de motores y probes), de catálogo
  `searchEngines` (aplicar/podar/meta/fila de usuario/apagado
  local/snapshot ausente) y el test existente de JS inline
  (`node --check`).
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  **74.398.720 bytes**.
- En vivo sobre **copia** de la BD real (puerto 8101, keys reales
  deshabilitadas en la copia, mock en 8199; sin gastar cuota
  real): **26 checks OK, 0 FAIL** — búsqueda sin auth 401;
  failover Tavily key mala (401) → Exa 200 con formato de hit y
  score correctos; `GET /v1/search/engines` con 2 motores;
  `search_requests` 2 filas error+ok con `result_count` 1;
  `requests` 2 filas `request_type='search'` con tokens estimados;
  cooldown Tavily de 1 h; key Exa `healthy` tras servir; keys
  apagadas → 503 `no_search_keys`; login demo 302, `/admin`,
  `/admin/search-engines` (Búsqueda, tavily-search), `/uso`
  (tarjeta Búsqueda web) y `/playground` 200; playground sin el
  mensaje de la tabla original, sin Temp ni systemWrap en la
  barra, modal de ajustes y botón Ajustes con icono presentes,
  sidebar con side-actions y sin scrollbar, nav Búsqueda, JS
  inline servido parsea (1 script); chat del playground 200 en
  stream y el mock vio temperatura 0.7 y system prompt
  «Sé breve» aplicados desde los ajustes.
- BD real: solo lecturas de conteo (media_models 0,
  search_requests 0, api_keys 3 tokenharbor) y relanzamiento con
  el binario nuevo en 127.0.0.1:8099, dejada corriendo; sin
  sincronizar el catálogo real ni gastar cuota de providers.

## 29. Pulido: editar en el lugar, markdown, razonamiento, meta con key y panel en español

Correcciones del dueño probando en vivo (captura del playground y
«New API Key / Filters» en el panel):

- **Editar mensaje**: el editor ocupa el lugar de la burbuja. El
  contenido original y las acciones se ocultan mientras se edita
  (sin duplicado arriba como disabled), el textarea va sin borde
  ni fondo extra dentro de la misma burbuja, y Cancelar restaura
  el mensaje tal cual. Guardar y reenviar trunca como antes.
- **Markdown**: el render del servidor (goldmark + bluemonday,
  §26) ya existía; el cuerpo de la burbuja era un `span`, así que
  párrafos/listas/tablas no se veían como bloque. Ahora `.md` es
  `display:block` con negritas visibles. Verificado en vivo:
  `/playground/render` devuelve h1/strong/li/table.
- **Razonamiento expandido por defecto**: `details.open` al cargar
  la conversación y también en vivo durante el streaming (antes
  solo aparecía al recargar, cerrado). Colapsable a mano.
- **Meta de respuesta con provider y etiqueta de key**: el engine
  (`llmapi.Result`) ahora lleva `KeyLabel`/`KeyID` de la fila
  `api_keys` que sirvió; el playground lo muestra como
  `modelo · plataforma · key: etiqueta · latencia` y lo persiste
  en `meta.keyLabel` (campo extra tolerado por el original y
  conservado en round-trip vía Extra). Sin etiqueta se muestra
  `plataforma #id`. Nunca la key.
- **Panel 100% en español**: Halogen solo trae catálogo `en`
  (1303 claves en `internal/lang/en.json` del módulo fijado) y
  las claves ausentes caen a inglés, así que se tradujo el
  catálogo completo a `admin/lang/es.json` (1303/1303 claves,
  placeholders intactos; idénticas solo nombres propios, siglas
  y valores de solo placeholders) y el panel arranca con
  `Locale("es")`, `Translations("es", …)`,
  `FormattingLocale("es-MX")` y `Timezone("America/Mexico_City")`.
  Al actualizar Halogen hay que re-comprobar la completitud
  contra su `en.json` nuevo. `resources.actions.new` es
  «Crear :label» (evita el género de «Nuevo clave API») y las
  notificaciones «Se creó/guardó :label».
- **Etiquetas propias en español**: recursos con
  `ModelLabel`/`PluralModelLabel` en español (clave API/claves
  API, modelo, perfil, motor de búsqueda…), navegación
  «Claves API» y «Panel» (antes API Keys/Dashboard), columnas
  «ID del modelo», «Herramientas», «Clave», «URL base», topes
  mensuales, estrategia de enrutado y palabras clave; dashboard
  «Claves API»/«Clave unificada»; Datos «Exportar/Importar
  claves API»; sidebar propio y playground «Claves API».
  Quedan como nombres propios/técnicos: Playground, TokenHarbor,
  nombres de plataforma/modelo y «custom».

### Verificación

- `go vet ./...` limpio; tests de paquetes tocados
  (`admin`, `handlers/playground`, `internal/playground`,
  `internal/llmapi`, `internal/shell`): **81 PASS, 0 FAIL**,
  incluido el
  test de JS inline (`node --check`) y la aserción nueva de
  `keyLabel` en evento done y meta persistida.
- En vivo sobre copia de la BD real + mock custom (puerto 8102,
  sin cuota real): **28/28 checks** — login demo, playground con
  editar en el lugar sin duplicado, razonamiento `open`, meta
  con keyLabel, markdown renderizado (h1/strong/li/table), chat
  mock con `platform`+`keyLabel` en el done y en la meta
  persistida, `/admin/api-keys` sin «New API Key», catálogo
  `/admin/lang/es.js` servido con «Filtros»/«Crear :label»/
  «Anterior», y las 7 páginas de recursos sin strings ingleses
  conocidos en props (los únicos «Create»/«Search» eran el
  nombre de asset del renderer y el proveedor SerpSearch).
- BD real relanzada con el binario nuevo en 127.0.0.1:8099.

## 30. Favicons de plataformas

El dueño pidió bajar el favicon de cada plataforma y mostrarlo como
icono donde va el provider. Hecho sin tocar la BD (Nivel B intacto:
sin tablas ni columnas nuevas) y sin CDN ni hotlink: los iconos
viajan embebidos en el binario (`go:embed`), así el despliegue en
VPS sigue autónomo.

- **Inventario (27 favicons reales)**: chat — groq, cerebras,
  nvidia, mistral, openrouter, huggingface, ollama, kilo, llm7,
  opencode, cohere, zhipu, pollinations, google, cloudflare,
  tokenharbor; búsqueda — tavily, exa, firecrawl, linkup, parallel,
  serpsearch, keenable, brave, outcrawl, tinyfish; media —
  siliconflow. Los de embedding (cloudflare, cohere, google,
  huggingface, nvidia, openrouter) ya están en chat. La referencia
  solo trae logos de unos pocos providers en `repo-assets/providers`
  y sin mapa de dominios reutilizable, así que cada favicon se bajó
  en la ThinkPad desde el dominio oficial de la plataforma
  (groq.com, cerebras.ai, nvidia.com, mistral.ai, openrouter.ai,
  huggingface.co, ollama.com, kilo.ai, llm7.io, opencode.ai,
  cohere.com, bigmodel.cn, pollinations.ai, ai.google.dev /
  gemini.google.com, cloudflare.com, tokenharbor.ai, tavily.com,
  exa.ai, firecrawl.dev, linkup.so, parallel.ai, serpsearch.com,
  keenable.ai, brave.com, outcrawl.ai, tinyfish.ai,
  siliconflow.com), siguiendo el `<link rel="icon">` de su portada.
  Validado que cada archivo es imagen real (PNG/ICO/SVG, sin
  scripts ni referencias externas en los SVG) y normalizado a
  ≤64 px cuando venía grande (google 512→64, cerebras 96→64,
  apple-touch 180/192→64…); total embebido **78.749 bytes** en
  `internal/platformicons/icons/`. Excepciones: huggingface usa el
  SVG oficial de su dominio (`front/assets/huggingface_logo-noborder.svg`)
  porque su favicon.ico pesa 205 KB; nvidia queda en ICO (25 KB,
  su favicon oficial). Al actualizar un icono: re-bajarlo del
  dominio, dejarlo en esa carpeta con el mismo nombre y recompilar.
- **Fallback**: `custom` (endpoint propio del dueño) y cualquier
  plataforma desconocida que traiga una sincronización de catálogo
  reciben un SVG generado: la inicial en un círculo lima
  (`#a3e635`, el acento del playground). La ruta nunca da 404.
- **Ruta**: `GET /assets/platforms/{platform}` sirve el icono
  embebido con su content-type de imagen y
  `Cache-Control: public, max-age=86400`. Pública a propósito: son
  favicons públicos de los providers, nada sensible.
- **Dónde se muestra**:
  - **Claves API**: icono junto a la plataforma.
  - **Modelos**: icono junto al nombre del modelo, **sin columna
    de plataforma** (como la dejó el dueño); la búsqueda sigue
    encontrando por plataforma.
  - **Búsqueda** y **Modelos media**: icono junto a la plataforma.
  - **Orden auto** y **Modelos de perfil**: icono junto a
    «modelo · plataforma».
  - **Playground**: el `<select>` nativo no admite imágenes en las
    opciones, así que el favicon del modelo elegido va junto al
    picker (con `auto` se oculta: aún no hay provider) y en la meta
    de cada respuesta junto al provider que sirvió
    (`modelo · [icono] plataforma · key: etiqueta · latencia`),
    también al recargar el historial. Chip claro tras el icono para
    que las marcas negras se vean sobre el fondo oscuro.
  - **Dashboard**: no se muestra. Los widgets Stat de Halogen solo
    admiten iconos Lucide o un IconSet de dibujos vectoriales
    propios (`schema.Icon`); no hay mecanismo para una imagen
    raster por stat, así que «Mejores modelos» y TokenHarbor
    siguen nombrando la plataforma en texto. Si Halogen añade
    imagen a Stat, es el sitio donde enchufarlo.
- **Mecanismo Halogen**: `ImageColumn` solo lee la URL de un campo
  del modelo y no hay variante computada, así que las celdas son
  columnas de texto computadas con `.HTML()` que devuelven
  `<img src="/assets/platforms/…" width="18" height="18"> texto`.
  Halogen sanea el HTML en el servidor y conserva
  `img src/alt/width/height` (el `style` casi todo se cae, por eso
  el tamaño va en atributos). Orden y búsqueda se conservan con
  `SortableBy`/`SearchableBy` sobre las columnas reales.

### Verificación

- `go vet ./...` limpio; `go test ./... -v`: **100 PASS, 1 FAIL**
  (solo el preexistente `TestTheWelcomePageRenders`), incluidos los
  3 tests nuevos de `internal/platformicons` (27 iconos embebidos
  son imagen real, fallback custom/desconocida, escape de texto) y
  el test de JS inline (`node --check`, 7 scripts).
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  **74.586.112 bytes**.
- En vivo sobre **copia** de la BD real (puerto 8103, keys reales
  deshabilitadas en la copia y filas dummy de groq/custom/media/
  búsqueda añadidas solo en la copia; sin gastar cuota):
  **46/46 checks** — los 27 favicons 200 con content-type de imagen
  y caché, fallback custom/desconocida SVG lima, login demo 302,
  props de Claves API/Modelos/Media/Búsqueda/Orden auto/Modelos de
  perfil con `<img src="/assets/platforms/…">` (Modelos sin columna
  Plataforma: Estrellas/ID/Modelo/Contexto…), playground 200 con
  icono junto al picker y en la meta, `/playground/models` con
  plataforma por modelo. Un primer intento de la ruta dio 500
  (panic por `Header` nil al construir la respuesta a mano); se
  sirve con `web.Stream`, como los adjuntos del playground.
- BD real relanzada con el binario nuevo en 127.0.0.1:8099 y
  conteos intactos (models 116, api_keys 3, media_models 0,
  embedding_models 10).


**Corrección favicon TokenHarbor (2026-12-19):** se veía como imagen rota porque su SVG traía un comentario XML que mencionaba una variable CSS (`--background`); un `--` dentro de un comentario XML invalida todo el SVG y el navegador lo rechaza. Se quitaron los comentarios XML de los SVG embebidos y se añadió width/height a los que no tenían (exa, kilo, outcrawl, serpsearch, tokenharbor). Los otros 26 favicons estaban bien (formato real = extensión/content-type). El test de platformicons ahora decodifica cada PNG con image.DecodeConfig, parsea cada SVG como XML estricto y rechaza `--` en comentarios.

## 31. Identidad del sitio (favicon.svg del dueño)

El dueño dejó `favicon.svg` en su carpeta Descargas y esa es la
identidad del sitio: cuatro flechas de colores (azul, verde,
morado, naranja) alrededor de un cerebro/circuito blanco sobre
cuadro azul oscuro redondeado. Se copió byte a byte, sin tocar
el diseño, a `internal/brand/favicon.svg` y viaja embebido en
el binario (`go:embed`, paquete `internal/brand`), autónomo en
VPS como los favicons de plataformas (§30).

- **Ruta**: `GET /favicon.svg` y `GET /favicon.ico` sirven el
  mismo SVG embebido con `image/svg+xml` y caché de 1 día; el
  `public/favicon.ico` del esqueleto se eliminó para que el
  estático no tape la ruta y el navegador que pide el `.ico`
  por defecto reciba la misma marca. `resources/views/app.html`
  enlaza `/favicon.svg`.
- **Panel Halogen**: `BrandLogo`, `DarkModeBrandLogo` y
  `BrandLogoCollapsed` a `/favicon.svg` con
  `BrandLogoHeight("2rem")`, más `Favicon` y `TouchIcon` a la
  misma URL. Ojo: en Halogen el logo sustituye al nombre en el
  sidebar; `BrandName("GoLLM-API")` queda como texto
  alternativo y sufijo de títulos.
- **Páginas propias**: la letra «g» lima desaparece como logo.
  Shell (Datos/Uso/Cuenta) y sidebar del playground muestran la
  imagen a 32 px junto a «GoLLM-API»; login a 52 px; hero del
  playground (inicial y «Conversación nueva») a 64 px; el
  avatar del asistente en el chat es la imagen (el del usuario
  sigue «Tú»). Login, playground, datos, uso y cuenta enlazan
  `<link rel="icon" type="image/svg+xml" href="/favicon.svg">`.
- **Test**: `internal/brand` parsea el asset como XML estricto
  y rechaza `--` dentro de comentarios (lección §30: eso
  invalida el SVG y el navegador lo pinta roto). El SVG del
  dueño ya era válido; no hubo que limpiarlo.

### Verificación

- `go vet ./...` limpio; `go test ./... -v`: **109 PASS,
  1 FAIL** (solo el preexistente `TestTheWelcomePageRenders`),
  incluido el test nuevo de `internal/brand` y el de JS inline.
- Binario estático `CGO_ENABLED=0`, `-ldflags "-s -w"`:
  **74.592.768 bytes**.
- En vivo BD real relanzada en 127.0.0.1:8099, **37/37
  checks**: `/favicon.svg` y `/favicon.ico` 200
  `image/svg+xml` con bytes idénticos al original de
  Descargas; login demo 302; `/admin`, `/playground`,
  `/datos`, `/uso`, `/cuenta` 200 con el logo nuevo y sin la
  «g» como logo; props del panel con
  `brandLogo`/`brandLogoCollapsed`/`darkModeBrandLogo` a
  `/favicon.svg` y `<link rel="icon">` + `apple-touch-icon`
  en el HTML del panel. Conteos intactos (models 116,
  api_keys 3, users 1, media_models 0, embedding_models 10).
- Sin captura visual (no hay navegador headless en la
  ThinkPad): verificación por markup/props; el eyeball es del
  dueño, con Ctrl+F5 si el favicon viejo quedó cacheado.

## §32 Iconos fuera de burbuja, markdown con highlighting y README

- **Playground**: editar (lápiz), regenerar (refresh) y copiar
  dejan de ser botones con texto dentro de la burbuja. Ahora son
  una fila de iconos discretos debajo de cada mensaje, fuera de
  la burbuja (la columna del mensaje envuelve burbuja y fila),
  visibles al pasar el ratón, con tooltip en español y
  confirmación de copiado. Editar sigue en el lugar, sin
  duplicado; la fila se oculta mientras se edita.
- **README.md**: sustituido el del esqueleto Laravel por uno del
  proyecto, en español y sin adornos: compatibilidad Nivel B,
  superficie /v1, proveedores, instalación y build estático,
  configuración, conexión de clientes, despliegue VPS,
  estructura, desarrollo, estado honesto y atribución MIT.
- **Markdown tipo ChatGPT**: GFM completo (encabezados, listas,
  tablas, citas, código inline y bloques, enlaces,
  negritas/cursivas, tareas) con syntax highlighting chroma
  (puro Go, tema github-dark por clases CSS embebidas, sin CDN),
  etiqueta de lenguaje y botón copiar por bloque; lenguaje
  adivinado si la cerca no lo trae, desconocido en plano
  escapado. Sanitización bluemonday intacta (span/div con clase
  y data-lang son lo único nuevo permitido). Nota de red: el
  proxy de Go no responde desde la ThinkPad (IPv6 roto; curl
  -4 sí), así que chroma v2.27.0 se bajó con curl a un proxy
  local en %TEMP% para el go get.
- **Editar con autosize**: el textarea de edición crece con el
  contenido (height = scrollHeight al abrir y al escribir,
  tope 50vh con scroll interno). El composer ya lo hacía
  (tope 180px).
- **Corrección píldoras en bloques de código** (captura del dueño):
  cerca con línea en blanco al inicio/final pintaba marcas
  verticales arriba/abajo. Causa doble: líneas fantasma del modelo
  y el borde/fondo de código inline (`.bubble .md code`, más
  específico que `.codewrap pre code`) filtrándose al bloque.
  Recorte de líneas en blanco de borde en el render y selector
  `.bubble .md .codewrap pre code` sin borde/fondo. Test de
  regresión con el caso html/script exacto.
- **Meta tok/s**: la meta de cada respuesta añade tokens de salida
  por segundo (`42 tok/s`) junto a modelo · provider · key ·
  latencia · tokens. Se calcula sobre la latencia total (incluye
  TTFT y failover, no solo generación) y los tokens se persisten
  en meta (`inputTokens`/`outputTokens`, extras como keyLabel)
  para que sobreviva a la recarga.

## §33 Ronda D1: decision/specialist del original

- **Decision** (`POST /v1/decisions`, `POST /v1/systemone`,
  `GET /v1/decisions/models`, auth Bearer key unificada):
  request System One (`state` + `questions` choice/noul/score,
  1..64, instructions requeridas) o extracción Clairic
  (`state` texto + `fields` text/number), exactamente uno de los
  dos; respuesta `{object:"decision", model, provider, answers,
  usage, model_version?, truncated?}` y errores con el formato
  del original (`Invalid request: …`, `decision error: …`,
  códigos `no_decision_keys` / `decision_keys_cooling_down` /
  `quota_exceeded` / `decision_format_mismatch`, `Retry-After`).
  Cadena por prioridad de `media_models` (modality `decision`),
  pin por model_id con errores 400 del original, auto excluye
  nyckel/meganova (solo pin), Clairic solo extracción y
  extracción solo Clairic, failover entre keys y modelos,
  400/422 de un modelo salta al siguiente sin quemar keys,
  cooldowns 429=60s o Retry-After, 401/403=1h, 402=12h
  (fuente credit), caps mensuales con estimación de 500 tokens.
- **Adaptadores decision** (formas del original):
  60db (con chequeo de plan free), nyckel (sentiment pin-only,
  credencial clientId:clientSecret:functionId, allowance local
  100/mes en settings), munito, meganova (rerank), kilo y
  OpenRouter toolcall (tool_choice required, coste 0 exigido),
  nutrient, tanod (zero-shot keyless), silvr (solo noul),
  google, classifierdev (keyless, identidad jev-1.13.0), halx
  (keyless), aisense (keyless), blockrun, apinex, beatapi,
  cloudflare (key account_id:api_token) + extracción Clairic,
  OpenRouter alpha y custom en formatos `decide` (una llamada
  por pregunta a `{base_url}/decide`) y `systemone`
  (`{base_url}/systemone`), con error de formato guiado.
  Extensión deliberada como en búsqueda: el `base_url` guardado
  en una key de plataforma se respeta (relay/mock).
- **Logging decision como el original**: solo
  `decision_requests` (ok/error, latencia, preguntas, tokens,
  client_agent en la prueba del panel) + liquidación directa en
  `key_monthly_usage` al servir. NO se escribe fila en
  `requests` (el original lo evita a propósito para no ensuciar
  la analítica de chat). La key que sirve se sella healthy.
- **Specialist** (`GET /v1/text/models`,
  `POST /v1/text/translate`, `POST /v1/text/summarize`): mapa
  cerrado plataforma/modelo/tarea del original (cohere, tanod,
  blaze, ovh keyless, cloudflare m2m100/indictrans2, xkiro),
  modelo exacto requerido sin failover ni auto, validación
  strict, stream solo OVH (SSE upstream tal cual), respuesta
  `{model, task, output}`, logging en `requests` con
  `request_type` translation/summarization y tokens estimados.
- **Panel** (español): recursos Halogen «Decisiones»
  (`/admin/decision-models`) y «Especialistas»
  (`/admin/specialist-models`) con alta/edición, key atada y
  formato para custom, claves y decisiones del mes por fila y
  acción «Probar (1 decisión)» fijada a la fila
  (client_agent dashboard); sidebar del shell y nav del
  playground; plataformas decision/specialist en el selector de
  keys con notas de formato (nyckel, cloudflare, sin key);
  tarjeta «Decisiones» en `/uso` agregando `decision_requests`.
  El recurso Media queda solo image/audio/transcription.
- **Catálogo**: `decisionModels` y `specialistTextModels` del
  snapshot se aplican (gate por plataforma con adaptador / mapa
  specialist, meta contextWindow/premiumSince en decision,
  fila user no se pisa, apagado local gana, poda decision solo
  con snapshot presente y specialist siempre contra el set
  aplicado, como el original). El detalle del sync ya solo
  declara video como no aplicado.
- **Probes de key**: plataformas decision/specialist-only ya no
  caen en «sin adaptador» (keyless = healthy con `no-key`,
  nyckel valida formato, 60db chequea plan, resto GET /models;
  custom atada a filas decision recibe la pregunta de formato
  sin log).
- **Verificación**: `go vet ./...` limpio; `go test ./...`
  verde salvo el preexistente `TestTheWelcomePageRenders`
  (tests nuevos: 7 en llmapi con mocks por adaptador/failover/
  validación/pins/Clairic/specialist + 1 de catálogo). En vivo
  con copia de la BD real + mock local (sin cuota real),
  **22/22 checks**: decisión auto 200 con failover de key mala
  a buena, systemone custom 200, lista de modelos, Clairic sin
  key 503 `no_decision_keys`, validación 400, sin auth 401,
  text/models, traducción tanod mock 200, summarize
  desconocido 404, login demo, `/admin`,
  `/admin/decision-models`, `/admin/specialist-models`, `/uso`
  y `/playground` 200 con contenido, logging
  `decision_requests` (error+ok+ok), liquidación mensual y fila
  specialist en `requests`. Sin captura visual (sin navegador
  headless): markup/props.
- **Desviaciones exactas** (sin fingir): no se porta el routing
  de chat por decisión del original (estrategia de perfil
  `decision`, #1354); no hay metering de neuronas Cloudflare
  (cap diario por cuenta) ni en decision ni en el resto; la API
  dashboard `/api/decisions/*` y el registro custom
  `/api/media/custom` no se replican como API (el recurso
  Halogen cubre alta/toggle/prueba; no hay caja «Try it» libre
  ni conteo en tarjetas como la página React); el 403 de perfil
  con system prompt en specialist no se aplica (el handler no
  resuelve perfil); ip/user-agent/agent de cliente no se
  guardan en los logs (solo client_agent dashboard en la
  prueba); el probe periódico custom con memoria de verificados
  no corre en segundo plano (solo al probar la key en el panel);
  las plataformas nuevas usan favicon generado (inicial) hasta
  descargar los suyos; kilo toolcall manda Bearer si la key no
  es `no-key` (el original no manda auth en kilo).
## §34 Ronda D2 recortada: web_search en chat, RULES.md e iconos sin CDN

- **Foco del dueño (2026-12-19)**: de momento solo LLM de texto, bien
  pulido; no implementar muchas cosas a la vez. La ronda D2 quedó
  recortada a `web_search` en chat (parte del chat de texto) y
  `RULES.md` con su limpieza. **El login OIDC queda aparcado**: no se
  escribió código OIDC nuevo en esta ronda; la configuración
  `gollm_oidc_config` sigue validándose y guardándose cifrada como en
  §27, sin habilitar acceso, y los textos de Datos y de la config
  declarativa ahora lo dicen como aparcado. No se empezó nada nuevo de
  media, decision ni search.
- **`web_search` ejecutada por el gateway**
  (`internal/llmapi/websearch.go`, `websearch_surfaces.go`): si el
  cliente declara la herramienta y hay capacidad de búsqueda (algún
  engine habilitado con key usable, el `searchAvailable()` del
  original sobre `media_models`/`api_keys`), el modelo enrutado ve una
  función plana `web_search` con la descripción y el schema canónicos
  del original (`query` requerido, sin propiedades extra); cuando la
  llama, el gateway busca con el subsistema de §28 (`RunSearch`, 10
  hits pedidos, 5 al modelo/cliente), le devuelve los resultados como
  mensaje tool y repite hasta que responde. Límites del original:
  5 búsquedas por defecto, techo 20 (`max_uses` en Anthropic,
  `max_tool_calls` en Responses/chat), query de 400 caracteres,
  extracto de 1200 por hit, turnos `maxSearches + 2`. Filtros de
  dominio `allowed_domains`/`blocked_domains` con normalización,
  match por host/subdominio y prefijo de path, y acotado `site:` en la
  query cuando hay 1-5 dominios permitidos. Los fallos de búsqueda no
  rompen la petición: vuelven in-band (`invalid_tool_input`,
  `query_too_long`, `max_uses_exceeded`, `too_many_requests`,
  `unavailable`) para que el modelo continúe. Si el modelo llama a la
  vez `web_search` y una herramienta del cliente, la búsqueda se
  difiere y se devuelve la herramienta del cliente, como el original.
  El usage se suma entre turnos; cada búsqueda se registra por
  `RunSearch` en `search_requests` (y su fila en `requests`) y cada
  turno de modelo en `requests`, igual que una petición normal.
- **Superficies**: Responses (`web_search`, `web_search_preview` y
  variantes fechadas) devuelve el item `web_search_call` (`ws_...`,
  `action.sources`) antes del mensaje, como el original; Anthropic
  (`web_search_YYYYMMDD`) devuelve bloques `server_tool_use`
  (`srvtoolu_...`) + `web_search_tool_result` con
  `encrypted_content` propio `fllm1.` y
  `usage.server_tool_use.web_search_requests` contando solo éxitos.
  El replay de ambas superficies se convierte a texto legible
  (`[Searched the web for: ...]`, `[Web search results]` con el
  extracto decodificado si el blob es propio). Sin capacidad de
  búsqueda se replica el original: Responses descarta la herramienta,
  Anthropic la pasa al modelo como función de schema vacío sin
  `server_tool_use` en usage. `count_tokens` acepta la server tool
  como función canónica en vez de rechazarla.
- **`RULES.md`** en la raíz: reglas de desarrollo y diseño vigentes
  (foco en LLM de texto, igualdad solo BD + export/import, binario
  estático `CGO_ENABLED=0`, sin CDN, iconos Lucide embebidos SVG y
  favicons de plataforma, panel 100 % español, sidebar en todas las
  páginas, marca GoLLM-API, nada de emojis, JS inline que parsea,
  markdown seco sin relleno, campos opcionales cuando el usuario no
  conoce el dato, verificación en vivo con mock sin gastar cuota,
  commit por cambio verificado sin push sin orden). El README
  actualiza su estado (decision/specialist y `web_search` ya entran;
  OIDC y media nativo aparcados) y su estructura (`internal/icons`).
- **Limpieza para cumplir RULES.md**: fuera los emojis reales — el
  símbolo de prohibido en dos comentarios de
  `internal/freellmdb/baseline_c.go` y el clip de adjuntos del
  playground, que ahora se marca `[Adjunto: nombre]` en el transcript.
  Quedan solo las excepciones documentadas: ★/☆ como dato de
  favorito/estrellas y el emoji sembrado del perfil Default en la
  migración del original, que se conserva por igualdad Nivel B.
  Barrido final: 183 archivos, 38 líneas, todas de esas dos
  excepciones.
- **Iconos sin CDN** (`internal/icons`): login, datos, cuenta y uso
  cargaban Lucide desde `unpkg.com`; ahora los 30 iconos usados viajan
  embebidos como SVG inline en el binario (sidebar y botón de menú del
  shell incluidos), sin depender de red ni de `createIcons()`. De paso
  el login queda 100 % en español (`lang="es"`, título y mensajes de
  error) y los hints de Datos reflejan el estado real (OIDC aparcado;
  el sync de catálogo ya aplica media/búsqueda/decision/specialist,
  video no). Grep final de CDN: solo queda la mención en el test del
  playground que lo prohíbe.
- **Verificación**: `go vet ./...` limpio; `go test ./...` verde salvo
  el `TestTheWelcomePageRenders` heredado del esqueleto. Tests nuevos:
  5 en `internal/llmapi` (chat ejecuta y responde con usage sumado,
  stream y sin capacidad, Responses item/stream/sin capacidad,
  Anthropic bloques/`max_uses`/dominios/stream/sin capacidad, replay
  y filtro de dominios) y 1 en `internal/icons`; el caso
  `web_search` del test de superficies que esperaba 400 pasa a
  `file_search`, porque `web_search` ya se sirve o se descarta. En
  vivo con copia de la BD real + mocks locales (sin cuota real),
  **33/33 checks**: login 200 sin CDN, con icono SVG inline, sin botón
  OIDC y en español; login demo redirige a `/admin`; `/admin`,
  `/playground`, `/datos`, `/uso` y `/cuenta` 200 sin CDN y con
  iconos SVG; chat, Responses y Messages con `web_search` ejecutan la
  búsqueda mock y responden con los resultados (usage sumado 30/8,
  `web_search_call` con sources, bloques server tool con el dominio
  bloqueado filtrado y `web_search_requests: 1`); stream de chat SSE
  completo con `[DONE]`. El mock recibió 8 llamadas de chat (4 turnos
  con resultado tool) y 4 búsquedas reales; la copia registró
  `search_requests` 0→4 y `requests` 11→23. La BD real no se tocó
  durante la verificación (usuarios 1, modelos 116, keys 3,
  requests 11, search_requests 0, settings 14).
- **Desviaciones exactas** (sin fingir): `web_search` en
  `/v1/chat/completions` es una extensión deliberada — en el original
  solo existe como built-in de Responses y server tool de Anthropic;
  en chat se acepta declarada como función del cliente (conservando su
  schema si lo trae) o como built-in, y sin capacidad la función del
  cliente se le devuelve tal cual. El streaming de las tres
  superficies se sintetiza al final tras los turnos no-streaming: no
  hay heartbeat (`ping` en Anthropic, commit diferido en Responses) ni
  tokens progresivos durante la búsqueda. No hay login OIDC, reauth,
  exchange ni logout contra el IdP: aparcado por orden del dueño. La
  herramienta MCP `web_search` del original no se portó. El playground
  no gana toggle de `web_search` en esta ronda.

## 35. Auditoría y pulido de LLM de texto (2026-12-19)

Auditoría completa del camino de texto (chat `/v1`, routing auto y
perfiles, Responses, Messages, embeddings, playground y panel de
texto), comparando la semántica con el original solo donde aplica
(`fallback-loop.ts`, `provider-timeout.ts`, lectura de texto plano).
Sin features nuevas de media/decision/search/OIDC. Hallazgos por
severidad, todos con test de regresión
(`internal/llmapi/audit_texto_test.go`,
`internal/playground/audit_texto_test.go`):

- **Alta — failover que no ocurría**: un 402 (sin créditos) no era
  reintentable y `auto` moría en el primer proveedor sin saldo; un
  401/403 no bencheaba la key, así que una key muerta se reintentaba
  en cada petición; el 429 imponía 60 s fijos ignorando
  `Retry-After`. Ahora: 402/408 reintentan, y la key se benchea como
  en el original (401/403 → 1 h, 402 → 12 h con fuente `credit`,
  429 → `Retry-After` con tope de 24 h o 60 s). Embeddings gana el
  mismo bench (antes solo 429 fijo).
- **Alta — sin timeout por intento en chat**: un proveedor colgado
  comía los 10 min de timeout de ruta y el failover nunca llegaba.
  Ahora hay timeout por intento (300 s no-stream, 180 s hasta las
  cabeceras en stream) y watchdog de stall de 90 s sin datos en
  stream, en la línea del original. Embeddings ya tenía 60 s.
- **Alta — desconexión del cliente castigaba al modelo**: cerrar el
  stream a mitad registraba `error` y penalizaba el routing. Ahora
  registra `canceled` (vocabulario del original; el trigger de caps
  mensuales solo cuenta `success`, verificado en la BD) sin
  penalización.
- **Alta — error del proveedor a mitad de stream se tragaba**: un
  chunk `{"error":...}` tras deltas cerraba Responses/Messages y el
  playground como éxito corto. Ahora es error en las tres
  superficies; en el playground el texto parcial queda visible en la
  burbuja de error y no se reproduce como historial. Un stream vacío
  sin error también es burbuja de error, no respuesta vacía.
- **Media — Messages**: `tool_result.is_error` se perdía (el modelo
  leía un fallo como éxito; ahora viaja prefijado `[tool error]`);
  `max_tokens<=0` se convertía en silencio a 4096 (ahora 400;
  4096 solo si se omite); temperature/top_p fuera de 0–1 dan 400;
  los bloques `tool_use` en streaming se entrelazaban y un nombre
  tardío abría bloque sin nombre — ahora el protocolo es secuencial
  (un bloque abierto a la vez, apertura diferida hasta nombre o
  argumentos, reapertura secuencial si el proveedor entrelaza).
- **Media — Responses**: `function_call` consecutivos se partían en
  un mensaje assistant por llamada (proveedores estrictos rechazan
  el historial); ahora se agrupan. Validación temperature 0–2 y
  top_p 0–1. `output_item.added` ya no sale con nombre vacío.
- **Media — embeddings**: `dimensions` se ignoraba en silencio si el
  proveedor devolvía otro ancho, mezclando espacios vectoriales en
  el almacén del cliente; ahora es error de intento con failover y
  mensaje claro. Cohere recibe `output_dimension`.
- **Media — cuotas**: la estimación de tokens ignoraba definiciones
  de tools, `tool_calls` reproducidos e imágenes (~1000 tokens por
  imagen) y un `max_tokens` negativo restaba. La poda de
  `rate_limit_usage` pasa de 24 h a 48 h (la ventana diaria de
  Google dura 25 h el día del cambio de hora de otoño).
- **Media — playground**: borrar el system prompt en ajustes no se
  guardaba (la página siempre lo envía; `""` explícito ahora borra,
  omitirlo conserva).
- **Baja — forma y textos**: `ErrorBody` sin `"param":null`; cuerpo
  de petición truncado en silencio a 32 MB (ahora 413 en la forma
  de cada superficie); lectura no-stream con tope de 64 MB;
  detección de imágenes también por `input_image`/`image`; errores
  generados por el gateway en español donde los ve el dueño
  (modelo/perfil inexistente, todos los proveedores fallaron,
  errores del playground, «la sincronización falló» en Datos,
  «inicia sesión primero»); en Orden auto / Modelos de perfil,
  Subir/Bajar saltaba filas con igual prioridad (el vecino se busca
  ahora por orden `(priority,id)`).
- **Verificación**: `go vet ./...` limpio; `go test ./...` verde
  salvo el `TestTheWelcomePageRenders` heredado. En vivo con copia
  de la BD real + mock local (sin cuota real), **40/40 checks**:
  chat no-stream/stream SSE con `[DONE]` y usage, tools en stream y
  no-stream, imagen en mensajes, json mode, `auto` y
  `auto:auditoria` (perfil creado en la copia), modelo inexistente
  404 en español, 401 sin auth, `/v1/models`, Responses
  no-stream/stream/tools, Messages `claude-*` y `claude/<id>`,
  `tool_result.is_error`, `count_tokens`, embeddings
  float/base64/dimensions, login, `/admin` y recursos, playground
  (sidebar, iconos SVG, JS inline parsea con `vm.Script`, chat con
  meta, render markdown con highlight y tabla), `/uso`, `/datos`,
  `/cuenta`, favicon SVG y favicon de plataforma como imagen real.
  Sin navegador headless en la ThinkPad: verificación de
  markup/props/JS-parse, no visual. La BD real no cambió durante la
  verificación (usuarios 1, modelos 116, keys 3, requests 11).
- **Pendientes sin implementar** (mejora opinable o fuera del foco;
  esperan orden): `stream_options.include_usage` forzado puede
  hacer que algún proveedor rechace con 400 sin failover;
  `max_tokens` vs `max_completion_tokens` por proveedor; delta
  `refusal` se pierde en superficies/playground; tool deltas sin
  `index` pueden colisionar en llamadas paralelas; Responses ignora
  `text.format.verbosity` y `reasoning.summary`; Messages no
  devuelve cache tokens, `thinking.signature` vacío, detección de
  stop_sequence solo por sufijo, `count_tokens` no cuenta imágenes
  (estimación documentada); embeddings rechaza arrays de tokens
  (documentado), la salida 3D por token de HF daría malformed,
  campo `user` ignorado; cuota con límite 0 en catálogo bloquearía
  todo (nil = ilimitado); swap de prioridades no transaccional; el
  formulario de Modelos solo permite el toggle Habilitado (límites
  y contexto de solo lectura); Modelos de perfil pide IDs numéricos
  crudos que el dueño no conoce.

## 36. Tema Material oscuro experimental y dashboard legible (2026-12-19)

Experimental por orden del dueño: se deja corriendo para que lo vea
y, si no le gusta, se revierte este commit y se vuelve al de la
auditoría de texto (§35) sin tocar nada más.

- **Qué permite Halogen** (evidencia: `go doc` del módulo instalado
  y el stub/contrato CSS oficial v1): tema por tokens de diseño
  (`theme.css` con `:root`/`.dark`, `--radius`, `--elevation-*`,
  alturas de control/nav, superficies y semánticos), reglas sobre
  hooks congelados `data-halogen-*` (button, card, stat, widget,
  navigation-item, badge, table, modal…), `Colors()` que deriva la
  paleta claro/oscuro desde colores de marca con contraste
  garantizado, `ThemePreset` embebido servido en
  `/vendor/<id>/theme.css`, densidad, tipografía, dark por defecto
  o forzado, layout del dashboard por columnas responsive y spans,
  stats con icono/color/descripción/sparkline y poll. Lo que no da
  sin un asset module React propio es cambiar la estructura de los
  componentes: una card con barra de progreso real y layout libre
  sería un widget `Custom` con componente React del host, o una
  página propia como el playground.
- **Aplicado**: preset `gollm-material` (`admin/theme.go` +
  `admin/theme/dist/theme.css`, embebido, sin CDN) con superficies
  tonales verdes de la identidad (fondo `#10130f`, card `#1a2018`,
  lima `#a3e635` como primario vía `Colors()`), radio 1 rem,
  elevaciones Material, controles y nav más altos, botones y
  navegación en píldora con elevación al pasar, cards/stats con
  radio 1.25 rem y sombra sin borde duro, tablas con cabecera
  tonal, modales con la elevación mayor. Oscuro por defecto como
  las páginas propias, switcher disponible; variante clara lima
  definida. Tipografía: se queda Inter del renderer (sin CDN por
  RULES; embeber una fuente queda como opción si el dueño la pide).
- **Dashboard**: rejilla de 2 columnas en pantallas anchas
  (Resumen a todo el ancho; Mejores modelos y TokenHarbor lado a
  lado, este último con poll de 1 min). Stats con icono y color.
  La card TokenHarbor ya no lista todos los modelos vigentes ni
  repite ruido: valor corto (`37%`, «sin activar»), color por uso
  (verde <70 %, ámbar <90 %, rojo agotada), descripción con barra,
  reinicio, conteo de modelos `:free` vigentes y Pass. La clave
  unificada muestra los endpoints. Mejores modelos, descripción
  corta.
- **Verificación**: `go vet ./...` limpio, tests de admin/llmapi/
  playground verdes; en vivo con copia + mock **41/41 checks**
  (la batería de §35 más tema enlazado en `/admin` y
  `/vendor/gollm-material/theme.css` 200 con los tokens). Sin
  navegador headless: no es verificación visual; el aspecto lo
  juzga el dueño en 127.0.0.1:8099.

## 37. Correcciones del diseño tras verlo el dueño (2026-12-19)

Tres correcciones sobre el commit del diseño (§36), en un commit
separado y revertible:

- **Barra TokenHarbor de verdad**: fuera la barra de texto con
  caracteres de bloque (`AllowanceBar`, eliminada; ya no queda
  ningún carácter de bloque en el repo). El Stat de Halogen no
  tiene barra de progreso, así que la card es ahora un widget
  Custom: elemento `gollm-tokenharbor` en JS plano embebido en
  el binario (`admin/elements/`, módulo de assets
  `CustomElements` servido en `/vendor/gollm/elements.js`, sin
  CDN y sin build; el import map del panel resuelve
  `@halogenhq/core/registry`). Barra real con ancho = % usado,
  `role=progressbar`, color por nivel (verde/ámbar/rojo/gris),
  valor corto y detalle en texto limpio. Contrato de datos en
  `tokenharbor-cards.schema.json` junto al elemento.
- **Página sin estilo al clic en una card — causa raíz**: el
  Stat de Halogen enlaza siempre con el Link de Inertia, también
  fuera de `/admin` (el item del sidebar fuera del panel sí es
  enlace plano, por eso el sidebar funcionaba y la card no). La
  visita XHR a `/uso` recibía la página HTML completa con 200,
  que no es una respuesta Inertia, y el cliente la mostraba en
  su hoja de respuesta inválida con el HTML del body pero sin
  el `<style>` del head: fondo blanco, enlaces azules, sidebar
  en línea. Corrección en el servidor para todas las páginas
  propias (Uso, Datos, Cuenta, Playground y login) y cualquier
  clic del panel (cards, sidebar, acciones):
  `shell.FullPageMiddleware`, primero en el stack web, responde
  a una visita Inertia con 409 + `X-Inertia-Location` (protocolo
  de Inertia para salir a página externa), y el cliente hace
  navegación completa con su CSS. Con test permanente
  (`internal/shell/fullpage_test.go`).
- **Endpoints fuera de la card de clave**: la card de clave
  unificada queda limpia (enmascarada; revelar/regenerar en las
  acciones de cabecera). Los endpoints viven en un widget
  propio «Endpoints para conectarte», bloque de código con
  botón copiar en cada base URL (OpenAI-compatible origen+/v1,
  Anthropic origen sin /v1), construidas en el navegador desde
  `location.origin`, nunca hardcodeadas, igual que en Cuenta.
  Elemento `gollm-endpoints` en el mismo módulo embebido.
- **Verificación**: reproducido antes en copia de la BD real
  (visita Inertia autenticada a `/uso` → 200 HTML; bloques y
  endpoints en los props del dashboard). Después, en la misma
  copia: login, dashboard completo e Inertia sin caracteres de
  bloque ni endpoints en la card, `elements.js` servido con
  barra y copiar, visita Inertia a Uso/Datos/Cuenta/Playground/
  login → 409 con `X-Inertia-Location`, navegación completa →
  200 con CSS inline. `go vet ./...` limpio; `go test ./...`
  verde salvo el `TestTheWelcomePageRenders` heredado; JS del
  elemento con `node --check`. Sin navegador headless en la
  ThinkPad: verificación de markup/props, no visual; el aspecto
  lo juzga el dueño en 127.0.0.1:8099. Sin gasto de cuota (la
  allowance de TokenHarbor es lectura).

## 38. CSP bloqueaba los estilos del widget del dashboard (2026-12-19)

El dueño vio el diseño mal y la consola lo explicó:
`Applying inline style violates CSP directive style-src-elem
'self' 'nonce-...'` en `elements.js`. Causa raíz: el módulo de
elementos custom (§37) creaba un elemento `<style>` en runtime
y lo añadía al head, y además fijaba color y ancho de la barra
con estilos inline (`element.style.*`). La CSP del panel solo
admite hojas same-origin o con nonce, así que el navegador
bloqueaba la hoja entera: barra, bloque de endpoints y botones
copiar se pintaban sin estilo.

Corrección sin tocar la CSP (nada de `unsafe-inline`):

- Las reglas `.g-th-*`/`.g-ep-*` viven ahora en la hoja del
  tema (`admin/theme/dist/theme.css`), servida same-origin por
  Halogen junto al resto del tema Material, que ya viajaba así
  y no dependía de estilos inline.
- El nivel de uso viaja como clase (`ok`/`warn`/`danger`/
  `gray`, campo `level` en el contrato del widget) y el color
  lo pone la hoja; el ancho de la barra es un `rect` SVG con
  atributo `width`, no un estilo.
- Test permanente `TestDashboardElementsSinEstilosInline`
  (`admin/csp_test.go`): el módulo no puede crear `<style>`,
  usar `.style.` ni `style=`, y la hoja del tema debe definir
  las clases de los elementos.


## 39. Brecha de texto vs original + contexto/max_tokens (2026-12-19)

Ronda pedida por el dueño: pendientes opinables de §35 primero,
después análisis de brecha de LLM de texto contra el original
(referencia de solo lectura, commit c40b958) e implementar lo
que faltara de texto en orden de valor. Foco solo texto: media
nativa, expansión decision/search y OIDC siguen aparcados.
Durante la ronda el dueño reportó dos cosas que entraron en la
misma ronda: el max_tokens debe configurarse por proveedor y
modelo, y su harness compactaba («Context compacted») a cada
rato con `auto` mientras TokenHarbor directo no.

### El bug de «Context compacted»: causa raíz y corrección

Evidencia: en la BD real solo hay keys de TokenHarbor y los
cuatro modelos `:free` habilitados tenían `context_window`
NULL (se sembraron sin ventana); la entrada `auto` de
`GET /v1/models` no llevaba `context_length` en absoluto. Un
harness que no ve `context_length` asume una ventana pequeña
(la doc de integración de opencode de TokenHarbor: sin
`limit.context` asume 200.000 y compacta hacia 170.000),
mientras TokenHarbor directo reporta 1.048.576 para
DeepSeek V4.1 Flash. El usage no estaba inflado (passthrough
del proveedor; filas recientes con input_tokens pequeños y
coherentes) y no había cap unificado configurado.

Corrección, igual que el original (`services/model-listing.ts`):

- Las filas TokenHarbor conocidas se siembran con su ventana
  publicada (DeepSeek V4/V4.1 Flash y MiMo V2.6 Flash:
  1.048.576; MiMo V2.5 queda desconocida, no se inventa) y el
  arranque rellena las filas existentes con NULL sin tocar un
  valor editado por el dueño.
- `auto`, `fusion`, `auto:<perfil>` y los alias `claude-*`
  anuncian `context_window`/`context_length`: mediana superior
  de las ventanas anunciadas de los modelos disponibles (con
  key), como el original. `auto` lleva además
  `max_context_window` (mayor ventana anunciada entre modelos
  con tools, topada por TPM).
- La ventana anunciada de cada modelo es la cruda / 1,25, el
  factor de seguridad del router: anunciar la cruda dejaba al
  cliente crecer hasta tamaños que el propio fit-check rechaza.
  En la BD real: `auto` anuncia 838.860 (antes: nada).
- Lo mismo en `GET /v1/models/{id}`, `/v1/codex/models`,
  Ollama `show` y Gemini `models` (antes 128.000 fijo o nada).

### max_tokens por proveedor y modelo

Como el original (`lib/sampling-params.ts` + `lib/output-cap.ts`:
el catálogo no tiene columna de límite de salida):

- Efectivo por intento = mínimo entre lo pedido (o el default
  del proveedor/modelo si el cliente no pide), cap unificado
  (`unified_max_tokens`: vacío/off = sin cap, `auto` = 32768, o
  entero), cap de proveedor, cap de modelo, techo aprendido y
  presupuesto de contexto (ventana − entrada estimada). Se
  resuelve por modelo servido, así el failover a un modelo con
  otro límite recorta ese salto a su techo en vez de arrastrar
  un valor inválido por toda la cadena.
- Defaults/caps de plataforma del original: Cloudflare default
  8192, Inferbase 1024/1024, Gizmo 1024/32768, Moondream cap
  4096. TokenHarbor (no está en el original): default 32000 y
  cap 128000, de su doc de integración y páginas de modelo.
- Configurable por el dueño en Ajustes, campo
  `gollm_max_tokens_config` (JSON en settings, sin tocar el
  esquema Nivel B): clave plataforma o `plataforma/modelo`,
  valor `{"default":N,"cap":N}` o un número (cap).
- Techo aprendido: si el proveedor rechaza nombrando su techo
  («max_tokens (128000) exceeds model's maximum output tokens
  (65536)»), se parsea el techo real (no el valor pedido, que
  era el bug del regex anterior), se reintenta el mismo intento
  recortado y el techo se recuerda en memoria por
  plataforma/modelo para las siguientes peticiones. Un reinicio
  lo olvida y se reaprende con un reintento, como el original.
- `max_completion_tokens` se normaliza a `max_tokens` y un 400
  de dialecto reintenta intercambiando el nombre (§35).

### Pendientes de §35: disposición

Hechos: reintento sin `stream_options` si el proveedor lo
rechaza; `max_tokens`/`max_completion_tokens` (arriba); refusal
visible en chat/Responses/Messages/playground; deltas de tool
sin `index` con índice sintético estable por id/nombre;
`text.format.verbosity` y `reasoning.summary` en Responses;
cache tokens y firma thinking en Messages; stop-sequence en
cualquier posición; `count_tokens` cuenta imágenes; embeddings
HF 3D con mean-pool y campo `user` reenviado; límite de cuota
`0` = ilimitado; swap de prioridad transaccional; límites,
contexto, tools y visión del modelo editables en el panel;
selects buscables perfil/modelo con nombre y favicon (con
`OptionLabelsFunc`, sin el que Halogen no arranca).
No hecho a propósito: arrays de tokens en embeddings siguen
rechazados con mensaje claro (no hay tokenizer; inventar la
decodificación sería peor).

### Brecha vs original: tabla

| Área | Estado |
| --- | --- |
| Fit de contexto al rutear (estimado ×1,25 + reserva), suelo min-context, filtro tools | Hecho |
| Clasificación de errores 4xx y failover (modelo/contexto/tools/parámetro) | Hecho |
| Think-tag, rescate tool-call inline (2 dialectos), reparación de argumentos, fence JSON + failover structured | Hecho (dialectos completos DeepSeek/Kimi/GLM y streaming con buffering: pendiente) |
| Stream: keepalive, retener hasta primer token útil, failover de stream vacío | Hecho |
| Registro de gateways OpenAI-compat (34 plataformas más) | Hecho, sin verificación con key real |
| Superficies: completions legacy, models/{id}, usage, moderations, rerank, codex/models, providers, livez/readyz, openapi/docs | Hecho (simplificaciones abajo) |
| Ollama (/api) y Gemini (/v1beta) | Hecho (sin unload keep_alive:0; Gemini sin GET de modelo individual) |
| MCP mínimo (ask/list/health/usage/routing/web_search) | Hecho (streamable HTTP completo y tools de routing/caché: pendiente) |
| Fusion (panel hasta 4 + juez auto) | Hecho simplificado (config panel/juez del original: pendiente) |
| Client profiles (key sk-cp- + system prompt forzado) y URL tokens | Hecho (borrar/editar en panel y rutas admin originales: pendiente) |
| Idempotencia chat no-stream, caché exacta opt-in, guardrail de presupuesto, fecha de sistema opt-in | Hecho (stats/panel de caché y circuit breaker: pendiente) |
| Estrategia global para auto, headers X-Request-ID/routed-via/fallback-trail, CORS, rate limit por IP, alias /v1/v1 y sin /v1, POST /v1 | Hecho |
| Scope de key por modelo, estado invalid filtrado, meta cliente (IP/UA/agente) en requests | Hecho |
| Scheduler de salud periódico | Hecho (cooldown-probe/model-probe/retirement: pendiente) |
| Página Ajustes de texto con todo lo anterior configurable | Hecho |
| Compresión de contexto (pipeline, engines, fidelity gate) | Pendiente, grande: no entra sin orden expresa |
| Context handoff, sticky session + replay reasoning, hedging/TTFB adaptativo | Pendiente, grande |
| Adaptadores dedicados no OpenAI-compat (sail, puter, aclide, aihorde, modelscope, etc.) y quirks nativos (Google nativo, Zhipu consola) | Pendiente por plataforma |
| Egress proxy global/por key/por modelo | Pendiente |
| Descubrimiento/sync programado de modelos, probe de cuota y pronóstico, unify completo con overrides | Pendiente (grupo por model_id con failover: hecho) |
| Estrategias completas (custom weights, peak-hours, exploration, community) y selección de key con concurrencia/reserva mensual atómica | Pendiente |
| Gate de visión duro 422 | No aplica a propósito: se mantiene preferencia para no romper TokenHarbor/catálogo imperfecto |
| Panel embeddings/free-tier/logs/analytics completo, CLI setup/doctor, allowed-hosts | Pendiente |
| Dashboard /api/* del original, clon React | No aplica (Nivel B: solo BD y export/import) |

Simplificaciones declaradas: readyz no distingue
all_rate_limited/all_unhealthy; providers lista nombre =
plataforma; rerank sin MegaNova; codex sin catálogo completo;
openapi mínimo; fusion sin config; caché sin stats; guardrail
solo presupuesto. La caché exacta y la idempotencia usan
delete+insert porque las tablas originales no tienen índice
único en la clave (un ON CONFLICT erroraba en silencio).

### Verificación

Tests nuevos en `internal/llmapi/textgap_test.go`, incluidos
`TestAutoContextAdvertised` (regresión del bug: auto/fusion/
claude/modelo anuncian 838860) y `TestMaxTokensClampPerModel`
(pedido 999999 → 128000 en TokenHarbor, failover a modelo con
cap 4096 → 4096, default 32000 sin pedido, parseo de techo).
En vivo en la BD real tras reiniciar en 8099: `/up`, `/livez`,
`/readyz`, `/login` 200; `GET /v1/models` con la key unificada
anuncia auto/fusion/claude-sonnet-4-5/deepseek/mimo-v2.6 con
context_length 838860; filas TokenHarbor con context_window
1.048.576 rellenado; conteos intactos (116 modelos, 3 keys,
13 requests, 1 usuario). Sin navegador headless en la
ThinkPad: no es verificación visual; el aspecto lo juzga el
dueño. Sin gasto de cuota real (mocks y lecturas).

## 40. Routing como el original: keys, sticky, presupuesto y ventana silenciosa (2026-12-19)

Ronda pedida por el dueño: lento con solo 3 keys de un provider
(TokenHarbor); revisar cómo rutea FreeLLMAPI y aplicarlo así.
Referencia de solo lectura, semántica portada, no código:
`services/router.ts` (selección de key), `routes/proxy.ts`
(sticky), `lib/fallback-loop.ts` (presupuesto/hedge/ventana
silenciosa), `lib/provider-timeout.ts` + registros de
`providers/index.ts` (timeouts), `lib/ttfb-budget.ts`.

### Medición antes (BD real, solo agregados)

- 16 requests registrados: 13 éxitos, todos
  `tokenharbor/deepseek-v4.1-flash:free`, **todos por la key 2**.
  Las keys 2, 3 y 4 están `healthy` y habilitadas; la 3 y la 4
  nunca sirvieron una petición. Los 3 errores son de una key
  anterior que no descifraba.
- Latencia de éxito: media 8.854 ms, mediana 7.871 ms, mín
  1.212 ms, máx 24.512 ms; `auto` (11 éxitos) media 9.562 ms.
  Salida media 1.058 tokens, entrada media 13.040; las tres
  peticiones con entrada de 51-62k tokens tardaron
  14,7-24,5 s: gran parte de la latencia es generación del
  proveedor, no el gateway.
- `ttfb_ms` vacío en 13/13 éxitos y `request_attempts` con 0
  filas: el eje velocidad del scoring no tenía señal TTFB y no
  había traza por salto para diagnosticar.
- Causa raíz de la lentitud evitable, en nuestro camino:
  1. Keys siempre en orden guardado (`healthy`, luego id) y el
     walk se detenía en el primer éxito: sin rotación, sin
     bandit por key, sin reparto por carga. Una sola key
     absorbía todo el tráfico y su límite/concurrencia era el
     techo con 3 keys disponibles.
  2. Timeout por intento de 300 s (no-stream) y 180 s hasta
     cabeceras (stream), cinco veces la paciencia del original
     (60 s estándar): un proveedor colgado retenía el failover
     minutos.
  3. Sin presupuesto total de reintento ni ventana silenciosa:
     el peor caso era candidatos × keys × timeout.
  4. El walk agotaba las keys de un modelo antes de pasar al
     siguiente candidato; el original re-rutea tras cada
     intento.
  5. Sin sticky session: cada turno de una conversación podía
     cambiar de modelo.

### Qué hace el original (y qué no)

- **No hay hedging en paralelo.** Su «hedging» es un aborto por
  presupuesto: failover secuencial con presupuesto de reloj
  (45 s por defecto, `fallback_time_budget_ms` /
  `FALLBACK_TIME_BUDGET_MS`, 0 lo apaga); los intentos 0 y 1
  siempre corren, desde el tercero no se empieza ninguno con
  el presupuesto agotado y uno silencioso en vuelo se aborta
  al vencer. Máx 20 intentos. Disparar intentos duplicados en
  paralelo quemaría cuota free dos veces por respuesta.
- **Ventana silenciosa** de 60 s por intento en stream
  (`fallback_attempt_silent_ms` / `FALLBACK_ATTEMPT_SILENT_MS`):
  stream abierto sin ningún byte se aborta como detenido y se
  pasa al siguiente candidato; plataformas con paciencia de
  primer byte declarada mayor (nvidia/cheapllm 180 s, radeon
  600 s, ollama 120 s) quedan exentas.
- **Timeouts**: 60 s estándar por intento; excepciones de
  arriba; `PROVIDER_TIMEOUT_<PLATAFORMA>` en **milisegundos**
  (0 lo apaga; aquí se interpretaba en segundos, corregido).
  Stall entre bytes de stream: 90 s. Primer byte en stream:
  `max(timeout de chat, stall)`.
- **Selección de key** (`key_selection_strategy`, expuesto en
  su panel de Fallback y en la config declarativa; aquí la
  declarativa ya lo guardaba y el router lo ignoraba):
  `auto` = bandit por key (0,75 fiabilidad Thompson + 0,25
  velocidad, stats 7 días con decay) si alguna key tiene
  datos, rotación round-robin si no; `round-robin` estricto;
  `least-remaining` ordena por cuota restante sobre lo
  anterior. Cursor por plataforma+modelo+endpoint.
- **Sticky**: hash del primer mensaje user o cabecera de
  sesión (`x-session-id` y variantes), TTL 30 min, solo con
  turno assistant previo; el modelo que sirvió va primero y
  el failover recorre el resto. Ámbito separado para `auto`,
  `auto:<perfil>` y grupo de modelo.
- **Presupuesto adaptativo**: endpoint con TTFB histórico lento
  (≥5 éxitos en 7 días, p95 ≥ mitad del presupuesto) gana
  p95 + 10 s, con tope 3× el base.

### Aplicado

- `internal/llmapi/routing_live.go`: selección de key completa
  (bandit/round-robin/least-remaining), sticky, presupuesto,
  ventana silenciosa, timeouts por plataforma y ensanchado
  por p95 TTFB. Desviación declarada: una key que ya sirve
  otra petición ordena detrás de las libres (reparto por
  carga con lease en memoria y expiración); el original solo
  capa concurrencia si se configura
  `MAX_CONCURRENT_REQUESTS_PER_KEY`.
- Walk en **pasadas intercaladas**: pasada 0, primera key de
  cada candidato; pasada 1, segunda; etc. Medido en vivo
  antes de intercalar: modelo lento con 3 keys quemaba la
  ventana silenciosa 3 veces (2.443 ms) antes del rápido;
  después, una (832 ms con ventana de 800 ms y mock de 10 s).
- `ttfb_ms` se registra (primer byte/token; cabeceras en
  no-stream) y cada intento chat deja su fila en
  `request_attempts` (ordinal, offset, duración, outcome,
  error, label de key).
- Ajustes expone `key_selection_strategy`,
  `fallback_time_budget_ms` y `fallback_attempt_silent_ms`
  con los defaults del original en la ayuda.
- Sin romper failover, cuotas, cooldown, clamp de max_tokens
  ni `context_length` anunciado (verificado abajo).
- Arreglo colateral encontrado al verificar: el scheduler de
  salud tumbaba el servidor con una key `custom` (panic de
  `db.From` con contexto background en el probe); ahora el
  probe se recupera por key y registra el aviso.

### Verificación

- `go vet ./...` limpio; `go test ./... -count=1` verde salvo
  el `TestTheWelcomePageRenders` heredado (`internal/llmapi`:
  110 PASS). Tests nuevos en
  `routing_live_test.go` con mocks lentos: rotación 1→2→3,
  bandit elige la key fiable, least-remaining la de más
  cuota, key ocupada detrás de libres, sticky por hash y por
  cabecera, stream silencioso con 3 keys que falla al rápido
  en una ventana, hedge-abort por presupuesto sin ejecutar el
  intento posterior, timeouts por plataforma y env en ms,
  tope de 20 intentos.
- En vivo con **copia** de la BD real + mock local (sin cuota
  real; keys TokenHarbor deshabilitadas en la copia, ventana
  silenciosa 800 ms, selección round-robin): stream `auto`
  lento→rápido en 832 ms (mock dormía 10 s) con trail
  `mock-slow:502,mock-fast:200`; modelo fijo con 3 keys rotó
  1|2|3; sticky mantuvo el modelo tras invertir prioridades
  en la copia y una conversación nueva siguió el orden nuevo;
  `GET /v1/models` 200 con `context_length` en `auto`; traza
  `request_attempts` y `ttfb_ms` poblados en la copia.
- Binario estático `CGO_ENABLED=0`: 79.561.728 bytes.
  Servidor real relanzado en 127.0.0.1:8099 y dejado
  corriendo; conteos de la BD real intactos tras la ronda.
- Pendiente declarado: context handoff y replay de reasoning
  del original no entran; el headroom de least-remaining
  cubre ventanas rpm/rpd/tpm/tpd locales, no el probe de
  cuota del proveedor; el p95 TTFB se agrupa por plataforma
  (el original separa endpoints custom).

## 41. Claves API agrupadas por plataforma + Google AI Studio (2026-12-19)

### Decisión: página propia, no Halogen

Un recurso Halogen es una tabla plana de registros: no renderiza
tarjetas agregadas por plataforma, ni drill-down, ni un formulario
de creación con la plataforma preseleccionada desde la tarjeta.
Como Datos/Uso/Playground, la vista principal es página propia
top-level (`/claves-api`, `handlers/claves`) con el shell y el
sidebar compartidos, enlazada desde el sidebar del panel (item
«Claves API», sort 2). El recurso Halogen `/admin/api-keys` sigue
registrado con `WithoutNavigation()` como CRUD plano de respaldo;
export/import (Datos), health check y caps opcionales no cambian.

### Qué entró

- **Vista agrupada** (`GET /claves-api`): tarjeta por plataforma
  con favicon embebido, nombre, total de claves, cuántas funcionan
  (healthy + habilitada + descifra), cuántas sin probar (unknown
  utilizable) y cuántas no funcionan con motivo corto (no
  descifra / inválida / error / deshabilitada). Con claves primero
  (más claves primero); sin claves agrupadas al final en un
  bloque plegado, con buscador de plataformas. Botón «Crear clave
  API» en la cabecera y en cada tarjeta.
- **Drill-down** (`GET /claves-api/{platform}`): claves de la
  plataforma con etiqueta, clave enmascarada, estado, caps
  mensuales («sin límite» si vacío/0), última prueba y error de
  salud; acciones Probar (el health check existente,
  `llmapi.ProbeKey`, persistido igual que la acción del panel),
  Editar y Borrar; botón «Crear clave API» con la plataforma
  preseleccionada (también vía `?crear={platform}`).
- **CRUD** (`POST/PUT/DELETE /claves-api/keys[/{id}]`,
  `POST /claves-api/keys/{id}/probar`): mismas reglas que el
  formulario Halogen — cifrado AES-256-GCM del original, custom
  exige URL base, Cloudflare `account_id:api_token`, Google ASCII,
  caps opcionales (vacío = sin límite, guardado 0), edición con
  clave vacía conserva la guardada. La clave en claro nunca se
  muestra de vuelta. Diseño Material oscuro lima como Datos/Uso,
  iconos Lucide embebidos (nuevos: pencil, trash-2, chevron-left,
  chevron-right, x), sin CDN ni estilos inline.
- El sidebar propio y el middleware de página completa conocen
  `/claves-api` (y su drill-down).

### Google AI Studio: ya estaba, ahora visible

Verificado contra la BD real (solo lectura) y la referencia
(`freellmapi-referencia`, solo lectura): la plataforma `google`
ya existía con sus modelos free de AI Studio sembrados por las
migraciones del original, con el estado final de la referencia —
no faltaba sembrar nada y no se añadió ninguna fila:

| Modelo | Habilitado | rpm | rpd | tpm |
|---|---|---|---|---|
| gemini-2.5-pro | no (fuera del free) | 5 | 50 | 250000 |
| gemini-2.5-flash | sí | 10 | 20 | 250000 |
| gemini-2.5-flash-lite | sí | 15 | 20 | 250000 |
| gemini-3.1-flash-lite-preview | sí | 15 | 20 | 250000 |
| gemini-3-flash-preview | sí | 10 | 20 | 250000 |
| gemini-3.1-pro-preview | no | 5 | 20 | 250000 |
| gemini-3.5-flash | sí | 10 | 20 | 250000 |
| gemma-4-31b-it | sí | 15 | 1000 | 250000 |
| gemma-4-26b-a4b-it | sí | 15 | 1000 | 250000 |

9 modelos (7 habilitados), todos en `fallback_config`, ventana
diaria de Pacífico en el router (§21) y adaptador por el endpoint
OpenAI-compatible oficial de Gemini (§18). Lo que faltaba era
visibilidad: el nombre de la plataforma pasa a «Google AI Studio
(Gemini)» (registro y decisión) y su tarjeta queda visible en la
vista agrupada aunque no tenga claves, con su botón «Crear clave
API» preseleccionado y la ayuda de pegar la key de AI Studio.

### Verificación

- `go vet ./...` limpio; `go test ./... -count=1`: 13 paquetes
  ok, único FAIL el heredado `TestTheWelcomePageRenders`. Tests
  nuevos en `handlers/claves` (conteos/orden/motivos, validación,
  markup agrupado y drill Google, sin estilos inline); el test
  permanente de JS inline cubre la página nueva.
- En vivo con **copia** de la BD real + mock local (sin cuota;
  scheduler de salud apagado en la copia): 27/27 — login demo,
  `/admin` y `/claves-api` 200, conteos correctos con mezcla
  healthy/error/inválida/deshabilitada/no-descifra/sin-probar
  (TokenHarbor 3 funcionan; custom 4 = 1 funciona + 3 no con
  motivos; groq 2 = 1 sin probar + 1 no descifra), drill-down,
  crear Google preseleccionada guarda cifrado y se ve
  enmascarada, editar (caps y clave conservada), Probar buena
  healthy / mala invalid contra el mock, export de Datos sigue
  (200, incluye la key mock), borrar, y `/admin/api-keys` 200.
- BD real relanzada en 127.0.0.1:8099 y dejada corriendo: login
  demo, `/admin`, `/claves-api`, drill Google y TokenHarbor 200
  con las 3 claves TokenHarbor intactas, sin gastar cuota.
- Sin navegador headless en la ThinkPad: verificación de
  markup/props por HTTP, no visual.

### Corrección: selector de proveedor y sidebar solo texto

- El dueño reportó que al dar clic en el select de proveedor la
  lista se ocultaba sola y que faltaba el input para escribir y
  buscar. Descartado Bitwarden (deshabilitado y el bug seguía):
  la causa estaba en nuestro JS/CSS — al abrir el formulario se
  enfocaba el campo de clave y después arrancaba un
  `scrollIntoView` suave dentro del contenedor con scroll
  (`.g-main`); el popup nativo del `<select>` se descarta cuando
  su ancla se mueve, y el select además iba envuelto en un
  `<label>`.
- Corrección de raíz: combobox propio en el formulario de claves
  (input «Escribe para buscar proveedor…» + lista DOM con
  favicons, filtro en vivo por nombre/plataforma/tipo, abre al
  clic/foco y solo cierra al elegir, Escape o clic fuera real;
  validación al guardar si el texto no coincide con un
  proveedor). Apertura del formulario con scroll instantáneo y
  foco con `preventScroll`, sin nada moviéndose después. El
  buscador principal de plataformas se mantiene. Labels del
  formulario explícitos con `for` correcto e ids únicos en toda
  la página (test permanente): clic en «Etiqueta» enfoca su
  input, no el de clave.
- Campos del formulario de claves y buscadores con
  `autocomplete="off"`, `data-bwignore="true"` y
  `data-lpignore="true"` para que los gestores de contraseñas no
  inyecten su menú ahí; el login no lleva esos atributos y sigue
  autocompletando.
- Sidebar solo LLM de texto: Decisiones, Especialistas, Modelos
  media y Búsqueda fuera del sidebar del panel Halogen
  (`WithoutNavigation()`), del shell propio y del playground.
  Solo superficie visible: recursos, endpoints y tablas siguen
  registrados sin cambios.

- Corrección posterior del combobox (mismo día): elegir proveedor
  dejaba el selector abierto y los clics en Etiqueta/clave caían
  en la lista. Causa exacta, reproducida en simulación DOM con el
  script real: el handler de `focus` del buscador abría la lista y
  el clic en una opción devolvía el foco al buscador tras cerrar,
  así que se reabría; abierta, la lista (absoluta) tapaba
  Etiqueta/Clave. Arreglo: el foco ya no abre (abre al clic, al
  escribir o ArrowDown), `mousedown` de la opción sin robar foco,
  al elegir el foco va a Etiqueta, `focusout` cierra al salir del
  combobox y opciones con `tabindex="-1"`. Test permanente
  `TestComboboxProveedorFlujoCompleto` (Node + DOM falso) con el
  flujo completo: escribir «google», elegir, lista cerrada, foco
  en Etiqueta, clic en Etiqueta/token sin reabrir.

- Segunda corrección del selector (mismo día): el dueño reportó
  que el problema persistía tal cual tras la corrección anterior
  (elegir Google AI Studio dejaba el selector abierto y el clic
  en Etiqueta/token lo reabría) y preguntó si era bug de la
  librería o de las imágenes metidas en el selector. Respuesta
  con evidencia: no es la librería — `/claves-api` es página
  propia (`handlers/claves`, sin import de Halogen; el recurso
  Halogen es `/admin/api-keys`, aparte, y ahí el select
  funcionaba). Las imágenes sí eran una trampa real: cada opción
  era un botón con el favicon `<img>` dentro, sin
  `pointer-events:none` ni `draggable=false`, y un `<img>`
  arrastrable puede cancelar el clic si el puntero se mueve entre
  `mousedown` y `mouseup`, dejando la lista abierta sobre
  Etiqueta/Clave. Además la respuesta de la página no llevaba
  `Cache-Control` ni ETag con el JS inline, así que una pestaña o
  caché vieja hacía que las correcciones parecieran no aplicarse;
  los síntomas eran idénticos a los de la versión previa a la
  corrección anterior. Sin navegador headless en la ThinkPad no
  se pudo reproducir en un navegador real, así que en vez de una
  tercera corrección sobre el combobox se eliminó la clase entera
  de fallo.
- Arreglo de raíz: proveedor con `<select>` nativo como antes de
  la vista agrupada (que funcionaba) + buscador separado
  («Buscar proveedor…») que filtra las opciones reconstruyéndolas
  y con Enter elige la primera coincidencia y pasa el foco a
  Etiqueta. El popup lo abre y lo cierra el navegador: al elegir
  o al hacer clic fuera se cierra y ningún clic en Etiqueta/clave
  puede reabrirlo; no hay lista DOM absoluta que tape campos ni
  imágenes dentro de las opciones (un `<option>` nativo no las
  admite). Los favicons quedan en las tarjetas y el drill-down,
  ahora con `pointer-events:none`. El label de «Habilitada» ya no
  envuelve el checkbox. Test permanente de markup sin trampas:
  todo botón con `type` explícito, ningún label envolviendo un
  control, ninguna imagen dentro del select, ids únicos y labels
  con `for` correcto. `Show` responde `Cache-Control: no-store`
  (página de sesión con JS inline: nunca se cachea).
- Verificación: `go vet ./...` limpio; `go test ./... -count=1`:
  13 paquetes ok, único FAIL el heredado
  `TestTheWelcomePageRenders`; en `handlers/claves`,
  `TestSelectProveedorFlujoCompleto` (Node + DOM falso: buscar
  «google» filtra, Enter elige Google y el foco va a Etiqueta,
  clic en Etiqueta/token sin reabrir nada, custom muestra URL
  base) sustituye al test del combobox. En vivo con la BD real en
  127.0.0.1:8099 (sin gastar cuota): login demo, `/claves-api`
  200 con `Cache-Control: no-store`, select nativo con la opción
  Google y sin restos del combobox, JS servido parsea
  (`node --check`), drill Google 200, `?crear=google` con Google
  preseleccionada, `/admin/api-keys` 200 y conteos intactos
  (3 claves TokenHarbor healthy). Servidor real dejado corriendo
  en 8099 con el binario nuevo. Sin navegador headless: la
  verificación es de markup/HTTP y simulación DOM; el dueño debe
  recargar la pestaña una vez (Ctrl+F5) para descartar la página
  vieja que tuviera abierta.
- Causa real del foco a «Buscar proveedor» (2026-12-19, tras
  tres correcciones que no lo resolvieron): la sección del
  formulario llevaba `data-crear` con la preselección inicial
  (`<section id="formCard" data-crear="">`) y el JS enganchaba el
  handler de los botones «Crear» con el selector genérico
  `[data-crear]`, así que también se lo enganchaba a la sección
  entera. Cualquier clic en un input burbujeaba hasta la
  sección, ejecutaba `abrirCrear("")` —que además reseteaba los
  campos— y `mostrarForm(platformSearch)` devolvía el foco a
  «Buscar proveedor». No era Halogen, ni Bitwarden, ni las
  imágenes, ni el select: era el atributo compartido entre
  botones y contenedor. Corrección: la preselección viaja en
  `data-crear-inicial` (ningún handler lo escucha) y los
  handlers de crear/editar/probar/borrar solo escuchan
  `button[data-...]`. Test permanente en
  `TestPageGroupedMarkup`: formCard sin `data-crear`, selectores
  solo de botón, sin `autofocus` y `.focus(` exactamente 3
  veces (apertura del formulario + Enter en el buscador).

## §42. Uso Google AI Studio, mejores free primero y Gemini vigente (2026-12-19)

- **Google no tiene endpoint de cuota con API key.** Evidencia:
  foro oficial de Google AI (2026-12-01) — sin API pública, sin
  scope OAuth y sin headers de rate-limit para leer cuota/uso
  restante de una key de AI Studio; el uso vive en las páginas
  Rate Limit / Usage de AI Studio y en Cloud Monitoring, por
  proyecto (los límites son por proyecto, no por key, y el rpd
  reinicia a medianoche del Pacífico). No se inventa el dato:
  card «Google AI Studio» en el dashboard solo si hay key
  google, con estimación local (límites free del catálogo menos
  uso registrado vía GoLLM-API en `rate_limit_usage` desde la
  medianoche del Pacífico, barra real y quedan hoy por modelo).
  Si la key se usa fuera, la estimación se queda corta y la
  card lo dice.
- **Mejores modelos free primero en `auto` pelado**
  (`OrderBestFreeFirst`): favoritos del dueño, rutas free antes
  que probables de pago (TokenHarbor/OpenRouter sin `:free` al
  final) y puntuación calidad del catálogo 55 % + medición 7
  días 20 % + holgura de límites free 15 % + contexto 10 %,
  menos penalización viva por fallos. Perfiles conservan su
  orden/estrategia; sticky, presupuesto y selección de key
  (§40) intactos. Con estrategia global, este orden es la base.
- **Gemini vigente para usuarios nuevos.** Error real del dueño
  con su key: 404 «gemini-2.5-flash-lite is no longer available
  to new users… use gemini-3.5-flash-lite». Google limita la
  familia 2.5 a usuarios previos; desde 2026-12-01
  `gemini-2.5-flash` enruta a 3.5 Flash-Lite y `2.5-pro` a 3.8
  Flash, pero `2.5-flash-lite` no enruta. `EnsureGoogleModels`
  (arranque y tras sync de catálogo, semilla idempotente
  `source='gollm'`, igualdad BD intacta) siembra/habilita la
  lista vigente de texto free del catálogo firmado 2026.12.19
  (3.8/3.7/3.6/3.5 Flash, 3.5/3.1 Flash-Lite, 3 Flash Preview,
  alias latest, Gemma 4; límites 10-15 rpm/20 rpd/250k tpm,
  Gemma 1000 rpd, contexto 1.048.576 / 32.768) y deshabilita
  los muertos para nuevos (2.5-flash, 2.5-flash-lite, 2.5-pro,
  3.1-flash-lite-preview, 3.1-pro-preview) aunque el feed los
  traiga enabled. Nada se borra. `auto` ya no intenta modelos
  muertos de Google.

## 43. Sidebar único, port a páginas propias y fuera Halogen; providers free, custom editables y reintentos 429 (2026-12-19)

Orden del dueño: el sidebar cambiaba de apariencia entre páginas;
portar todo a páginas propias con diseño fijo único y eliminar
Halogen. Hecho por tramos con commit por tramo verificado
(`b9279dd` vistas, `e0bdafe` providers, `9145f27` custom+429 y el
retiro de Halogen en el commit de esta sección):

- **Vistas propias con shell único** (`handlers/panel`): Panel
  `/panel` (stats, mejores modelos, cards TokenHarbor/Google,
  endpoints con copiar), Modelos `/modelos` (filtros, favoritos,
  paginación acotada, edición), Perfiles `/perfiles` (CRUD con
  las reglas del original), Orden auto `/orden-auto` y Modelos
  de perfil `/modelos-perfil` (subir/bajar, toggles, edición de
  prioridad, alta buscable). Mismo sidebar en todas las páginas
  (248px, fondo, logo, entradas, orden, iconos, activo, logout;
  el Playground genera su nav desde `shell.Items`). Test de
  markup de entradas/orden en `internal/shell`. Sin estilos
  inline, JS verificado, `Cache-Control: no-store`.
- **Halogen fuera del binario y de las dependencias**: paquete
  `admin/` borrado (orden explícita del dueño), middleware
  Inertia retirado, login sin `accounts.RecordLogin`,
  `go mod tidy` sin `halogenhq.dev/halogen` en go.mod/go.sum.
  Redirects de las rutas viejas: `/admin`→`/panel`,
  `/admin/models`→`/modelos`, `/admin/profiles`→`/perfiles`,
  `/admin/fallback`→`/orden-auto`,
  `/admin/profile-models`→`/modelos-perfil`,
  `/admin/api-keys`→`/claves-api`; `/` y el login aterrizan en
  `/panel`. API, BD y routing intactos. Las vistas ocultas de
  media/búsqueda/decisiones/especialistas no se portaron (ya
  estaban fuera del sidebar por orden del dueño; sus endpoints
  /v1 siguen vivos).
- **Providers free del original que faltaban**: 33 plataformas
  OpenAI-compat nuevas con la base URL de la referencia (aclide,
  aihorde, apinex, beatapi, blaze, blockrun, electronhub,
  freeinference, freemodel, gizmo, inferbase, iteracompute,
  jamai, kenari, kiosapi, llmkiwi, llmtr, meldport, modelscope,
  moondream, nabh, novai, onomeo, plugsky, router9, simplellm,
  speka, typhoon, zro, meganova, voidai, munito, kado), semilla
  idempotente de 52 modelos free (top 3 por plataforma del
  catálogo firmado 2026.12.19, límites y contexto del feed), el
  sync de catálogo incluye ahora todas las plataformas
  enrutables, 26 favicons nuevos del dominio oficial embebidos
  (53 total; electronhub, freeinference, iteracompute, onomeo,
  typhoon, voidai y kado usan el fallback). Fuera de chat por no
  ser OpenAI-compat: sail, puter, apify, hfspaces y roboflow
  (adaptadores dedicados del original) y freeai/varosity
  (media). En Claves API cada plataforma lleva enlace «Crear
  cuenta / Obtener clave» a su página oficial de registro/API
  keys (URLs de la lista PLATFORMS del original).
- **Providers custom editables y descubrimiento de modelos**:
  cada clave custom es un provider distinto con su tarjeta;
  nombre visible editable en `api_keys.group_label` (vacío =
  host de la URL base; api.numes.ai deja de ser «Custom OpenAI
  provider»). Botón Editar provider solo en custom (nombre
  visible, URL base, etiqueta). «Verificar modelos» hace
  GET {base_url}/models con la clave guardada, cruza los ids
  reales con el catálogo conocido (contexto/límites/vision/
  tools de deepseek y demás), detecta patrones free en el
  nombre (:free, -free, free-, etc.) marcados y
  preseleccionados con «Importar free detectados» de un clic, y
  el contexto es editable por modelo antes de importar. Los
  importados quedan platform='custom' con key_id y
  endpoint_scope=URL base, enrutables en auto. Mock-verificado;
  no se gastó cuota real.
- **Reintentos ante 429**: «Demasiadas solicitudes» reintenta la
  misma key hasta 10 veces con espera (Retry-After del provider
  o backoff 1s, 2s, 4s… con tope 30s por espera) antes de pasar
  a la otra key, en todos los providers de chat. Solo 429
  transitorio (el provider rechazó sin generar: no quema cuota
  de generación), la espera nunca cruza el presupuesto total de
  routing y es configurable en Ajustes (`gollm_429_retries`,
  vacío = 10, 0 = apagado, máximo 10).

- **«Revisar modelos» en todos los providers** (precisión del
  dueño): el botón vive en el detalle de cada provider de Claves
  API y en cada clave, no solo en custom. Usa una key sana del
  provider, GET {base}/models (base_url de la clave o la
  registrada de la plataforma; Cloudflare resuelve su plantilla
  {account}), detecta free por patrón, cruza con el catálogo y
  propone importar de un clic. Solo listado de modelos: no gasta
  cuota de chat. Importar en plataforma normal crea la fila de
  catálogo compartida (sin key_id); en custom, la del provider.

- Corrección editar provider custom: botón «Editar provider» visible en la tarjeta del provider y en la cabecera de su drill-down (antes solo Editar por clave dentro de la tabla), con el nombre visible actual precargado (group_label u host, p. ej. api.numes.ai), URL base y etiqueta editables; al guardar vuelve al drill-down del provider renombrado y, si cambia la URL base, los modelos importados mueven su endpoint_scope con él sin cambiar key_id. Test TestEditarProviderCustomVisible.

- Picker del playground: solo modelos realmente enrutables (key habilitada que descifra); fuera modelos de providers no configurados. Agrupa por nombre visible del provider: custom con group_label u host (api.numes.ai), auto primero. Test TestModelsPicker actualizado.

- Agregar clave API con provider fijo: desde la card de un
  provider (también custom) «Agregar clave API» abre un modal
  del kit (backdrop/dialog) que solo pide clave y etiqueta,
  con el provider preseleccionado y fijo (en custom viajan
  URL base y group_label existentes, sin pedirlos). En el
  drill-down `/claves-api/custom?provider=...` el modal pide
  todo menos el nombre del provider: clave, etiqueta, URL
  base (precargada si el provider ya tiene claves),
  habilitada y caps opcionales; el nombre viaja fijo en
  group_label y nunca se vuelve a preguntar. El formulario
  completo queda para crear sin provider (botón general,
  custom genérico) y para editar. Guardado verificado en
  copia de la BD, sin gastar cuota real.

- Iconos copiar/editar/regenerar del playground invisibles,
  causa raíz real (2026-12-19): los iconos sí existen
  (Lucide embebido en ICON_SVG: copy, pencil, refresh-cw,
  check, con path/rect y stroke=currentColor), pero los
  botones se creaban con placeholder <i data-lucide> y
  refreshIcons() corría antes de insertar la fila en el
  documento; querySelectorAll no encontraba los placeholders
  de una fila aún no insertada y quedaban vacíos. Las
  correcciones de opacidad/tamaño no tocaban eso. Ahora el
  botón lleva el SVG directo (ICON_SVG[icon]), el swap
  copiar/check también, y la fila se inserta antes de
  refreshIcons(). Test TestMsgActionsVisiblesEnReposo exige
  SVG directo y prohíbe el placeholder en iconBtn.

## 44. Regenerar con el modelo seleccionado y orden auto de mejor a peor (2026-12-19)

- **Bug del dueño**: cambiar de modelo en el picker y dar
  Regenerar tomaba el modelo anterior. Causa raíz doble:
  (1) el sticky de sesión (§40) fijaba el modelo que sirvió
  la respuesta anterior también al regenerar — en `auto` la
  re-tirada volvía al mismo modelo aunque el orden hubiera
  cambiado — y (2) la recarga de la conversación al terminar
  un turno restauraba el picker al modelo guardado,
  revirtiendo en silencio un cambio hecho mientras llegaba
  la respuesta. Corrección: regenerar viaja con el modelo
  explícito del picker en el momento del clic, el backend
  marca la ruta como fresca (`llmapi.WithFreshRoute`: sin
  sticky en esa petición, el nuevo servido pasa a ser el
  sticky siguiente) y la recarga ya no revierte un cambio de
  picker posterior al envío. Editar/enviar conservan el
  sticky normal.
- **Orden auto, diagnóstico**: la página Orden auto mostraba
  la prioridad guardada, pero el recorrido en vivo
  re-puntuaba en cada petición (§42) y editar la prioridad
  apenas cambiaba nada; además los importados custom
  (51 modelos, `intelligence_rank=50`, tier `Custom`) caían
  al fondo por detrás de cualquier Small del catálogo, y
  modelos no-chat importados (embed/rerank/TTS) estaban en
  la cadena de chat.
- **Criterio documentado** (`internal/llmapi/bestfree.go`):
  favoritos ★ primero; no-chat (embed/rerank/TTS/audio/
  imagen por nombre) al final; rutas probablemente de pago
  (TokenHarbor/OpenRouter sin `:free`) tras las free;
  puntuación calidad 50 % (tier + intelligence_rank; sin
  tier pero con rank de catálogo manda el rank, y en
  importados custom sin rank útil se estima por familia/
  versión/línea del nombre — max/ultra/pro arriba,
  plus/omni/flash en medio, lite/mini/nano y parámetros
  pequeños abajo, con tokens y no substrings: «minimax» no
  es línea Max) + medición 7 días 20 % (fiabilidad; la
  latencia media no se usa como TTFB) + holgura de límites
  free 15 % + contexto 10 % + speed_rank 5 %. Es una
  estimación declarada, no un benchmark.
- **Aplicado y editable**: «Reordenar por calidad» en Orden
  auto (y comando `gollm:orden-auto`) reescribe las
  prioridades 1..N de `fallback_config` y de cada perfil
  (`profile_models`) sobre todas las filas de cada cadena,
  activos de chat primero y el resto después, sin tocar
  membresía ni `enabled` (los deshabilitados/muertos no se
  reactivan ni se borran; custom importados incluidos). El
  recorrido en vivo del `auto` pelado ahora respeta esa
  prioridad guardada — la que se ve y se edita en Orden
  auto, subir/bajar incluido — con favoritos primero,
  pago/no-chat al final y la penalización viva demotando
  posiciones; la puntuación solo reescribe prioridades al
  reordenar. Perfiles conservan su estrategia (priority =
  orden guardado, presets puntúan encima), y sticky,
  presupuesto y selección de key (§40) quedan intactos
  salvo la excepción de regenerar.
- **BD real reordenada** (226 modelos, 208 habilitados,
  222 en fallback habilitados, 1 perfil Default, 10 keys;
  conteos intactos, solo cambiaron prioridades). Top del
  orden auto: 1 google/gemini-3.8-flash, 2
  custom/qwen/qwen3.8-max:free, 3
  custom/qwen/qwen3.8-max-preview:free, 4
  custom/qwen/qwen3.7-max:free, 5
  nvidia/minimaxai/minimax-m2.7, 6
  opencode/deepseek-v4-flash-free, 7 nvidia/z-ai/glm-5.1,
  8 nvidia/deepseek-ai/deepseek-v4-pro, 9
  nvidia/moonshotai/kimi-k2.6, 10
  opencode/nemotron-3-ultra-free. Entre los enrutables con
  key hoy (google/tokenharbor/custom) siguen
  subq-savant-1.4, qwen3.6-max-preview,
  nemotron-3-ultra-550b, gemini-3.7-flash,
  gemini-flash-latest, gemini-3.5/3.6-flash, qwen3-max,
  glm-5.3, intellect-4, glm-5.3-flash, qwen3.5-397b y
  tokenharbor/deepseek-v4.1-flash:free (posición 40, con
  su medición 14/17 éxitos). Embed/rerank/TTS quedan en
  posiciones 200+ y las rutas TokenHarbor sin `:free`
  deshabilitadas cierran la cadena (223-226).
- **Verificación**: `go vet ./...` limpio; `go test ./...
  -count=1` verde salvo el `TestTheWelcomePageRenders`
  heredado. Tests nuevos: regenerar con modelo cambiado
  (el motor ve el nuevo y queda guardado),
  `TestStickyFreshRouteReRolls` (mock: orden invertido +
  sticky mantiene, regenerar sirve el nuevo y pasa a ser
  sticky), estimación custom (Max > Flash > pequeño,
  no-chat al final), `OrderAutoChain` respeta la prioridad
  guardada/favoritos/penalización y `ReorderAutoChains`
  sobre BD en memoria (1..N, activos primero, enabled y
  membresía intactos). En vivo sobre copia de la BD real
  (puerto 8107, sin cuota): login, `/orden-auto` 200 con
  botón y top nuevo, POST reordenar 302 con aviso «226
  modelos en auto y 1 perfiles», `/playground` 200 con el
  JS nuevo. Binario estático `CGO_ENABLED=0` de 45.600.256
  bytes; servidor real relanzado en 127.0.0.1:8099 con la
  BD reordenada y dejado corriendo (`/up` 200, login 302,
  `/orden-auto` y `/playground` 200, picker con 66
  modelos enrutables). Sin gastar cuota real.

## 45. Pulido de texto: 429 verificado, limpieza y paginación acotada (2026-12-19)

- **429, verificado que ya estaba** (§43): ante un 429
  transitorio se reintenta la misma key hasta 10 veces con
  espera `Retry-After` del provider (o backoff 1s, 2s, 4s…
  con tope 30s por espera) antes de pasar a la otra
  key/modelo, en todos los providers de chat porque el
  reintento vive en el intento genérico
  (`internal/llmapi/llmapi.go`), sin cruzar el presupuesto
  total de routing (§40) y configurable en Ajustes
  (`gollm_429_retries`, vacío = 10, 0 = sin reintentos,
  tope duro 10). Tests mock existentes:
  `Test429RetrySameKeyThenSuccess` (Retry-After respetado,
  sin banquear la key) y `TestFailoverOn429ToSecondKey`
  (1 + 10 reintentos en la primera key y recién entonces la
  segunda: 12 llamadas).
- **Limpieza autorizada**: `storage/` queda solo con
  `gollm.db`, `.encryption-key`, `gollm-api.exe`,
  `backups/`, `start-server.bat` y `.gitkeep` (fuera el
  scratch de verificación acumulado de rondas anteriores).
  Fuera también el frontend del esqueleto sin usar
  (`resources/js`, `resources/css`); quedan
  `resources/resources.go` y `resources/views`, que el
  framework sigue registrando.
- **Test heredado arreglado**: `TestTheWelcomePageRenders`
  esperaba la página Inertia Welcome del esqueleto; ahora
  afirma la realidad: `/` redirige a `/panel` y sin sesión
  se llega al login de GoLLM-API. `go test ./...` queda
  verde completo, sin excepciones documentadas.
- **Paginación acotada a 4 números** en las tablas propias
  (Modelos, Orden auto, Modelos de perfil): pager compartido
  (`handlers/panel/pager.go`) con Anterior/Siguiente,
  ventana de máximo 4 números alrededor de la página actual
  y elipsis; antes la ventana llegaba a 7 números. Los
  enlaces de Modelos conservan búsqueda, plataforma,
  habilitados y favoritos (este último se perdía al
  paginar). Tests nuevos `TestPageWindowAcotada` y
  `TestRenderPagerCuatroNumeros`.
- **No entra en esta ronda, con motivo**: compresión de
  contexto y context handoff/replay de reasoning son
  subsistemas grandes del original (§39/§40) que cambian
  qué ve el modelo; meterlos en un pulido sin orden expresa
  arriesga la fidelidad de las conversaciones de trabajo
  del dueño. El probe de cuota del proveedor para headroom
  solo existe donde el provider lo expone (TokenHarbor,
  ya usado en el router y el dashboard; Google AI Studio
  no expone endpoint de uso, §42): el resto sigue con
  headroom local de ventanas rpm/rpd/tpm/tpd.

## 46. Pulido de páginas, Cuenta solo cuenta, sidebar colapsable y ranking global (2026-12-19)

- **Cuenta solo cuenta**: `/cuenta` lleva usuario, cambiar
  contraseña y sesión/cerrar sesión. La clave unificada
  (revelar/regenerar con reauth y copiar) y los endpoints
  salieron de Cuenta y viven en el Panel: botones que abren
  el modal en el propio dashboard (antes enlazaban a
  `/cuenta#clave-revelar`), bloque de endpoints con copiar
  que ya no destruye el icono y restaura la etiqueta. Los
  POST de reauth siguen en `/cuenta/key/reveal|regenerate`;
  en el markup de Cuenta no queda ni clave ni endpoint.
- **Sidebar ocultar/mostrar** como el de la librería
  anterior: botón en la cabecera de todas las vistas propias
  y del playground; en escritorio colapsa a iconos (68 px,
  etiquetas ocultas, tooltip por entrada), estado persistente
  en `localStorage` (`gollm-sidebar`, restaurado antes de
  pintar el contenido) y en móvil sigue el drawer con
  backdrop. `aria-expanded`/`aria-controls` en el botón.
- **Pulido página por página** (Panel, Modelos, Perfiles,
  Orden auto, Modelos de perfil, Claves API, Uso, Datos,
  Ajustes, Cuenta, Playground, Login): h1 a 24 px con icono
  en todas (Datos lo llevaba fuera del h1; Claves 22 y Panel
  26), padding de `main` común en Claves/Datos, cero estilos
  inline en el markup servido (Ajustes, Datos, Uso —barras
  por `data-w`—, Cuenta y el modal del Panel con `hidden`),
  tablas con scroll horizontal en móvil (Panel, Ajustes,
  Uso, Datos), `focus-visible` en shell y login, roles
  `alert`/`status` en avisos del Panel, clase duplicada del
  botón de salir del playground corregida y `[hidden]`
  blindado contra `display:flex`. Títulos, vacíos, español e
  iconos revisados; `no-store` en todas.
- **Ranking global de modelos**: un solo archivo editable,
  `ranking-modelos.txt` en la raíz (junto al ejecutable o
  `GOLLM_RANKING_FILE`), una nota de 0 a 100 por nombre de
  modelo (`kimi-k2.6 = 95`). Cada provider que tenga ese
  modelo hereda la nota, sin repetir por provider: el nombre
  se normaliza (sin prefijo, sin `:free` ni fecha) y una
  línea cubre variantes salvo línea más específica. Semilla
  de 156 modelos generada desde el catálogo (tier +
  intelligence_rank). «Reordenar por calidad» ordena `auto`
  por ranking global (50 %) + medición local 7 días (20 %) +
  holgura free (15 %) + contexto (10 %) + velocidad (5 %);
  sin línea, calidad del catálogo. Se relee al cambiar el
  archivo, sin reiniciar. Formato documentado en el propio
  archivo, en el README y junto al botón de Orden auto.
  Test `TestGlobalRankingInheritsAcrossProviders`.
- **Verificación**: `go vet ./...` limpio, `go test ./...`
  verde completo. BD real en 8099: login 302 y las 11 rutas
  propias 200 con `no-store`, toggle presente en todas,
  cero `style=` en el markup, JS inline parsea en todas,
  Cuenta sin clave/endpoints y Panel con modal y endpoints.
  Sin navegador headless: no hay capturas; el colapso y el
  modal se verificaron por markup/CSS/JS servidos. Conteos
  intactos salvo una clave API creada por el dueño durante
  la ronda (api_keys 10 → 11, visto en el log del servidor).
  Servidor real dejado corriendo en 127.0.0.1:8099.

## 47. Saturación de relays (Numes/Naga) no es error (2026-12-19)

- **Hallazgo en BD real (solo lectura)**: en `requests` no había
  429/503 de Numes/Naga; sus errores eran de modelo/petición
  («No endpoints found that support image input», modelo no
  encontrado) y las keys funcionaban justo después. Lo que las
  marcaba «error» en el panel era el sondeo de salud: el
  scheduler panica en el sondeo custom de decisión
  (`db.From(ctx)` sin contexto de petición) y persistía
  `status='error'`, `last_health_error='sondeo de salud
  interrumpido'` en TODA key custom (Numes, Naga, xkiro) en
  cada tick, aunque respondieran bien.
- **Clasificación** (`internal/llmapi/saturacion.go`):
  saturación transitoria = 429, 503/529 overloaded o frase de
  rate limit/capacidad («temporarily rate-limited upstream»,
  «no endpoints available», «too many concurrent»…) en otro
  4xx/5xx. Error real sigue siendo 401/403 (key), 404/410
  (modelo) y 400 de la petición sin frase de saturación.
- **Chat**: la saturación reintenta la misma key con espera
  (Retry-After o backoff, mismo ajuste `gollm_429_retries`,
  antes solo 429) y luego hace failover a otra key/modelo, con
  cooldown corto (Retry-After acotado a 30 s–5 min; antes un
  429 podía banquear hasta un día) y sin penalización del
  modelo en el routing (fuera `penaltyPer429`). El intento se
  registra con prefijo «saturado (transitorio, no es error de
  la key):» para distinguirlo en Uso, y si todo falla por
  saturación el cliente recibe 503 `overloaded_error` /
  `provider_saturated`, no 502 `upstream_error`.
- **Salud/panel**: el sondeo marca `Saturated` y quien persiste
  (scheduler y «Probar» de Claves API) conserva el estado
  anterior —una key sana sigue sana— anotando solo el
  diagnóstico; un `error` previo pasa a `unknown` (sin
  confirmar). El scheduler ya no panica con keys custom: usa
  un store sin `DecisionStore`, así que manda el sondeo
  `GET /models`. En Claves API, saturado/interrumpido cuenta
  como «sin probar · saturado», no como key rota, y «Probar»
  lo dice en español sin tono de error.
- **Verificación**: mocks 429/503 (`TestIsSaturation`,
  `TestSaturacion503ReintentaMismaKey`,
  `TestSaturacionTotal503CooldownCorto`,
  `TestProbeSaturadoNoInvalida`, `TestClassifySaturadoNoEsError`),
  `go vet ./...` limpio y `go test ./...` verde; BD real en
  8099 con rutas 200 y conteos intactos, sin gastar cuota
  real. Servidor real dejado corriendo en 127.0.0.1:8099.


## 48. Providers configurados a oficiales: Numes, XKiro, Naga (2026-12-19)

Orden del dueño: los providers que ya tenía configurados como
custom pasan al catálogo oficialmente, con endpoint de cuota si
lo tienen, y se transicionan para que salgan oficialmente.
Inventario real: 5 keys custom (Numes.ai x2, XKiro x1, naga.ac
x2) y 51 modelos importados; Google y TokenHarbor ya eran
oficiales.

- **Registro**: `numes` (Numes.ai, `https://api.numes.ai/api/v1`)
  y `naga` (NagaAI, `https://api.naga.ac/v1`) entran en
  `Platforms`/`PlatformNames` junto a `xkiro`, que ya estaba en
  el registro del original pero su key seguía custom. Botón
  «Crear cuenta / Obtener clave» a la página oficial de keys
  (numes.ai/dashboard/keys, naga.ac/dashboard/api-keys,
  xkiro.com), favicon oficial embebido de los tres (Numes SVG de
  assets.numes.ai; Naga y XKiro ICO de su dominio), export/import
  con prefijos `NUMES_`/`NAGA_` (XKiro ya tenía `XKIRO_`), y
  rutas no-`:free` de los tres cuentan como probablemente de
  pago en el orden auto (XKiro también marca `-free`).
- **Semilla idempotente** (`ProviderSeedModels`): los free que ya
  tenía importados con su contexto real: Numes
  `deepseek/deepseek-v4.1-flash:free`; XKiro Qwen3.8/3.7 Max
  `:free` y DeepSeek V4.1 Flash `-free`; Naga GLM 5.3, Gemma 4
  31B y Nemotron 3 Ultra `:free` con rpm 10 / rpd 100, el límite
  compartido de cuenta que documenta Naga para sus free.
- **Transición al arrancar** (`EnsureOfficialProviders`, antes
  de sembrar): keys custom cuyo base_url es exactamente el
  endpoint oficial pasan a la plataforma (base_url y group_label
  a NULL, key cifrada intacta); sus modelos pasan a la
  plataforma sin `key_id` ni `endpoint_scope`, conservando id,
  orden fallback/perfil y favoritos; si ya existía la fila
  oficial sembrada del mismo modelo se fusiona (orden,
  favoritos e historial apuntan a la superviviente). Historial,
  contadores y uso de esas keys cambian de plataforma; los
  cooldowns custom se descartan. Sin tablas ni columnas nuevas:
  igualdad de BD intacta. Idempotente y con respaldo previo en
  scratch antes de tocar la real.
- **Cuota por API, verificada en docs oficiales**:
  - XKiro sí: `GET /v1/usage` con la misma key, gratis y sin
    consumir rate limit. Card por key en Panel con tokens free
    hoy/mes y reset 00:00 UTC; el router salta la key en
    modelos free si `remaining` es 0.
  - Numes sí: `GET /api/v1/key` con key de inferencia (límite,
    restante, reset y gasto día/semana/mes). Card por key; el
    router salta key deshabilitada y rutas de pago con límite
    agotado (`:free` sigue). El saldo de cuenta (`/credits`)
    exige key de gestión y no se usa.
  - Naga no con la key guardada: saldo/actividad
    (`/v1/account/balance`, `/v1/account/activity`) exigen
    provisioning key. Card de estimación local como Google:
    uso free vía GoLLM-API hoy (UTC) contra 100/día y 10/min
    compartidos, etiquetada como estimación.
  Lecturas cacheadas 60 s por key como TokenHarbor; error de
  lectura = desconocido, nunca bloquea.
- **Verificación**: tests de transición/fusión/favoritos,
  clientes de cuota con mock, estimación Naga y registro;
  `go vet ./...` limpio y `go test ./...` verde. Sobre copia de
  la BD real: 5 keys transicionadas, modelos 226 antes y
  después, fallback/perfil 226, requests 30, custom 0; Panel con
  cards XKiro/Numes con datos reales (sin gastar cuota de chat)
  y Naga estimada, Claves API y drill-down de los tres 200,
  playground lista los tres, iconos 200. Servidor real dejado
  corriendo en 127.0.0.1:8099.

## 49. Panel desaturado experimental (2026-12-19)

Orden del dueño: arriba lo esencial y compacto; la cuota
agrupada por provider, no por key; clave unificada y endpoints
plegados en «Conectarte»; mejores modelos en lista corta;
alertas solo si algo falla. Commit separado y revertible para
su veredicto visual, sin tocar routing ni datos.

- **Fila esencial compacta**: modelos habilitados de total,
  claves habilitadas de total, peticiones hoy y tokens hoy en
  una fila de cuatro stats pequeños. La clave unificada ya no
  ocupa un stat ni botones sueltos arriba.
- **Cuota por provider**: una card por provider (TokenHarbor,
  XKiro, Numes.ai, NagaAI, Google AI Studio) con resumen en la
  cabecera («revisar» si algo falla; si no, el % más alto o el
  valor común, p. ej. «sin límite») y las keys en líneas
  pequeñas con etiqueta, un dato corto (reinicio, quedan, gasto
  de hoy), valor y barra fina. El detalle largo de cada key
  solo se pinta si hay problema; sin keys no hay card. Mismos
  lectores reales de cuota de §48, con su cache de 60 s; Google
  y Naga siguen etiquetados como estimación local.
- **«Conectarte» plegado**: `details` accesible (summary con
  icono y chevron, foco visible) con la clave unificada
  enmascarada, revelar/copiar y regenerar con el modal
  existente y los dos endpoints con copiar. Cerrado por
  defecto; con `#clave-revelar`/`#clave-regenerar` se despliega
  y abre el modal como antes.
- **Mejores modelos**: lista corta de 5 (nombre, plataforma,
  estrellas y nota, peticiones y latencia media en una línea),
  sin tabla ancha.
- **Alertas solo con fallos**: key habilitada en estado
  `invalid`/`error` o que no descifra, cuota agotada, al 90 % o
  más, deshabilitada o ilegible, y saturación reciente (6 h)
  sin éxito posterior o vista por el sondeo de salud, sin
  duplicar provider y sin marcar la key como rota (§47). Si
  todo va bien, no hay zona de avisos. Máximo 8 alertas
  visibles y resto resumido.
- **Verificación**: `gofmt`, `go vet ./...` limpio y
  `go test ./...` verde completo, con tests nuevos de agrupado
  por provider, detalle solo con problema y alertas solo con
  fallos (`handlers/panel/dashboard_test.go`). BD real en 8099
  con binario nuevo: login demo 302, `/panel` 200 con
  `no-store`, conteos idénticos antes y después (modelos
  208/226, claves 11/11, peticiones hoy 30, tokens hoy
  190048), 5 cards de provider con 8 líneas de key y 6 barras
  (las 2 de Numes sin límite no llevan barra), una única
  alerta real (una key de TokenHarbor al 98 %) con su detalle
  solo en esa línea, mejores modelos 5 en lista y cero tablas,
  «Conectarte» cerrado con clave y endpoints dentro, cero
  estilos inline, cero placeholders de icono sin reemplazar y
  los 3 scripts inline parsean con `node --check`. Sin
  navegador headless: no hay capturas; queda el veredicto
  visual del dueño con el servidor real corriendo en
  127.0.0.1:8099. Sin gastar cuota real de chat.

## 50. Botón sidebar en el logo (2026-12-19)

- Orden del dueño tras aprobar el Panel desaturado (§49): el
  botón mostrar/ocultar sidebar va en el logo; al pasar el
  mouse sobre el logo se convierte en el botón.
- **Shell común** (`internal/shell`): el logo es un
  `button.g-logo-toggle` (32 px) con la identidad y un icono
  Lucide `panel-left` superpuesto que aparece al hover y al
  foco de teclado mientras el logo se atenúa; clic colapsa a
  iconos (68 px) o expande, en expandido y compactado, con
  tooltip y `aria-expanded` sincronizados («Mostrar/Ocultar
  menú») y estado persistente en `localStorage`
  (`gollm-sidebar`) como §46.
- **Playground**: mismo sistema con `#logoBtn`/`.logo-toggle`
  sobre su sidebar propio, compartiendo `toggleSide()` y la
  misma clave de persistencia.
- El botón de cabecera (`.g-menu` / `#sideBtn`) queda solo
  para móvil, donde el sidebar es drawer fuera de pantalla y
  el logo no es alcanzable; en escritorio ya no hay toggle
  duplicado. Drawer y backdrop móviles intactos.

## 51. Iconos invisibles: favorito y subir/bajar (2026-12-19)

- Reporte del dueño: en /modelos el botón de marcar favorito era invisible, y subir/bajar en Modelos de perfil también.
- Causa exacta: esos botones nacen como placeholder data-lucide star / arrow-up / arrow-down, que icons.Inline sustituye por el SVG embebido solo si el nombre existe en el mapa de internal/icons. Esos tres nombres no estaban: el placeholder quedaba sin reemplazar y el botón solo-icono salía vacío. No era CSS ni opacidad. Afectaba a /modelos (favorito), Orden auto y Modelos de perfil (subir/bajar).
- Corrección: iconos star, arrow-up, arrow-down (y file-text/file-type de playground) añadidos al mapa Lucide embebido; favorito activo con estrella rellena amarilla y fondo.
- Auditoría permanente TestTodosLosIconosUsadosExisten: escanea handlers y shell, extrae todo nombre data-lucide y de heading, y exige SVG con cuerpo. Ningún otro nombre usado faltaba.


## §52 Desactivar provider, auto por provider y buscador del selector

- Interruptor por provider en Claves API (tarjeta y drill-down): lista guardada en settings `gollm_disabled_providers` (plataforma o `custom:<nombre visible>`), sin tablas nuevas. Desactivado no entra en `auto` general ni perfiles; su `auto:<provider>` responde 503 `provider_disabled`; el modelo exacto sigue si se pide por nombre.
- `auto:<provider>` es un modelo virtual en la lista de modelos (`GET /v1/models`) y en el selector del playground, no un endpoint aparte: enruta solo dentro de ese provider, mejor primero (orden auto + favoritos), failover entre sus keys/modelos, respeta desactivado/saturación/cuota. Custom usa su nombre visible (`auto:api.numes.ai`). Si un perfil se llama igual que un provider oficial, gana el provider.
- Buscador en el selector de modelo del playground: escribir filtra modelos y providers en vivo, la opción elegida queda visible.
- Corrección (mismo día, amend de esta ronda): el buscador reventaba al cargar con `g.options is not iterable` porque un `<optgroup>` no tiene propiedad `.options` (eso es del `<select>`); `filtrarModelos` itera ahora los `<option>` hijos del grupo. Test de regresión `TestFiltrarModelosOptgroupSinOptions`.
- Corrección de diseño (mismo día, amend): el buscador no va al lado del select en la barra; el selector es un dropdown propio y el buscador vive dentro del panel al abrirlo, con grupos por provider, auto/auto:<provider> primero y favicons. El <select> oculto queda solo como estado. Elegir cierra y devuelve el foco al composer; Escape/clic fuera cierra.
- Foco del composer (mismo día, amend): tras adjuntar archivo (seleccionar, arrastrar o pegar) el foco vuelve al chat sin clic directo, y escribir sin foco en otro campo va al composer como ChatGPT, sin robar foco del buscador de modelo, Ajustes ni edición de mensaje.

## 53. Playground: ojo de visión y contexto máximo en el selector

- Pedido del dueño: marcar con icono de ojo los modelos con visión y mostrar el contexto máximo que soportan.
- /playground/models expone contextWindow desde models.context_window (0/NULL = desconocido, no se inventa); vision ya viajaba.
- Dropdown: ojo Lucide (eye, embebido en ICON_SVG e internal/icons) en lima si supports_vision y chip de contexto legible (128k, 1M) a la derecha; tooltip «Visión · Contexto máximo N tokens». La etiqueta ya no dice «· visión» en texto. El buscador también filtra por «vision»/«ojo» y por el contexto formateado.
- Test TestDropdownModeloOjoYContexto.

## 54. Catálogo vigente y descarte automático sin acceso

- Reporte del dueño: `The 'google/gemini-3.8-flash-lite-tts:free' model was not found` (Naga) y el modelo de visión de Groq «does not exist or you do not have access to it». El catálogo usable no estaba actualizado.
- Auditoría 2026-12-19 con solo `GET /models` de cada provider configurado (google, groq, naga, numes, tokenharbor, xkiro; todas las keys guardadas, sin gastar cuota de chat): Groq hoy lista 11 modelos y compound/compound-mini/llama-3.1-8b-instant/llama-3.3-70b-versatile/llama-4-scout/qwen3-32b ya no aparecen en ninguna key; gpt-oss-safeguard-20b es clasificador, no chat. El visión vigente de Groq es `qwen/qwen3.8-27b` (text+image, 131072) y `allam-2-7b` es chat nuevo (4096). Naga tenía importados como chat sus free no-chat: TTS gemini-*-tts y fish-audio, embeddings, rerank y particle-1 (out_of_stock). XKiro marca discontinued `deepseek-v4.1-flash-free`, `glm-5.3-flash-free` y `minimax-m3.1-flash-free`. Google/Numes/TokenHarbor: todo lo habilitado aparece (Google con prefijo `models/`, ahora normalizado al revisar/importar).
- Corrección: `EnsureCatalogoVigente` (arranque y tras sync de catálogo) deshabilita esos 18 muertos/no-chat sin borrar filas y siembra los Groq vigentes; la semilla XKiro ya no trae el deepseek discontinued; `ranking-modelos.txt` sin compound/scout/safeguard/TTS/embed/rerank/particle/glm-5.3-flash. TTS queda fuera de chat/auto/picker por el momento.
- Descarte automático: un 404 «modelo no encontrado» o 403 «sin acceso a este modelo» en un intento de chat deshabilita el modelo al momento (fila + fallback) y lo marca en settings `gollm_modelos_sin_acceso` con motivo y fecha. No descarta por saturación, key inválida ni «no endpoints found that support image input».
- «Revisar modelos» clasifica con los metadatos reales del provider (kinds, modalidad, acceso, disponibilidad, modalidades de salida) más patrón de nombre: los no-chat salen marcados, sin preseleccionar y no importables. Propone «Limpieza propuesta»: deshabilitar habilitados ausentes/no usables y reactivar marcados sin acceso que vuelven a aparecer usables; el botón «Aplicar limpieza» (`POST /claves-api/keys/{id}/modelos/limpiar`) lo aplica sin borrar filas. Importar un marcado también lo reactiva y quita la marca.
- Tests: `TestEnsureCatalogoVigente`, `TestIsModelNoAccess`, `TestModeloNoChat`, `TestUsableChatMetadata`.

## 55. Errores distinguidos, routing con visión y providers vigentes

- **Clasificador** (`internal/llmapi/clasificacion.go`): cada error de
  intento se clasifica y el cliente recibe `error.clase` en español
  (y `error.code` igual, salvo los históricos `provider_saturated` y
  `quota_exceeded`), con su HTTP y su acción: `modelo_no_encontrado`
  (404, descartar modelo de auto/picker + failover),
  `sin_acceso_modelo` (403 «do not have access», descartar +
  failover), `sin_vision_con_imagen` (400, failover a un modelo con
  visión, sin descartar: el modelo sirve para texto), `saturado`
  (503, reintentar misma key + failover, cooldown corto §47),
  `key_invalida` (401, bench de la key 1 h + failover),
  `cuota_agotada` (429, bench largo 12 h/Retry-After + failover; un
  429 de cuota diaria ya no se confunde con saturación de relay),
  `peticion_invalida` (400, aviso sin reintento) y `proveedor_error`
  (502, failover). Si todos los intentos fallan por la misma clase,
  esa es la respuesta, no un 502 genérico. El intento queda en
  `requests` con prefijo `[clase] ` (saturado conserva su prefijo
  histórico), así Uso/panel y el playground lo distinguen de un
  vistazo; Messages conserva la clase en su envelope.
- **Visión**: con imagen, `auto`, `auto:<provider>` y perfiles solo
  prueban modelos con `supports_vision` y key utilizable; sin
  ninguno, 400 `sin_vision_con_imagen` sin gastar cuota (antes la
  visión era preferencia y la imagen caía en un modelo sin visión).
  Modelo exacto sin visión con imagen: mismo error claro antes de
  llamar al provider; si el mismo `model_id` vive en varios
  providers y alguno tiene visión, solo se prueban esos. Si el
  upstream rechaza la imagen pese a la marca, failover al siguiente
  con visión sin descartar el modelo.
- **Providers configurados** (auditoría 2026-12-19, solo
  `GET /models` con las 13 keys guardadas, sin cuota de chat:
  google 75, groq 11, naga 805, numes 321, tokenharbor 101,
  xkiro 148 modelos listados): todo lo habilitado sigue presente
  salvo Naga `meta/muse-ember-1.1:free` y
  `nvidia/nemotron-3-ultra-550b-a55b:free`, ahora `out_of_stock` y
  deshabilitados sin borrar (ember sigue disponible en XKiro).
  Groq: chat vigente gpt-oss-120b/20b, qwen/qwen3.8-27b (visión,
  text+image, 131072) y allam-2-7b; límites del plan Free
  (10 rpm/100 rpd/8000 tpm/200000 tpd) y etiqueta «Groq free» en el
  nombre visible. XKiro: 17 modelos con acceso real y precio 0 sin
  sufijo `:free` (cohere command-a*/north/aya y sensenova) sembrados
  con etiqueta «XKiro free», contexto de su /models y sin tratarlos
  como ruta de pago en auto. TokenHarbor: contexto real de
  mimo-v2.5:free (1048576) y deepseek-v4-flash:free (1000000).
  Numes: solo un free, ya importado.
- **Visión del catálogo**: gemma-4, nemotron omni/super-vl, qwen
  vl/omni, muse-ember, glm-4.xv y demás familias con visión traían
  `supports_vision=0` en casi todo el catálogo; se corrige por
  familia en el arranque y en las semillas. «Revisar modelos» lee
  ahora visión de `input_modalities`/`architecture`/`modality` y
  free del precio 0 (todas las formas: prompt/completion,
  input/output, `*_usd_per_1m`, meters de Naga), y reimportar
  actualiza visión/contexto/límites de la fila existente.
- Sin key no hay acceso que verificar en el resto de providers del
  catálogo: quedan con la corrección de visión por familia y el
  descarte automático §54 cuando una key los pruebe; el sync de
  catálogo firmado sigue siendo manual en Datos.

## 56. Handoff, compresión y contexto anunciado coherente (2026-12-19)

- **«Context compacted» otra vez (auto y auto:naga, a los pocos
  mensajes)**: causa raíz en el anuncio, no en el historial. Con la BD
  real (solo lectura): `auto` y **todos** los `auto:<provider>`
  anunciaban 209715 —la mediana de todo el catálogo disponible y, para
  provider, ni siquiera su propio pool— aunque la cabeza de la cadena
  sirve modelos de 1M; `auto:Default` anunciaba ~204800 contando
  modelos del perfil sin key; el formato Anthropic no anunciaba
  ventana alguna ni `auto:<provider>`; `GET /v1/models/{id}` resolvía
  `auto:<provider>` como perfil; Codex/Gemini/Ollama inventaban 128000
  para desconocidos. No había ninguna petición registrada con
  `requested_model='auto:naga'`, así que esa sesión no consta contra
  esta BD. Arreglo (`context_max.go`): cada entrada anuncia la ventana
  **servible de su cadena** —ventana/1,25 que sostienen varios modelos
  servibles con herramientas (tercera mayor con pool ≥5, mediana
  superior en pools chicos; un único 4M no infla, la cola pequeña no
  hunde, el TPM no recorta porque es ritmo y no contexto: Groq free
  tiene TPM 8000 sobre modelos de 131072)— y `max_context_window` el
  máximo de la misma cadena. `auto:<provider>` usa solo su provider,
  `auto:<perfil>` solo sus filas servibles (sin servibles no anuncia
  ventana prestada y va `available:false`), un modelo exacto su grupo
  entre providers. OpenAI, Anthropic (`max_input_tokens` incluido),
  Codex, Gemini, Ollama y retrieve anuncian lo mismo. Valores con la
  BD real, antes → después: `auto` 209715 → **838860** (max 3355443),
  `auto:google` → **838860**, `auto:groq` → **104857** (antes
  anunciaba el doble de lo servible), `auto:naga` → **209715** (max
  838860; honesto con los datos: sus filas de 1M no tienen
  herramientas y la única ventana conocida con herramientas es
  262144/1,25), `auto:numes`/`auto:tokenharbor`/`auto:xkiro` →
  **838860**, `auto:Default` → **838860**. Además el usage Anthropic
  ya no doble-cuenta caché: `input_tokens` excluye
  `cache_read_input_tokens` (OpenAI incluye el caché en
  `prompt_tokens`; un harness que suma ambos compactaba antes), en
  stream y no-stream. Test de coherencia con catálogo tipo BD real
  (cabeza 1M, cola pequeña, outlier 4M, perfil sin key, exacto
  multiproveedor, TPM diminuto) exige los valores por cadena y el
  acuerdo entre superficies.
- **Context handoff** (`internal/llmapi/handoff.go`, como el original
  c40b958, opt-in y apagado por defecto): Ajustes
  `gollm_context_handoff=on_model_switch` o
  `FREELLMAPI_CONTEXT_HANDOFF=on_model_switch`. Solo chat `auto`
  (incluye `auto:<provider>`/perfil y playground; modelo exacto,
  Messages y Responses no). Sesión acotada por credencial
  (`unified:`/`profile:<id>:`), identidad desde el primer turno antes
  de comprimir, últimos 12 mensajes user/assistant a 500 caracteres,
  TTL 3 h, tope 500 sesiones; al cambiar el modelo servido inyecta una
  vez el system `FreeLLMAPI context handoff:` tras los system
  iniciales, con resumen ≤6000 caracteres; el historial completo sigue
  viajando. Conversación nueva sin turno assistant limpia el modelo
  previo (session id reusado no dispara handoff espurio). La estimación
  de routing/cuota suma el pad del original (1600 tokens) solo cuando
  el handoff puede disparar.
- **Reasoning replay** (siempre, como el original): último
  `reasoning_content` por sesión (30 min, con su modelo), restaurado
  solo si sirve el mismo platform+modelo y el cliente lo quitó;
  `opencode` rellena turnos assistant viejos con `""`; stream captura
  los deltas sin alterar bytes; un 400 «reasoning_content unsupported /
  unrecognized key» reintenta una vez sin el campo.
- **Compresión determinista** (`internal/llmapi/compression.go`, los 8
  motores del original, **off por defecto**): `lossless`
  (dedup/lite/jsoncompact reversible), `standard` (+read-lifecycle,
  toolfilter con filtros builtin y custom de `~/.freellmapi/filters`),
  `aggressive` (+relevance/aging/hard-budget). Config en Ajustes
  `compression`: palabra de modo o el JSON del original
  (`mode`/`engines`/`autoTriggerEstTokens`/`targetTokens`/
  `trustProjectFilters`/`prefixFreeze`), env `FREELLMAPI_COMPRESSION`
  si no hay setting válido; JSON roto cae a off, nunca a aggressive.
  `autoTriggerEstTokens` sube a aggressive con target 90 %;
  `x-freellm-compress` del cliente solo baja el modo. Puerta de
  fidelidad por etapa (protegidos ≥95 %, números verbatim, claves JSON
  ≥90 %, diffs y líneas error/constraint enteras, sobres de
  herramienta intactos; inflación rechazada) o la etapa se descarta
  entera. Prefix freeze de system estable y prefijo `cache_control`
  congelado para motores lossy. Superficies: chat, Messages,
  Responses y `count_tokens` (cuenta lo comprimido); respuesta con
  `X-FreeLLM-Compress: <modo>; saved~=<n>` también en off, y off deja
  el cuerpo byte a byte. Calidad por modo documentada en Ajustes y
  README: lossless no pierde nada; standard conserva errores y
  protegidos pero resume salidas de herramientas y lecturas
  superadas; aggressive cambia lo que el modelo ve de turnos viejos,
  para sesiones cerca del techo.
- **Fuera de localhost**: un arranque del binario fuera de la carpeta
  del proyecto no cargaba `.env` (entorno no local, `APP_URL` por
  defecto localhost): TrustHosts devolvía 400 a 127.0.0.1 y a la IP
  LAN en toda ruta salvo `/up`, y localhost daba 500. Se dejó
  `storage/start-server.bat` con `cd` al proyecto y
  `serve --host 0.0.0.0 --port 8099`, y `.env` con
  `APP_URL=http://192.168.10.193:8099` (archivos locales ignorados por
  git). Riesgo: queda expuesto en la LAN con `APP_ENV=local` y
  `APP_DEBUG=true`; cambiar la contraseña de demostración antes de
  exponerlo más allá de la red de casa.
- **Verificación** (mocks, sin cuota real): tests nuevos
  `handoff_compression_test.go` —handoff inyecta una vez al cambiar de
  modelo y no en mismo modelo/off/exacto/sesión reusada, scopes y TTL;
  replay mismo modelo, no otro, opencode, retry sin reasoning, captura
  stream; compresión off intacta, lossless ahorra y roundtrip JSON,
  standard supersede/filtra conservando el error, aggressive +
  autoTrigger, directiva y formas de config, puerta de fidelidad,
  header en chat/Messages/Responses/count_tokens; coherencia de
  contexto y usage Anthropic sin doble conteo—. `go vet ./...` limpio
  y `go test ./...` verde completo (incluye el test permanente de JS
  inline con `node --check`). Binario estático nuevo desplegado en
  `storage/gollm-api.exe`, servidor real corriendo en 0.0.0.0:8099:
  `/up`, `/livez`, `/readyz` y `/login` 200 en 127.0.0.1, localhost y
  192.168.10.193; `/panel` y `/ajustes` redirigen a login sin sesión
  (la vista autenticada de Ajustes no se revisó en vivo: sin sesión
  del dueño a mano); conteos de la BD real intactos (models 245,
  api_keys 13, profiles 1, requests 41, settings 14, users 1).


## 57. Provider CommandCode (gopencode) (2026-12-19, ThinkPad)

Pedido: conectar CommandCode como provider oficial de texto, con
login de Studio desde Claves API y chat por el endpoint que usa el
CLI, sin tocar el Nivel B (sin tablas nuevas; el estado del intento
de login vive en `settings`).

### Conexión

- Plataforma oficial `commandcode` en el registro, Claves API
  (favicon oficial embebido, botón de crear cuenta a Studio),
  selector del playground, `auto`, modelo exacto y
  `auto:commandcode`. Una clave custom previa con base
  `https://api.commandcode.ai/provider/v1` transiciona a la
  plataforma oficial al arrancar, como Numes/XKiro/Naga (§48).
- Botón «Conectar CommandCode» en la tarjeta y en el drill-down.
  Crea un intento con `state` aleatorio (16 bytes hex, como
  gopencode) guardado server-side en `settings`
  (`gollm_commandcode_login`, TTL 10 minutos).
- Corrección tras la primera prueba real del dueño: Studio
  rechazó el callback del propio panel
  (`/claves-api/commandcode/callback` en LAN) con «Invalid
  Request: The callback URL is invalid or missing». Studio solo
  acepta la forma del CLI: Conectar levanta un listener efímero
  de un solo uso en 127.0.0.1, primer puerto libre en 5959-5968
  (si no, cualquiera libre), sirviendo `/callback` antes de
  mostrar la URL, y abre
  `https://commandcode.ai/studio/auth/cli?callback=<urlencoded
  http://localhost:<puerto>/callback>&state=<state>`, idéntico a
  `login.go` de gopencode / `cmdc login`. Studio POSTa
  `{apiKey,state,userId,userName,keyName}` en JSON o form (los 5
  campos son requeridos; state incorrecto o campo ausente da 400 y
  no cancela el intento). El preflight OPTIONS responde 204 con
  la allowlist de orígenes de Studio y
  `Access-Control-Allow-Private-Network: true`; GET da 405. Al
  guardar, el listener se cierra. La página sondea el estado y
  recarga al completarse; reconectar con una clave ya guardada no
  recarga por la clave vieja (firma inicial de claves + fin del
  intento). Ya no existe ruta callback en el servidor principal.
- Si el navegador está en otra máquina que GoLLM-API
  (servidor/VPS o panel por LAN desde otra PC), ese `localhost`
  es la máquina del navegador y el POST no llega: Studio muestra
  la clave para copiar y la caja de conexión pide pegarla (o la
  URL devuelta si trae `apiKey`/`state`, con state coincidente).
  La clave suelta se acepta solo con sesión, CSRF e intento
  vigente; al pegarla también se cierra el listener.
- Antes de guardar se verifica la clave con
  `GET /alpha/whoami`; si CommandCode la rechaza no se guarda nada.
  La clave `user_...` es permanente (sin refresh token) y queda
  cifrada como `api_key` normal, deduplicada por valor.
  «Desconectar» borra las claves guardadas y el intento pendiente;
  el estado no expone la clave. El alta manual también exige el
  prefijo `user_`.
- Export/import: extensión gollm `COMMANDCODE_KEY`, con prefijos
  `COMMANDCODE_` y `COMMAND_CODE_` al importar. El catálogo firmado
  del original no gestiona esta plataforma.

### Chat alpha

- La Provider API (`/provider/v1/chat/completions`) responde 403
  `upgrade_required` en el plan Go, así que el chat va a
  `POST https://api.commandcode.ai/alpha/generate` con el envelope
  del CLI (`config`, `memory`, `taste`, `skills`,
  `permissionMode: standard`, `params`) y sus cabeceras
  (`User-Agent: cli`, `x-cli-environment`, versión del CLI,
  `x-project-slug: gollm-api`, `x-session-id` aleatorio). La base
  registrada sigue siendo `/provider/v1` para que «Revisar modelos»
  use `GET /provider/v1/models` con la clave.
- Traducción OpenAI a mensajes ModelMessage: system aparte en
  `params.system`; partes `text`/`image`/`tool-call`/`tool-result`
  (resultados consecutivos fusionados, input de tool-call como
  objeto); tools como `{name,description,input_schema}`;
  `max_tokens`, `temperature` y `reasoning_effort` a `params`.
- La respuesta NDJSON (`text-delta`, `reasoning-delta`,
  `tool-input-start/delta/end`, `tool-call`, `finish-step`,
  `finish`, `error`, con usage) se convierte a JSON OpenAI en
  no-stream y a SSE OpenAI en stream, con `reasoning_content`,
  tool calls deduplicadas, `finish_reason` y usage. Un stream sin
  evento terminal es error, no éxito parcial.
- Siembra idempotente de 12 modelos: los 4 free del plan Go
  (`reflection/beam-contributor:free`,
  `recursive/flint-v1.1:free`, `stealth/glyph-cluster:free`,
  `stealth/crux-alpha:free` con visión) y 8 principales con acceso
  por créditos (DeepSeek V4.1 Flash/V4 Pro, GLM-5.3, Qwen3.8-Max,
  Kimi-K3, MiniMax-M3, MiMo-V2.6-Flash, Qwen3.8-27B). El resto del
  catálogo entra con «Revisar modelos». Sin sufijo `:free` la ruta
  se trata como de pago/créditos en el orden de `auto`. Política de
  tokens: default 32000, cap 131072, con caps mayores para Flint y
  Glyph según su salida.
- Salud de clave por `whoami`, no por `/models`.

### Cuota y errores

- Card de cuota en el Panel por clave, desde
  `/alpha/whoami?limits=1`, `/alpha/billing/credits`,
  `/alpha/billing/subscriptions` y `/alpha/usage/summary` (cache
  60 s): créditos restantes, plan, cuenta, gasto y peticiones del
  periodo, ventanas de 5 h/semanal si están limitadas y fin de
  periodo. Un error de lectura muestra «sin datos» y no bloquea el
  routing.
- Nueva clase de error `modelo_fuera_de_plan` (403) para
  `MODEL_NOT_IN_PLAN`/`upgrade_required`: failover a otro
  modelo/provider sin benchear la clave y sin descartar el modelo,
  porque otra clave u otro plan sí puede servirlo. El resto de
  errores alpha se clasifica como en §55 (cuota, clave inválida,
  saturación, modelo no encontrado, error del proveedor).

### Riesgos

- El endpoint alpha no está documentado: puede cambiar o cerrarse
  sin aviso y romper el chat de este provider hasta adaptar el
  cliente. La versión del CLI enviada se fija en el código.
- Los modelos free/contributor pueden retener prompts para
  entrenamiento según las condiciones de CommandCode; la caja de
  conexión lo advierte antes de conectar. No mandar código privado
  por esos modelos sin asumirlo.
- `GOLLM_COMMANDCODE_API_BASE` permite apuntar la base alpha a un
  mock para verificación/diagnóstico; en producción no se define.

### Verificación

- Tests nuevos `internal/llmapi/commandcode_test.go` (envelope,
  NDJSON a JSON/SSE con tools y reasoning, chat stream y no-stream
  contra mock alpha, 403 de plan sin bench ni descarte, whoami y
  probe, cuota) y `handlers/claves/commandcode_test.go` (host
  local/servidor, extracción de URL/JSON/clave pegada, payload
  JSON/form, validación `user_`, markup de la caja). `go vet ./...`
  limpio y `go test ./...` verde completo.
- En vivo con copia de la BD real y mock de whoami, sin
  credenciales reales: al arrancar la copia sembró los 12 modelos
  (245 a 257) sin tocar la BD real; `/up`, `/livez`, `/readyz` y
  `/login` 200, favicon `image/x-icon`, drill-down sin sesión 302 a
  login, OPTIONS del callback 204 con CORS/PNA, callback con state
  incorrecto 400 sin consumir el intento, callback sin un campo
  400, callback JSON correcto 200 con clave guardada cifrada y
  `healthy`, callback form con la misma clave 200 sin duplicar.
- Binario estático nuevo desplegado en `storage/gollm-api.exe` y
  servidor real corriendo en `0.0.0.0:8099` desde
  `storage/start-server.bat`: `/up`, `/livez`, `/readyz`, `/login`
  y favicon 200 en 127.0.0.1, localhost y la LAN actual
  192.168.1.164 (la IP cambió respecto a §56; 192.168.10.193 ya no
  responde), drill-down sin sesión 302 a login y OPTIONS del
  callback 204 en LAN. Conteos de la BD real tras el despliegue:
  models 257 (12 de CommandCode), api_keys 13, profiles 1,
  requests 51, settings 14, users 1, claves CommandCode 0. La vista
  autenticada no se revisó en vivo (sin sesión del dueño a mano) y
  no se hizo login real de Studio ni se gastó cuota: la forma real
  de `/provider/v1/models` y de la cuota con la clave del dueño
  quedan por confirmar al conectar.
- Corrección del callback verificada con mock, sin login real:
  test de URL idéntica a gopencode y de listener efímero (puerto
  en 5959-5968, preflight 204 CORS/PNA, state incorrecto y campos
  ausentes 400 sin cancelar, GET 405, ruta vieja 404); en vivo
  contra copia de la BD y mock de whoami: login demo, Conectar
  devolvió callback `http://localhost:5959/callback`, preflight
  204, callback con state malo 400, callback correcto 200 con
  clave guardada cifrada y `healthy`, listener cerrado tras
  guardar y estado conectado sin intento pendiente. La BD real no
  se tocó en la prueba.

## 58. Cuota real por provider: inventario, lectores y headers (2026-12-20)

Investigación de cuota consultable con la key de inferencia
guardada, sin credenciales extra, para todo el catálogo,
priorizando los providers en uso (tokenharbor, google, groq,
numes, naga, xkiro, commandcode). Pruebas en vivo solo con GET
gratuitos y keys guardadas sin imprimirlas; no se gastó cuota
de chat. Regla de la ronda: error de lectura = desconocido que
nunca bloquea; solo una lectura positiva de agotado salta la
key en el router. Caché 60 s por key, salvo la sonda genérica
(5 min, ver abajo). Cada card del Panel etiqueta su fuente:
cuota real, headers del provider, sonda o estimación local.

### Evidencia por provider

| Provider | Endpoint con la key guardada | Estado |
|---|---|---|
| TokenHarbor | `GET /api/cli/free-tier` | ya estaba; en vivo OK (una key al 100 % agotada, otra al 17 %) |
| XKiro | `GET /v1/usage` | ya estaba; en vivo OK y además trae `wallet` USD, ahora en la card |
| Numes | `GET /api/v1/key` | ya estaba; en vivo OK, sin límite, gasto 0 |
| CommandCode | `/alpha/billing/credits` etc. | corregido: whoami trae `org=null` en cuenta personal y credits/subscriptions/summary responden sin `orgId`; exigirlo dejaba la card en «sin datos». En vivo: $6.88 mensuales, ventana semanal $0.56/$6 |
| Google | no hay API pública ni headers (foro oficial 2026-12-01; `GET /models` en vivo sin headers) | estimación Pacífico + aprendizaje de 429 reales (`quotaId`/`retryDelay`) con skip hasta el reinicio |
| Groq | sin endpoint; headers `x-ratelimit-*` solo en respuestas de chat (docs; `GET /models` en vivo sin headers) | captura de headers + card; skip solo con observación fresca y remaining 0 |
| NagaAI | `/v1/account/balance` exige provisioning key; en vivo 401 `invalid_provisioning_key` con la key de inferencia | estimación local, sin cambios |
| OpenRouter | `GET /api/v1/key` con cualquier key (`/credits` exige management key) | lector nuevo; límite agotado bloquea rutas de pago, `:free` sigue |
| Ollama Cloud | `GET ollama.com/api/balance` documentado | lector nuevo, formas créditos y ventanas legacy |
| Pollinations | `GET gen.pollinations.ai/account/balance` | lector nuevo; sin scope/budget degrada a desconocido |
| HuggingFace | `GET /api/settings/billing/credits` | lector nuevo tolerante; 403 sin permiso de billing degrada |
| AI Horde | `GET aihorde.net/api/v2/find_user` con header `apikey` | lector nuevo; kudos es prioridad, nunca bloquea |
| OrcaRouter | `GET /v1/tools/balance` (`spendable_usd`, misma wallet) | lector nuevo |
| Zhipu | `GET /api/monitor/usage/quota/limit` (monitor del plugin oficial de coding plan) | lector nuevo; sin plan = no-aplica sin alerta |
| OpenCode | Zen sin balance con API key; `GET /zen/go/v1/usage` solo con suscripción Go | lector nuevo; 403 = no-aplica sin alerta |
| SiliconFlow | `GET /v1/user/info` en docs, con reportes de retirada 410 | lector nuevo que degrada solo ante 410 |
| Cerebras, Cohere, OpenAI, Reka | headers rate-limit en respuestas (familias `x-ratelimit-*-day/-minute`, `ratelimit-*` epoch, `x-ratelimit-requests-*`) | captura genérica de headers |
| Mistral, NVIDIA, Cloudflare, Kilo, Requesty, Routeway, LLM7, JamAI, ModelScope, OVH, Qianfan, Volcengine, LongCat, Sea Lion, Typhoon, XFYun | sin cuota usable con la key guardada (admin/management/provisioning key, OAuth, GraphQL con permiso extra o solo dashboard) | headers si aparecen; si no, estimación local etiquetada |
| Resto de gateways pequeños y custom | familia one-api/new-api: `/v1/dashboard/billing/subscription`+`/usage` y `/api/usage/token/` con la key | sonda genérica sobre el origen de la propia key, solo desde el Panel, caché 5 min porque new-api limita ese endpoint por IP; el router usa el resultado cacheado, nunca sondea en caliente |

### Implementación

- `internal/llmapi/quota_providers.go`: lectura normalizada
  (conocido/no-aplica/agotado, alcance all/paid/free, %, valor,
  detalle, fuente), lectores curados, sonda genérica, parseo de
  headers rate-limit de las familias documentadas y aprendizaje
  Google 429. Override de endpoints por plataforma en
  `Service.QuotaURLs` para mocks.
- Captura de headers en `attempt` (éxito y error) y aprendizaje
  Google en el 429, persistidos en `provider_quota_state` y
  `provider_quota_observations` del original, que existían
  vacías: sin tablas ni columnas nuevas, Nivel B intacto. La
  persistencia de headers va como mucho una vez por minuto y
  key/modelo; el aprendizaje Google sobrevive reinicios.
- Router: skip por cuota real en lectores curados, CommandCode
  sin créditos o con ventana agotada (una lectura cacheada de
  credits), Google confirmado agotado, headers frescos con
  remaining 0 y reset futuro, y sonda genérica ya cacheada.
  Headers viejos nunca bloquean.
- Panel: card por todo provider con keys habilitadas, no solo
  los seis fijos; Groq entra con headers/estimación, Google
  enseña los 429 confirmados sobre la estimación y XKiro el
  wallet cuando hay saldo. La nota de cada card dice la fuente.
- `fetchQuotaJSON` gana variantes con TTL y header de auth
  propio (AI Horde); `PlatformKeys` trae `group_label` para
  agrupar custom.

### Verificación

- Tests nuevos `internal/llmapi/quota_providers_test.go`: mocks
  de cada lector (agotado, alcance pago/free, no-aplica sin
  alerta, 410 degrada), headers Groq/Cerebras/Cohere, bloqueo
  solo con headers frescos, aprendizaje Google 429 con
  `retryDelay` y PerDay, sonda one-api/new-api/desconocida y
  CommandCode con la forma real `org=null`.
- En vivo sin gastar chat: probe de solo lectura con las 14
  keys guardadas (shapes y campos de cuota, sin imprimir keys).
- `gofmt -l .` sin archivos, `go vet ./...` limpio y
  `go test ./... -count=1` verde completo.
- Binario estático nuevo (46.319.616 bytes) desplegado en
  `storage/gollm-api.exe` y servidor real reiniciado desde la
  carpeta del proyecto, escuchando en `0.0.0.0:8099`: `/up` y
  `/login` 200 en 127.0.0.1 y en la LAN actual 192.168.10.193
  (`APP_URL` coincide). Conteos de la BD real intactos tras el
  despliegue: models 257, api_keys 14, profiles 1, requests 67,
  settings 14, users 1, rate_limit_usage 104,
  provider_quota_state/observations 0. La vista autenticada del
  Panel no se revisó en vivo (sin sesión del dueño a mano); las
  cards nuevas se verificaron con tests y con el probe de solo
  lectura. Sigue `APP_ENV=local`/`APP_DEBUG=true` y contraseña
  demo: cambiar antes de exponer fuera de la LAN.

## 59. Ollama Cloud ya no es free (2026-12-20)

El dueño avisó que Ollama ya no ofrece API free. Verificado en la
página oficial ollama.com/pricing (consultada 2026-12-20): el plan
$0 es «Pay as you go», pago por token de cada modelo cloud, sin
créditos incluidos; Pro/Max/Team incluyen créditos mensuales. Lo
gratis sigue siendo correr Ollama en hardware propio. Las docs
oficiales confirman que cloud requiere plan de pago o créditos
comprados, y que `GET ollama.com/api/balance` devuelve créditos
incluidos/comprados (o ventanas session/weekly de planes legacy).

Estado encontrado: sin key de Ollama en la BD real, pero sus 11
modelos del catálogo (8 habilitados) estaban en fallback en
posiciones altas (27, 41, 48, 49…) tratados como free-tier, con
`monthly_token_budget` ~5-30M de la época free.

Corrección, sin borrar modelos (sirven de pago):
- `LikelyPaidRoute` marca ollama siempre de pago: en `auto` va tras
  todas las rutas free, como los créditos de CommandCode. La nota
  de `ranking-modelos.txt` no cambia: es calidad, no precio.
- `EnsureCatalogoVigente` limpia el `monthly_token_budget` ~… de
  las filas ollama en cada arranque/tras sync, sin tocar enabled.
  Las migraciones Nivel B no se tocan.
- «Revisar modelos» nunca etiqueta ni preselecciona free en ollama,
  aunque un metadato lo diga.
- Claves API avisa en la ficha de Ollama que cloud es de pago, con
  enlace a precios; el botón de clave se mantiene.
- El lector de cuota `/api/balance` ya era el correcto para pago:
  saldo incluido+comprado, sin saldo = agotado en todas sus rutas,
  error de lectura = desconocido sin bloquear.

## 60. Salud y retiro de modelos: sondeo de cooldown y revisión programada (2026-12-20)

- Sondeo de cooldown: cada minuto, las keys con bench heurístico
  (`source='heuristic'`) que ya sirvieron la mitad del bench se
  sondean con la lectura gratuita de salud (`ProbeKey`, GET
  /models o equivalente); si la key responde sana se levantan sus
  cooldowns heurísticos antes de tiempo. Los bench de
  cuota/crédito nunca se sondean ni se levantan. Un sondeo
  fallido no extiende el bench, solo retrasa el siguiente con
  backoff exponencial; máximo 5 keys por pasada; los bench
  vencidos se limpian. Ajuste `gollm_cooldown_probe` (1 por
  defecto, 0 apaga).
- Retiro programado: el descarte sin acceso (§54) ahora también
  escribe la tombstone en `catalog_model_tombstones` y marca
  `disabled_by_retirement=1` en fallback y perfiles que él mismo
  apagó. Cada `gollm_retirement_review_hours` (24 por defecto, 0
  apaga) las marcas se revisan contra el /models gratuito del
  proveedor: si el modelo volvió a listarse se rehabilita fila,
  fallback y perfiles marcados, y se borra marca y tombstone; sin
  key utilizable o sin respuesta no se toca nada. Señal de retiro
  como el original: 410/end-of-life definitivo, probable exige
  corroboración de 2 peticiones en 1 h (`retirementSignal`).
- Verificación: tests con mock HTTP y SQLite en memoria (solo se
  levantan heurísticos, credit intacto; rehabilitación solo si el
  modelo vuelve a listarse; corroboración de señal), `go vet
  ./...` y `go test ./...` verdes. Sin cuota real: solo lecturas
  /models en mocks. Vista autenticada no comprobada sin sesión
  del dueño.

## 61. Descubrimiento programado de modelos (2026-12-20)

- Cada `gollm_discovery_hours` (24 por defecto, 0 apaga) se pide
  el /models gratuito de las plataformas elegibles con key
  utilizable (una key por plataforma; custom, una por endpoint) y
  se registran los modelos de chat nuevos con
  `source='discovered'`. Elegibles por defecto como el original:
  longcat y siliconflow, más custom (relays del dueño);
  `gollm_discovery_platforms` acepta CSV o `all`.
- Solo se auto-habilita (fallback + perfiles) lo claramente
  gratis: id `:free`/`-free` o precio cero declarado. El resto
  queda registrado deshabilitado para revisión en Modelos, nunca
  entra a auto gastando saldo; Ollama nunca se marca gratis.
  No-chat, tombstones y marcas sin acceso se respetan; lo ya
  registrado no se toca; nada se borra ni se deshabilita por
  ausencia. Resumen de la última pasada en settings
  `gollm_discovery_last`.
- Verificación: test con mock /models y SQLite en memoria (free
  habilitado con fallback, pago deshabilitado, TTS y tombstone
  fuera, segunda pasada idempotente), `go vet ./...` y
  `go test ./...` verdes. Sin cuota real. Vista autenticada no
  comprobada sin sesión del dueño.

## 62. Estrategias completas: custom, peak-hours, exploración, reserva atómica (2026-12-20)

- Custom weights: estrategia `custom` global y de perfil con
  vector en settings `routing_custom_weights` (JSON
  reliability/speed/intelligence normalizado a suma 1; sin JSON
  válido cae a balanced). Selector de Perfiles incluye custom.
- Peak-hours: ventana pico `gollm_peak_hours` (JSON
  enabled/start/end/timezone; por defecto 18-6 UTC como el
  original) desplaza el 60 % del peso de velocidad a fiabilidad
  en balanced/smartest; exentas fastest, reliable, custom y
  priority.
- Exploración: `gollm_explore_chance` (0.1 por defecto, 0 apaga)
  promueve con esa probabilidad un modelo con menos de 5 muestras
  al frente de la cadena puntuada; priority no se toca.
- Reserva atómica de key: `gollm_max_concurrent_per_key` (0 = sin
  tope, comportamiento histórico; también
  MAX_CONCURRENT_REQUESTS_PER_KEY). La comprobación del tope y la
  ocupación son una sola sección crítica; key al tope pasa a la
  siguiente key/modelo con nota `key_concurrency_limit`.
- Verificación: tests de pesos custom, ventana pico y exenciones,
  exploración determinista y reserva atómica con 20 goroutines
  (nunca más del tope dentro); `go vet ./...` y `go test ./...`
  verdes. Sin cuota real. Vista autenticada no comprobada sin
  sesión del dueño.

## 63. Adaptadores nativos no OpenAI-compat prioritarios (2026-12-20)

Inventario contra `server/src/providers` de la referencia. La
mayoría ya viajaba por el adaptador genérico o por su endpoint
compat oficial. Entraron los nativos de texto viables:

- Sail: Responses en background con polling
  (`metadata.completion_window=flex`, como el original), tools y
  reasoning traducidos, stream sintetizado desde la respuesta
  completa. Plataforma `sail` registrada.
- Puter: `drivers/call` nativo con los 99 modelos fijados del
  original (`puter_models.go`); sin tools; salud por
  `metering/usage`. Plataforma `puter` registrada.
- Google nativo opt-in (`gollm_google_native=1`):
  generateContent y streamGenerateContent con system, tools
  (functionDeclarations saneadas), imágenes data URL y usage
  real. Por defecto sigue el endpoint compat.
- Cohere: saneo de tools (`additionalProperties`/`$schema`
  fuera, recursivo), que es lo que el original hace sobre su
  endpoint compat.
- Nutrient y SilvR: OpenAI-compat del original que faltaban en
  el registro.

Aparcados con motivo: freeai (solo voz/embeddings,
`supportsChat=false` en el original), tanod
(embeddings/decisión), apify/hfspaces/roboflow/cloudinary
(media/especialistas), proveedores de voz (rime, speechflow,
speechify, sttai, freetts, varosity, voice-gateways) y de
búsqueda (ya en search.go). AI Horde, ACLIDE, JamAI y Moondream
ya viajan por su endpoint OpenAI-compat.

Verificación: tests con mocks HTTP (polling Sail, wire Puter y
modelo no fijado 400, generateContent y stream SSE Google,
saneo Cohere), `go vet ./...` y `go test ./...` verdes. Sin
cuota real: ningún provider real fue llamado. Vista autenticada
no comprobada sin sesión del dueño.

## 64. Egress proxy global, por key y por modelo (2026-12-20)

Tarjeta «Proxy de salida» en Ajustes con las tres superficies:
global, por key (selector de keys) y por modelo (selector de
modelos, modos heredar/directo/proxy). Precedencia modelo > key
> global; modelo `direct` ignora key y global; modelo `proxy`
sin URL usa el global, como el original. Sin proxy configurado
no se toca el transporte histórico.

Credenciales: por key en las columnas `proxy_*` del original,
por modelo en `model_egress`, global como JSON cifrado en
settings `gollm_proxy_global` (al guardar se borra el
`proxy_url` en claro heredado, que se sigue honrando si una BD
importada lo trae). También se honran `PROXY_URL`, `ALL_PROXY`,
`HTTPS_PROXY` y `HTTP_PROXY` sin global guardado. La UI solo
muestra `esquema://host`; los campos van en password y vacío
conserva. Un proxy configurado pero indescifrable o inválido no
cae a directo: el intento falla con error saneado.

Esquemas http, https, socks4, socks4a, socks5 y socks5h
(SOCKS5 con DNS en el proxy vía x/net/proxy; SOCKS4/4a con
dial propio). La selección viaja en el contexto del intento, así
chat, adaptadores nativos, CommandCode, salud, descubrimiento y
lectura de modelos salen por la misma ruta; el resto de
superficies usa el global. Transportes cacheados por hash de la
URL, sin credenciales en claves de caché ni logs.

Verificación: tests de validación/máscara/saneo, precedencia
modelo>key>global, directo, sin-proxy intacto, proxy inválido
sin fallback y proxy HTTP mock con Proxy-Authorization y URL
absoluta. `go vet ./...` y `go test ./...` verdes. Sin cuota
real. Vista autenticada no comprobada sin sesión del dueño.

## 65. Panel logs/analytics y CLI setup/doctor (2026-12-20)

Uso suma analytics ampliados sobre `requests`: latencia p50/p99,
TTFB medio/p95, tokens entrada/salida, desglose por key, por
tipo de petición y errores por clase §55. Debajo, logs del
servidor sobre la tabla `server_logs` del original con filtros
por nivel, proveedor, modelo, evento y texto, paginación
acotada de 50 en 50.

`server_logs` ahora se escribe: errores de intento desde
`RecordAttempt` y eventos de descubrimiento, sondeo de cooldown
y rehabilitación de retirados. Mensajes saneados (Bearer,
sk-/user_/thk_ y credenciales en URL redactados, tope 1000
caracteres) y best effort si la tabla falta en una BD parcial.

CLI: nuevo `gollm:doctor` de solo lectura en español — BD,
migraciones, tablas clave, conteos keys/modelos/usuarios, key
unificada y cifrado por presencia (nunca valores), cooldowns,
tombstones, logs, proxy enmascarado, duplicados en
ranking-modelos.txt y avisos APP_DEBUG/APP_ENV; sale con error
si hay problemas. `gollm:setup` queda idempotente como estaba,
con salida en español y siguientes pasos.

Verificación: test SQLite de logs filtrados/paginados y
analytics extra (por key, clase, percentiles, tokens);
`go vet ./...` y `go test ./...` verdes. Sin cuota real. Vista
autenticada no comprobada sin sesión del dueño.

## 66. Protocolo: MCP streamable HTTP, fusion con juez configurable y circuit breaker (2026-12-20)

MCP: `/mcp` pasa a streamable HTTP completo — POST JSON-RPC
2.0 con sesión `Mcp-Session-Id` (initialize la crea, TTL 30
min), negociación de versión (2025-06-18, 2025-03-26,
2024-11-05), batch JSON-RPC, notificaciones con 202 sin cuerpo,
errores -32700/-32600/-32601/-32602 correctos, tools con
inputSchema reales (required prompt/query) y `resources/list`/
`prompts/list` vacíos. GET abre SSE de cortesía con sesión
válida (405 sin sesión, como permite la spec) y DELETE cierra
la sesión. Auth unificada y gate `enable_mcp` como antes.

Fusion con juez: tamaño de panel, modelo juez, temperatura y
timeout total configurables en Ajustes (`gollm_fusion_*`);
`fusion:<modelo>` fija el juez por petición. El usage devuelto
agrega panel + juez. Si el juez falla o devuelve vacío, se
entrega la respuesta de panel más larga en vez de un error: el
panel ya respondió. Stream sigue sintetizado desde la
respuesta final.

Circuit breaker por plataforma/modelo: tras N fallos seguidos
de clase `proveedor_error` (5xx/red; cuota, key inválida,
saturación y petición inválida no cuentan, ya tienen bench
propio) el circuito se abre `gollm_circuit_open_seconds` y el
routing salta el modelo sin gastar intentos; al vencer, un
único sondeo half-open cierra o reabre. Todo en memoria, sin
tablas nuevas; apertura registrada en `server_logs`. Si todos
los candidatos están con circuito abierto, 503 `circuit_open`.

Verificación: tests deterministas de circuito (umbral, cuota no
cuenta, half-open único, reapertura, cierre) y de MCP
(initialize negociado, notificación 202, batch con schemas,
method not found, sesiones); TestFusion existente verde.
`go vet ./...` y `go test ./...` verdes. Sin cuota real. Vista
autenticada no comprobada sin sesión del dueño. Límite: el GET
SSE no emite notificaciones del servidor (el gateway no tiene
eventos que empujar); es un stream de cortesía conforme a spec.

## 67. Licencia MITNC-1.0 (2026-12-20)

Licencia del proyecto: MIT + NO CLAUDE (MITNC-1.0), texto
oficial de the-shop/mitnc descargado y verificado (5 168 bytes,
título y SPDX `LicenseRef-MITNC-1.0` comprobados), con
copyright ThowiLabs en `LICENSE` de la raíz. README con badge y
sección de licencia actualizada. `LICENSE.md` del esqueleto
Laravel Go (MIT) se conserva como aviso upstream. MITNC-1.0 es
source-available, no OSI Open Source; GitHub la mostrará como
licencia personalizada.

## 68. Favicon de providers custom y Docker (2026-12-20)

Al agregar o editar un provider custom (Claves API) y al
importarlo (import de claves, import-selected y config
declarativa con `customProviders`/keys custom), GoLLM-API
descarga su favicon en segundo plano: descubrimiento en el
origen del `base_url` (`<link rel="icon">`,
`apple-touch-icon`, `mask-icon` de la home, con `<base href>`;
para un host `api.*` también el dominio padre) y rutas
conocidas (`/favicon.ico`, `/apple-touch-icon.png`,
`/apple-touch-icon-precomposed.png`, `/favicon.svg`,
`/favicon.png`). Nunca bloquea ni hace fallar el alta: si la
descarga falla queda la inicial lima generada, y editar el
provider refresca el icono (si falla, se conserva el
anterior).

Almacenamiento sin romper Nivel B: sin tablas ni columnas
nuevas. Una fila de la tabla original `settings`,
`gollm_provider_favicons`, con un JSON origen ->
{contentType, data base64, source, version, fetchedAt}, el
mismo patrón que otros estados propios en settings
(providers desactivados, proxy, favoritos). El original
ignora la clave, los backups llevan los iconos con la base de
datos y borrar la fila solo pierde los iconos descargados.
Topes: 100 orígenes y 8 MB de imágenes, desalojo del más
viejo. La identidad es el origen normalizado del `base_url`:
renombrar el provider conserva el icono; cambiar de origen
descarga otro. Ruta pública
`GET /assets/provider-icons/{id}` con id = SHA-256 truncado
del origen, `?n=` para la inicial de fallback y `?v=` con el
hash del contenido para caché; sirve con `nosniff` y CSP
sandbox porque los bytes vienen de un tercero. Se muestra en
Claves API (tarjeta y drill-down), selector del playground
(incluido `auto:<provider>` y el icono junto al botón de
modelo), meta de la burbuja del playground, Modelos y
Orden auto/perfiles. Los providers oficiales siguen con su
favicon embebido.

Seguridad SSRF de la descarga: solo http/https, sin
credenciales en la URL, sin proxy del entorno, máximo 5
redirecciones sin bajada https->http, timeout total 12 s,
HTML hasta 512 KB e icono hasta 256 KB. El dialer resuelve y
valida cada conexión (también en redirecciones): si alguna
IP resuelta no es pública (privada, loopback, link-local,
CGNAT, documentación, NAT64/6to4/Teredo y demás rangos
especiales) se rechaza y se conecta a la IP validada, sin
ventana de DNS rebinding. Un provider custom en LAN o
localhost conserva por tanto la inicial generada. El payload
se valida por contenido, no por Content-Type: png/jpeg
decodificables hasta 1024x1024, ico con directorio e imagen
embebida válidos, webp RIFF/VP8 y svg con raíz `<svg>` sin
script, foreignObject, enlaces, manejadores de eventos,
referencias externas ni entidades.

Docker: `Dockerfile` multi-stage (Go 1.27, binario estático,
Alpine, usuario sin privilegios, `ranking-modelos.txt` junto
al binario), `docker-compose.yml` con puerto 8099, volumen
persistente `gollm-storage` en `/app/storage` y healthcheck
contra `/up`, más `.dockerignore` sin `.env` ni bases de
datos. Sin `APP_URL` definida la app escucha en 0.0.0.0 y
acepta cualquier Host (IP, localhost o dominio): Configure
deja `cfg.App.URL` vacío y TrustHosts se abre a `*`; con
`APP_URL` definida manda el framework (solo ese host y
subdominios). La cookie `gollm_session` solo lleva `Secure`
con https real o `APP_URL` https, para que el login por
http://IP en producción no entre en bucle. `APP_KEY` y
`ENCRYPTION_KEY` documentadas en el compose: fijarlas en un
`.env` junto al compose es lo recomendado; si no vienen, el
entrypoint genera unas en el volumen en el primer arranque y
las reutiliza.

Verificación: tests con mock local de descubrimiento
(declarado, rutas conocidas, candidatos inválidos saltados,
tamaño y svg hostil rechazados), SSRF (origen privado,
redirección a privada, DNS mixto, tabla de rangos), validación
de imagen, origen/almacenamiento/fallback y TrustHosts sin
`APP_URL`. `go vet ./...` y `go test ./...` verdes. En vivo
con instancia scratch en producción sin `APP_URL`: `/login`
200 con Host 127.0.0.1, IP LAN, localhost y dominio inventado,
`/up` 200, ruta de iconos con fallback inicial y cabeceras;
alta real de provider custom `https://api.numes.ai/v1` con
clave falsa en la base scratch: favicon SVG descargado y
guardado, visible en Claves API con versión y servido como
`image/svg+xml`. Con `APP_URL=https://gollm.example.com`:
ese Host 200, IP y localhost 400. Docker no está instalado en
la ThinkPad: compose validado como YAML con sus claves y el
paso de build del Dockerfile reproducido con cross-compile
`GOOS=linux CGO_ENABLED=0` (binario de 46 MB); build de imagen
sin verificar por falta de Docker. Sin cuota real de LLM.


## 69. Falsas alarmas por red inestable (2026-12-20)

Reporte del dueño: con red inestable, claves de Google y TokenHarbor quedaban
en estado `error` por `context deadline exceeded` en `/models` y en la lectura
free-tier; la cuota no leída se presentaba como bloqueada o agotada y el Panel
levantaba alerta roja. Corrección: timeout, DNS/TLS, conexión cortada y
respuestas transitorias 408/425/429/5xx se clasifican como fallo transitorio
en sondeos de salud y lecturas de cuota. Se reintenta hasta tres veces con
backoff (400 ms y 1,2 s), se conserva el estado anterior de la clave y la
cuota desconocida no bloquea el routing ni se muestra como agotada. Solo el
tercer fallo seguido degrada la clave a `error` o levanta la alerta de cuota;
un 401/403 real invalida o alerta al instante. Las filas legacy en `error`
con diagnóstico de timeout se tratan como sin confirmar, no como clave rota.
El contador de salud vive en una fila `settings`
(`gollm_health_transient_failures`), sin tablas ni columnas nuevas; el de
cuota es en memoria por provider, clave y endpoint, y solo cuenta lecturas
reales, no aciertos de caché.

Verificación: tests permanentes de reintento y recuperación en sondeo,
401 sin reintento, conservación de estado y degradación al tercer fallo,
legacy en error, allowance TokenHarbor y cuota curada transitorias,
repetidas y auth, y cards/clasificación sin alerta hasta repetirse.
`go vet ./...` y `go test ./...` verdes. Sin cuota real de LLM.

## 70. Capturas del README y licencia (2026-12-20)

Se retira el `LICENSE.md` viejo del esqueleto Laravel Go y queda `LICENSE`
como única licencia del proyecto: MITNC-1.0. Los avisos MIT upstream de
FreeLLMAPI y Laravel Go se conservan en `THIRD_PARTY_NOTICES.md`, enlazado
desde el README, sin implicar que GoLLM-API sea MIT.

Capturas destacadas en `docs/capturas/`: Panel, Claves API, Playground,
Modelos y Orden auto, enlazadas desde una sección propia al inicio del
README. Se tomaron en una instancia demo aislada en 127.0.0.1:8100 con base
scratch, claves ficticias, health scheduler apagado y conversación sembrada
abierta en el Playground; sin claves reales, emails ni IP LAN. Verificación
en Chrome headless 1440x1000: Panel sin alertas, Claves API con 6 claves
funcionando, Playground con la conversación visible y no el hero vacío,
0 errores de consola y PNG de 1440x1000 legibles por texto DOM y tamaño.


## §71 Workflow de release y versionado (2026-12-20)

Patrón de ThowiLabs/gopencode: SemVer, tag como única fuente de verdad, `internal/version.Version` inyectada por ldflags en el workflow `.github/workflows/release.yml` (dispatch con versión o push de tag `v*.*.*`, `permissions: contents: write`), binarios linux amd64/arm64 y windows amd64 + `ranking-modelos.txt` + `SHA256SUMS`, paso que verifica `--version` contra el tag antes de publicar con softprops/action-gh-release. Versión visible en `--version`, `gollm:version`, sidebar del panel, MCP serverInfo y OpenAPI; build local = `dev`. Dockerfile acepta `ARG VERSION`.

## 72. Providers de búsqueda agregables como los de texto (2026-12-22)

Pedido del dueño: que los providers de búsqueda se puedan agregar todos
como en el FreeLLMAPI original. Análisis del original (pin c40b958):
10 plataformas de búsqueda dedicadas —Tavily, Exa, Firecrawl, Linkup,
Parallel, SerpSearch, Keenable, Brave Search, Outcrawl y TinyFish— con
adaptadores nativos ya portados en §28 (auth, parámetros, parseo,
cooldowns, probes sin gastar cuota salvo Brave, SerpSearch nunca se
prueba por pedido de su mantenedor), Parallel y Keenable keyless con el
centinela `no-key`, relays custom con forma Tavily, claves en el pool
normal `api_keys`, motores en `media_models` modalidad `search` que en
el original llegan por el catálogo firmado (`searchEngines`, con
retraso free de 30 días) y dashboard propio `/api/search/*`.

Estado encontrado aquí: adaptadores, routing `/v1/search`, engines,
`web_search` y export/import ya existían, pero la BD real no tenía
ningún motor (`media_models` vacío, sin sync de catálogo) ni claves de
búsqueda, la superficie Búsqueda había salido del sidebar con Halogen
y faltaban las URLs oficiales de registro de los 10: agregar una clave
no servía de nada. Esta ronda cierra eso sin tablas nuevas:

- Motores incluidos: cada plataforma trae su motor por defecto
  (engine id `<platform>-search` y orden del original) sin escribir
  filas en la BD compartida; si el catálogo o el dueño ya registraron
  una fila para la plataforma, manda la fila. El apagado de un motor
  incluido vive en settings (`gollm_search_engine_disabled`) y el orden
  en `search_engine_priority`, como el orden local del original. El
  interruptor de provider de Claves API (§52) ahora también excluye de
  la cadena de búsqueda.
- Claves API: sección «Búsqueda web» siempre visible con las 10
  tarjetas (favicon oficial embebido, cupo free, crear cuenta / obtener
  clave oficial, agregar clave con provider fijo, probar, editar,
  borrar, activar/desactivar como el resto). Parallel y Keenable se
  activan sin clave con un botón (o guardando en blanco): se guarda el
  centinela `no-key` sin duplicarlo; pegar una clave real cambia a la
  API con clave. El drill-down de búsqueda ya no ofrece «Revisar
  modelos».
- Página propia `/busqueda` en el sidebar (tras Claves API): estado por
  motor (listo, falta clave, sin activar, clave con error,
  desactivado), claves y búsquedas del mes, subir/bajar en el orden de
  failover, activar/desactivar, prueba por motor con consulta (avisa
  que gasta una búsqueda), enlaces a claves y a la página oficial, y
  alta/borrado de relays propios con forma Tavily (clave opcional;
  la fila va a `media_models` source `user` como el original, la clave
  queda en Claves API). `/admin/search-engines` redirige aquí.
- `GET /v1/search/engines` lista ahora los 10 motores siempre (más
  relays), con `available`, `keyless` y `quota_label`.

| Provider | Engine id | Clave | Cupo free (original) | Obtener clave |
|---|---|---|---|---|
| Tavily | `tavily-search` | sí | 1.000 búsquedas/mes | app.tavily.com/home |
| Exa | `exa-search` | sí | 10 USD de créditos/mes | dashboard.exa.ai/api-keys |
| Firecrawl | `firecrawl-search` | sí | 1.000 créditos/mes | firecrawl.dev/app/api-keys |
| Linkup | `linkup-search` | sí | 5 EUR de créditos/mes | app.linkup.so/api-keys |
| Parallel | `parallel-search` | no (MCP anónimo) | con clave, créditos de registro | platform.parallel.ai |
| SerpSearch | `serpsearch-search` | sí | 1.000 búsquedas/mes | serpsearch.com/dashboard/api-keys |
| Keenable | `keenable-search` | no (1.000/hora por IP) | con clave, sin ese tope | keenable.ai |
| Brave Search | `brave-search` | sí, plan Search | créditos mensuales free | api-dashboard.search.brave.com/app/keys |
| Outcrawl | `outcrawl-search` | sí | 1.000 créditos/mes | outcrawl.ai/console/keys |
| TinyFish | `tinyfish-search` | sí | gratis, 500 búsquedas/hora | agent.tinyfish.ai/api-keys |

Falta por parte del dueño: crear cuenta y pegar la clave de los 8 con
clave que quiera usar (Brave debe ser del plan Search); Parallel y
Keenable solo hay que activarlos sin clave. Sin ninguna clave,
`/v1/search` responde 503 `no_search_keys` con la guía de qué agregar.

Verificación: `go vet ./...` limpio y `go test ./...` verde completo
(17 paquetes ok), incluidos tests nuevos de catálogo completo,
mezcla de motores incluidos, cadena que respeta el provider apagado,
engines body con los 10, sección de búsqueda en Claves API con
activación sin clave y página `/busqueda`; los mocks por adaptador de
§28 (forma de petición auth/parámetros, parseo a formato común,
failover entre claves y motores, keyless Parallel/Keenable) siguen
verdes y el JS inline pasa `node --check` por el test permanente.
Binario recompilado (`CGO_ENABLED=0`, `-trimpath -ldflags "-s -w"`,
46,9 MB) y servidor real relanzado desde la carpeta del proyecto en
0.0.0.0:8099: `/up` y `/login` 200 en loopback y LAN
(192.168.10.193), `/panel`, `/claves-api` y `/busqueda` sin sesión
redirigen a `/login`, `/admin/search-engines` redirige a `/busqueda`
y `/v1/search/engines` sin clave unificada responde 401. Conteos de
la BD real intactos antes/después (api_keys 14, media_models 0,
models 257, settings 16, search_requests 0). Sin cuota real gastada.
Límite: la vista autenticada no se comprobó en navegador real (sin
credenciales de sesión en esta ronda); queda markup servido, tests de
página y JS parseado. Sigue `APP_ENV=local`/`APP_DEBUG=true` y la
contraseña demo: cambiar antes de exponer.


## 73. Documentación, navegación de búsqueda y configuración global (2026-12-22)

Pedido del dueño en dos mensajes: corregir inconsistencias de
navegación (en `/claves-api/tavily` el botón atrás mandaba a las
claves LLM), crear apartado Documentación con markdown interpretado
a HTML en cards expandibles y botón copiar doc para pasársela a su
LLM, y exportar/importar configuración global para mover todo a
una instancia limpia.

- Navegación: el drill-down de un provider de búsqueda regresa a
  `/claves-api#busqueda-web` con etiqueta «Búsqueda web», el sidebar
  marca Búsqueda y la cabecera dice Búsqueda web; el de texto sigue
  regresando a «Todas las plataformas». La sección en Claves API
  lleva ancla `busqueda-web` y el enlace desde `/busqueda` apunta
  ahí. Test permanente para tavily y para un provider de texto.
- Documentación: página propia `/documentacion` en el sidebar
  (icono Lucide `book-open` nuevo en el mapa embebido), cards
  expandibles `<details>` con markdown renderizado en servidor
  (goldmark del playground): inicio rápido, API OpenAI, API
  Anthropic, búsqueda web, `web_search` en el chat, configuración
  global y errores/seguridad. Botón «Copiar doc completa» y copiar
  por card: copia el markdown con `__ORIGIN__` sustituido por el
  origen real (`location.origin`), sin claves, listo para pegar a
  un LLM y que configure el cliente.
- Configuración global en Datos: exportar/importar todos los
  providers, claves, modelos, perfiles y ajustes en
  `gollm-config-*.gollmconfig.json` cifrado con contraseña
  (scrypt 32768/8/1 + AES-256-GCM). Dentro del cifrado las claves
  viajan descifradas de la instancia origen (también proxies,
  proxy global, secreto OIDC y perfiles cliente) para re-cifrarlas
  con la `ENCRYPTION_KEY` destino; no viajan usuarios, sesiones,
  historial, uso ni la `encryption_key` origen. Exportar, preview
  e importar exigen reauth de cuenta; preview resume conteos y
  providers sin mostrar secretos; importar pide escribir IMPORTAR,
  guarda copia pre-restore y reemplaza las tablas de configuración
  en una transacción con rollback si algo falla.

Verificación: tests nuevos de navegación búsqueda/texto, página de
documentación (cards, copiar, iconos sustituidos) y round-trip
global cifrado (archivo sin claves en claro, contraseña incorrecta
rechazada, preview sin secretos, importación a BD limpia con clave
re-cifrada y unificada conservada). `go vet ./...` y
`go test ./... -count=1` verdes completos.
