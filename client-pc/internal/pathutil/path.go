// Package pathutil validates server-supplied relative paths before they are
// used on the local filesystem.
package pathutil

import (
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"
)

const maxPathBytes = 4096

var reservedNames = map[string]bool{
	"CON": true, "PRN": true, "AUX": true, "NUL": true,
	"COM1": true, "COM2": true, "COM3": true, "COM4": true,
	"COM5": true, "COM6": true, "COM7": true, "COM8": true, "COM9": true,
	"LPT1": true, "LPT2": true, "LPT3": true, "LPT4": true,
	"LPT5": true, "LPT6": true, "LPT7": true, "LPT8": true, "LPT9": true,
	"CONIN$": true, "CONOUT$": true, "CLOCK$": true,
}

// ValidateRelative rejects paths that are absolute, use drive letters or
// backslashes, escape with "." / "..", contain control characters or ADS
// colons, end in a dot/space, or use a Windows reserved device name.
func ValidateRelative(p string) error {
	if p == "" {
		return errors.New("empty path")
	}
	if !utf8.ValidString(p) {
		return errors.New("path is not valid UTF-8")
	}
	if len(p) > maxPathBytes {
		return fmt.Errorf("path exceeds %d bytes", maxPathBytes)
	}
	for _, r := range p {
		if r == 0 || r < 0x20 || r == 0x7f {
			return errors.New("path contains a control character")
		}
	}
	if strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") {
		return errors.New("absolute path is not allowed")
	}
	if len(p) >= 2 && p[1] == ':' && isASCIIAlpha(p[0]) {
		return errors.New("drive-letter path is not allowed")
	}
	if strings.Contains(p, "\\") {
		return errors.New("backslash is not allowed")
	}
	if strings.Contains(p, ":") {
		return errors.New("colon/alternate data stream is not allowed")
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" {
			return errors.New("empty path segment")
		}
		if seg == "." || seg == ".." {
			return errors.New(`"." and ".." segments are not allowed`)
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return fmt.Errorf("segment %q ends with a dot or space", seg)
		}
		if len(seg) > 255 {
			return fmt.Errorf("segment %q exceeds 255 bytes", seg)
		}
		if isReservedName(seg) {
			return fmt.Errorf("segment %q is a Windows reserved name", seg)
		}
	}
	return nil
}

func isReservedName(seg string) bool {
	base := seg
	if i := strings.IndexByte(base, '.'); i >= 0 {
		base = base[:i]
	}
	base = strings.TrimRight(base, " .")
	return reservedNames[strings.ToUpper(base)]
}

func isASCIIAlpha(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}
