package admin

import (
	"embed"
	"io/fs"

	"halogenhq.dev/halogen"
)

// Elementos propios del dashboard: custom elements de Halogen en
// JS plano (elements/dist/elements.js), embebidos en el binario
// sin CDN y sin build. El Stat de Halogen no tiene barra de
// progreso ni bloque de código con copiar, así que la card de
// cupo de TokenHarbor (barra real) y el bloque de endpoints las
// dibujan estos elementos; el resto del dashboard sigue con
// Stats. El módulo se sirve en /vendor/gollm/elements.js y el
// import map del panel resuelve @halogenhq/core/registry.
//
//go:embed all:elements/dist
var elementFiles embed.FS

func dashboardElements() *halogen.AssetModule {
	files, err := fs.Sub(elementFiles, "elements/dist")
	if err != nil {
		panic(err) // embed fijo: no puede fallar en runtime
	}
	return halogen.NewEmbeddedAssetModule(halogen.CustomElements{}, "gollm", files, "elements.js").
		Components("TokenHarborCards", "EndpointsBlock")
}
