package admin

import (
	"embed"
	"io/fs"

	"halogenhq.dev/halogen"
)

// Tema Material oscuro experimental (PROYECTO.md §36): tokens de
// diseño de Halogen (contrato v1) + reglas sobre los hooks
// data-halogen-* en theme/dist/theme.css, embebido en el binario
// (sin CDN). Los colores de marca los deriva Colors() después de
// la hoja del preset: lima de la identidad como primario, con el
// contraste que Halogen garantiza. Revertir el commit del diseño
// devuelve el panel al aspecto anterior sin tocar nada más.
//
//go:embed theme/dist/theme.css
var themeFiles embed.FS

func materialTheme() *halogen.Theme {
	files, err := fs.Sub(themeFiles, "theme/dist")
	if err != nil {
		panic(err) // embed fijo: no puede fallar en runtime
	}
	return halogen.NewTheme("gollm-material", 1, files).
		Colors(halogen.NewColors().
			Primary("#a3e635").
			Success("#65a30d").
			Warning("#d97706").
			Danger("#dc2626").
			Info("#0284c7").
			Gray("#6b7563"))
}
