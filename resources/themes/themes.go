package themes

import "embed"

//go:embed tokens.css
var Default []byte

//go:embed basalt/index.css slate/index.css
var Bundled embed.FS
