package svggen

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
)

// shrinkComparisonPNG keeps embedded pictures small enough to ship as part of the SVG.
func shrinkComparisonPNG(raw []byte) ([]byte, error) {
	const size = 192
	cfg, err := png.DecodeConfig(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if cfg.Width > 2048 || cfg.Height > 2048 {
		return nil, fmt.Errorf("photo dimensions exceed 2048 pixels")
	}
	img, err := png.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	if max(cfg.Width, cfg.Height) <= size {
		return raw, nil
	}
	width, height := max(1, size*cfg.Width/max(cfg.Width, cfg.Height)), max(1, size*cfg.Height/max(cfg.Width, cfg.Height))
	result := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			result.Set(x, y, img.At(x*cfg.Width/width, y*cfg.Height/height))
		}
	}
	var out bytes.Buffer
	if err := png.Encode(&out, result); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
