//go:build windows

package tray

import _ "embed"

// iconData is the application icon (multi-size .ico) used for the
// notification area. It is generated from icon/Synchronize.png.
//
//go:embed icon.ico
var iconData []byte

// Icon returns the application icon bytes for the notification area.
func Icon() []byte { return iconData }
