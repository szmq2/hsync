// Package uiassets embeds the desktop web frontend.
package uiassets

import "embed"

// FS contains the compiled frontend under dist/.
//
//go:embed all:dist
var FS embed.FS
