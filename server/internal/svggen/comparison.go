package svggen

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Comparison gives the renderer a table and one illustration request per row.
type Comparison struct {
	Layout    string          `json:"layout"`
	ShowTitle bool            `json:"show_title"`
	Columns   []string        `json:"columns"`
	Rows      []ComparisonRow `json:"rows"`
}

type ComparisonRow struct {
	Subject    string   `json:"subject"`
	Values     []string `json:"values"`
	IconPrompt string   `json:"icon_prompt"`
	IconFormat string   `json:"icon_format"`
	Highlight  bool     `json:"highlight,omitempty"` // added or changed by the latest edit
}

// FitLayout switches to a table when the layout can't hold the row count, e.g. after an
// edit added a fifth subject to a 2×2 grid.
func (c *Comparison) FitLayout() {
	n := len(c.Rows)
	if (c.Layout == "grid" && n > 4) || (c.Layout == "triangle" && n != 3) || (c.Layout == "circle" && n < 3) {
		c.Layout = "table"
	}
}

func (c Comparison) Validate() error {
	if len(c.Columns) < 1 || len(c.Columns) > 5 || len(c.Rows) < 2 || len(c.Rows) > 6 {
		return fmt.Errorf("svg comparison requires 1–5 columns and 2–6 rows")
	}
	switch c.Layout {
	case "", "table", "row":
	case "grid":
		if len(c.Rows) > 4 {
			return fmt.Errorf("svg comparison: a 2×2 grid fits up to four rows")
		}
	case "circle":
		if len(c.Rows) < 3 {
			return fmt.Errorf("svg comparison: a circle needs at least three rows")
		}
	case "triangle":
		if len(c.Rows) != 3 {
			return fmt.Errorf("svg comparison: a triangle needs exactly three rows")
		}
	default:
		return fmt.Errorf("svg comparison: unsupported layout %q", c.Layout)
	}
	for _, name := range c.Columns {
		if strings.TrimSpace(name) == "" || utf8.RuneCountInString(name) > 60 {
			return fmt.Errorf("svg comparison: use short, nonempty column names")
		}
	}
	for i, row := range c.Rows {
		switch row.IconFormat {
		case "", "vector", "color", "pixel_art", "photo":
		default:
			return fmt.Errorf("svg comparison: unsupported icon format %q in row %d", row.IconFormat, i+1)
		}
		if strings.TrimSpace(row.Subject) == "" || utf8.RuneCountInString(row.Subject) > 120 ||
			strings.TrimSpace(row.IconPrompt) == "" || utf8.RuneCountInString(row.IconPrompt) > 500 {
			return fmt.Errorf("svg comparison: row %d needs a short subject name and icon prompt", i+1)
		}
		if len(row.Values) != len(c.Columns) {
			return fmt.Errorf("svg comparison: row %d needs one value per column", i+1)
		}
		for _, value := range row.Values {
			if strings.TrimSpace(value) == "" || utf8.RuneCountInString(value) > 180 {
				return fmt.Errorf("svg comparison: row %d contains an empty or oversized value", i+1)
			}
		}
	}
	return nil
}

// Rows marked Highlight (added or changed by the latest edit) use the accent colour.
const (
	highlightAccent = "#e8472f"
	highlightBand   = "#fdf0ec"
)

// RenderComparison lays out the comparison text and embeds the individual drawings.
func RenderComparison(req Request, comparison Comparison, icons []Result) (Result, error) {
	if err := comparison.Validate(); err != nil {
		return Result{}, err
	}
	if len(icons) != len(comparison.Rows) {
		return Result{}, fmt.Errorf("svg comparison: expected one icon per row")
	}
	if comparison.Layout != "" && comparison.Layout != "table" {
		return renderComparisonCards(req, comparison, icons)
	}

	const (
		margin       = 28
		subjectWidth = 252
		cellPadding  = 16
		iconSize     = 74
		lineHeight   = 22
	)
	width := max(720, min(req.Width, 1600), 2*margin+subjectWidth+144*len(comparison.Columns))
	tableWidth := width - 2*margin
	columnWidth := (tableWidth - subjectWidth) / len(comparison.Columns)
	var contents strings.Builder
	writeLines := func(lines []string, x, y, size int, weight int, color string) {
		for i, line := range lines {
			fmt.Fprintf(&contents, `<text x="%d" y="%d" font-size="%d" font-weight="%d" fill="%s">%s</text>`, x, y+i*lineHeight, size, weight, color, esc(line))
		}
	}
	writeBand := func(y, h int, color string) {
		fmt.Fprintf(&contents, `<rect x="%d" y="%d" width="%d" height="%d" fill="%s"/>`, margin, y, tableWidth, h, color)
	}

	y := margin
	if comparison.ShowTitle {
		title := comparisonLines(req.Title, tableWidth/16)
		writeLines(title, margin, margin+24, 25, 700, "#142826")
		y += len(title)*lineHeight + 28
	}
	headers := make([][]string, len(comparison.Columns))
	headerHeight := 44
	for i, name := range comparison.Columns {
		headers[i] = comparisonLines(name, (columnWidth-2*cellPadding)/10)
		headerHeight = max(headerHeight, 20+lineHeight*len(headers[i]))
	}
	writeBand(y, headerHeight, "#e3eee9")
	writeLines([]string{"Subject"}, margin+cellPadding, y+27, 15, 700, "#22483e")
	for i, header := range headers {
		writeLines(header, margin+subjectWidth+i*columnWidth+cellPadding, y+27, 15, 700, "#22483e")
	}
	y += headerHeight

	for i, row := range comparison.Rows {
		name := comparisonLines(row.Subject, (subjectWidth-iconSize-3*cellPadding)/10)
		cells := make([][]string, len(row.Values))
		rowHeight := max(iconSize+24, 28+lineHeight*len(name))
		for j, value := range row.Values {
			cells[j] = comparisonLines(value, (columnWidth-2*cellPadding)/10)
			rowHeight = max(rowHeight, 28+lineHeight*len(cells[j]))
		}
		color, nameColor := "#ffffff", "#142826"
		if i%2 == 1 {
			color = "#f4f8f5"
		}
		if row.Highlight {
			color, nameColor = highlightBand, highlightAccent
		}
		writeBand(y, rowHeight, color)
		if row.Highlight {
			fmt.Fprintf(&contents, `<rect x="%d" y="%d" width="4" height="%d" fill="%s"/>`, margin, y, rowHeight, highlightAccent)
		}
		icon, err := placeComparisonIcon(icons[i].SVG, i, margin+cellPadding, y+(rowHeight-iconSize)/2, iconSize)
		if err != nil {
			return Result{}, fmt.Errorf("embed comparison icon for %q: %w", row.Subject, err)
		}
		contents.Write(icon)
		writeLines(name, margin+2*cellPadding+iconSize, y+(rowHeight-len(name)*lineHeight)/2+16, 16, 700, nameColor)
		for j, cell := range cells {
			writeLines(cell, margin+subjectWidth+j*columnWidth+cellPadding, y+(rowHeight-len(cell)*lineHeight)/2+16, 16, 400, "#263a37")
		}
		y += rowHeight
	}

	return comparisonResult(req, comparison, icons, width, max(req.Height, y+margin), contents.String()), nil
}

func comparisonResult(req Request, comparison Comparison, icons []Result, width, height int, contents string) Result {
	alt := []string{req.Title}
	iconPrompts := []string{strings.TrimSpace(req.Prompt + "\n\n" + req.DesignBrief)}
	for i, row := range comparison.Rows {
		facts := make([]string, len(row.Values))
		for j, value := range row.Values {
			facts[j] = comparison.Columns[j] + ": " + value
		}
		alt = append(alt, row.Subject+" — "+strings.Join(facts, ", "))
		prompt := icons[i].Prompt
		if prompt == "" {
			prompt = row.IconPrompt
		}
		iconPrompts = append(iconPrompts, row.Subject+": "+prompt)
	}

	altText := strings.Join(alt, ". ")
	var out strings.Builder
	fmt.Fprintf(&out, `<svg xmlns="http://www.w3.org/2000/svg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-labelledby="comparison-title comparison-desc">`, width, height, width, height)
	fmt.Fprintf(&out, `<title id="comparison-title">%s</title><desc id="comparison-desc">%s</desc>`, esc(req.Title), esc(altText))
	out.WriteString(`<rect width="100%" height="100%" rx="12" fill="#f9faf7"/><g font-family="system-ui, sans-serif">`)
	out.WriteString(contents)
	out.WriteString(`</g></svg>`)
	sources := make([]string, 0, len(req.Findings))
	for _, finding := range req.Findings {
		sources = append(sources, finding.URL)
	}
	return Result{
		SVG: []byte(out.String()), Name: slug(req.Title) + ".svg", Width: width, Height: height,
		Alt: altText, Sources: sources, Prompt: strings.Join(iconPrompts, "\n"), Comparison: &comparison,
	}
}

func comparisonLines(text string, limit int) []string {
	remaining := []rune(strings.Join(strings.Fields(text), " "))
	var lines []string
	for len(remaining) > limit {
		end := limit
		for end > 0 && remaining[end] != ' ' {
			end--
		}
		if end == 0 {
			end = limit
		}
		lines = append(lines, string(remaining[:end]))
		remaining = []rune(strings.TrimSpace(string(remaining[end:])))
	}
	if len(remaining) > 0 {
		lines = append(lines, string(remaining))
	}
	return lines
}
