package svggen

import (
	"encoding/base64"
	"fmt"
	"math"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

type cardPosition struct{ x, y int }

func renderComparisonCards(req Request, plan Comparison, icons []Result) (Result, error) {
	const margin, gap, lineHeight = 28, 20, 20
	cardWidth := 252
	if plan.Layout == "grid" {
		cardWidth = 300
	}
	cardHeight := 0
	for _, row := range plan.Rows {
		h := 136 + lineHeight*len(comparisonLines(row.Subject, (cardWidth-36)/11))
		for _, value := range row.Values {
			h += 24 + lineHeight*len(comparisonLines(value, (cardWidth-36)/9))
		}
		cardHeight = max(cardHeight, h+12)
	}
	positions, layoutWidth, layoutHeight := comparisonCardPositions(plan.Layout, len(plan.Rows), cardWidth, cardHeight, gap)
	width := max(layoutWidth+2*margin, min(req.Width, 1800))
	offsetX, offsetY := (width-layoutWidth)/2, margin
	var body strings.Builder
	if plan.ShowTitle {
		lines := comparisonLines(req.Title, (width-2*margin)/16)
		for i, line := range lines {
			fmt.Fprintf(&body, `<text x="%d" y="%d" font-size="25" font-weight="700" fill="#142826">%s</text>`, offsetX, margin+24+i*lineHeight, esc(line))
		}
		offsetY += 30 + len(lines)*lineHeight
	}
	if plan.Layout == "circle" {
		fmt.Fprintf(&body, `<ellipse cx="%d" cy="%d" rx="%d" ry="%d" fill="none" stroke="#b7ccc2" stroke-width="2"/>`, width/2, offsetY+layoutHeight/2, (layoutWidth-cardWidth)/2, (layoutHeight-cardHeight)/2)
	}
	if plan.Layout == "triangle" {
		fmt.Fprintf(&body, `<path d="M %d %d L %d %d L %d %d Z" fill="none" stroke="#b7ccc2" stroke-width="2"/>`,
			offsetX+positions[0].x+cardWidth/2, offsetY+positions[0].y+cardHeight/2,
			offsetX+positions[1].x+cardWidth/2, offsetY+positions[1].y+cardHeight/2,
			offsetX+positions[2].x+cardWidth/2, offsetY+positions[2].y+cardHeight/2)
	}
	for i, row := range plan.Rows {
		x, y := offsetX+positions[i].x, offsetY+positions[i].y
		stroke, nameColor := `stroke="#d5e1da"`, "#172c29"
		if row.Highlight {
			stroke, nameColor = `stroke="`+highlightAccent+`" stroke-width="3"`, highlightAccent
		}
		fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="%d" rx="16" fill="#ffffff" %s/>`, x, y, cardWidth, cardHeight, stroke)
		fmt.Fprintf(&body, `<rect x="%d" y="%d" width="%d" height="96" rx="10" fill="#eaf3eb"/>`, x+12, y+12, cardWidth-24)
		icon, err := comparisonImage(icons[i], i, x+(cardWidth-82)/2, y+19, 82)
		if err != nil {
			return Result{}, fmt.Errorf("embed comparison icon for %q: %w", row.Subject, err)
		}
		body.Write(icon)
		lineY := y + 134
		for _, line := range comparisonLines(row.Subject, (cardWidth-36)/11) {
			fmt.Fprintf(&body, `<text x="%d" y="%d" font-size="18" font-weight="700" fill="%s">%s</text>`, x+18, lineY, nameColor, esc(line))
			lineY += lineHeight
		}
		for j, value := range row.Values {
			lineY += 4
			fmt.Fprintf(&body, `<text x="%d" y="%d" font-size="12" font-weight="600" fill="#49665d">%s</text>`, x+18, lineY, esc(plan.Columns[j]))
			lineY += lineHeight
			for _, line := range comparisonLines(value, (cardWidth-36)/9) {
				fmt.Fprintf(&body, `<text x="%d" y="%d" font-size="15" fill="#253c36">%s</text>`, x+18, lineY, esc(line))
				lineY += lineHeight
			}
		}
	}
	return comparisonResult(req, plan, icons, width, max(req.Height, offsetY+layoutHeight+margin), body.String()), nil
}

func comparisonCardPositions(layout string, n, width, height, gap int) ([]cardPosition, int, int) {
	positions := make([]cardPosition, n)
	switch layout {
	case "triangle":
		return []cardPosition{{(width + gap) / 2, 0}, {0, height + gap}, {width + gap, height + gap}}, 2*width + gap, 2*height + gap
	case "circle":
		rx, ry := 13*width/10, 12*height/10
		for i := range positions {
			angle := 2*math.Pi*float64(i)/float64(n) - math.Pi/2
			positions[i] = cardPosition{rx + int(math.Round(float64(rx)*math.Cos(angle))), ry + int(math.Round(float64(ry)*math.Sin(angle)))}
		}
		return positions, 2*rx + width, 2*ry + height
	default:
		columns := n
		if layout == "grid" {
			columns = 2
		}
		for i := range positions {
			positions[i] = cardPosition{(i % columns) * (width + gap), (i / columns) * (height + gap)}
		}
		rows := (n + columns - 1) / columns
		return positions, columns*(width+gap) - gap, rows*(height+gap) - gap
	}
}

func comparisonImage(icon Result, index, x, y, size int) ([]byte, error) {
	if len(icon.RasterPNG) > 0 {
		return fmt.Appendf(nil, `<image x="%d" y="%d" width="%d" height="%d" preserveAspectRatio="xMidYMid meet" href="%s%s"/>`,
			x, y, size, size, svgsafe.PNGDataPrefix, base64.StdEncoding.EncodeToString(icon.RasterPNG)), nil
	}
	return placeComparisonIcon(icon.SVG, index, x, y, size)
}
