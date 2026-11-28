package svgsafe

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
)

const PNGDataPrefix = "data:image/png;base64,"

// IsEmbeddedPNG allows a bounded inline raster in an SVG image element.
func IsEmbeddedPNG(href string) bool {
	encoded, ok := strings.CutPrefix(href, PNGDataPrefix)
	if !ok {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return false
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	return err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= 2048 && cfg.Height <= 2048
}
