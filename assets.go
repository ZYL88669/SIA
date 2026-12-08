package sia

import "embed"

// Files contains the shared control panel assets.
//
//go:embed web/*.html web/*.css web/*.js
var Files embed.FS
