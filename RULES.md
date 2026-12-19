# Reglas de desarrollo y diseño

Reglas vigentes del proyecto. Aplican a todo el código, la interfaz y la
documentación. Si una regla choca con un cambio, se resuelve antes de
commitear, no después.

## Foco

- Prioridad actual: LLM de texto, bien pulido. No se implementan muchas
  características a la vez; lo demás queda aparcado y documentado como tal
  en `PROYECTO.md` (hoy: login OIDC y adaptadores media nativos).

## Compatibilidad

- Igualdad con el FreeLLMAPI original solo en dos cosas: la base de datos
  SQLite (esquema, migraciones, cifrado) y los formatos de export/import.
  Todo lo demás sigue el criterio de Laravel Go con páginas propias y shell único (Halogen retirado en §43: no reintroducirlo).
- Ninguna tabla del framework toca la base de datos compartida.
- Los datos sembrados por las migraciones del original se conservan tal
  cual, aunque contengan glifos que en código propio no se usarían.

## Binario y assets

- Binario estático: `CGO_ENABLED=0`, sin dependencias de sistema.
- Sin CDN. Todo asset que la interfaz necesita viaja embebido en el
  binario con `go:embed` o como SVG inline en el HTML.
- Iconos de la librería en uso: Lucide embebido como SVG
  (`internal/icons`, el playground y el panel) y los favicons de cada
  plataforma (`internal/platformicons`). Los iconos nunca desaparecen:
  si un icono no puede viajar en el HTML, no se usa.
- La marca es GoLLM-API, con el `favicon.svg` del dueño como logo en
  todas las superficies.

## Interfaz

- Panel 100 % en español, incluidas las páginas propias (login,
  playground, datos, uso, cuenta) y sus mensajes de error.
- Sidebar en todas las páginas, con las mismas entradas y orden.
- Diseño único persistente: Material Studio literal
  (material-ui-kit del dueño) en `internal/shell`: tokens,
  sidebar, topbar y componentes del kit tal cual en todas
  las vistas; lo que el kit no tenga se adapta con sus
  tokens/patrones, nunca con otro tema. Claro por defecto,
  oscuro con el toggle de la topbar (persistente).
- Nada de emojis en la interfaz, el código ni la documentación. La única
  excepción es el glifo de favorito/estrellas (★/☆), que es un dato del
  catálogo, no decoración.
- No se pide al usuario un dato que no conoce: los campos que no son
  imprescindibles son opcionales y tienen un valor por defecto razonable.
- El JavaScript inline debe parsear: hay un test permanente con
  `node --check` sobre las páginas propias.

## Documentación

- README y documentos en español seco y profesional, sin relleno
  comercial ni adjetivos vacíos. Lo que no está hecho se dice como
  pendiente o aparcado, con la desviación exacta.
- `PROYECTO.md` registra cada ronda: qué entró, cómo se verificó y qué
  quedó fuera.

## Verificación y versiones

- Cada cambio se verifica en vivo antes de entregarse: servidor levantado,
  rutas comprobadas y, cuando toca proveedores, mocks locales o copia de
  la base de datos. Nunca se gasta cuota real para verificar.
- `go vet ./...` limpio y `go test ./...` verde, salvo el test heredado
  del esqueleto que ya fallaba y está documentado.
- Commit después de cada cambio verificado, con mensaje en español. Sin
  push ni publicación sin orden explícita del dueño. Si una ronda
  entregada necesita corrección y su commit sigue local, la corrección
  entra con amend en ese mismo commit.
- No se borra nada del proyecto sin necesidad y sin que quede registrado.
