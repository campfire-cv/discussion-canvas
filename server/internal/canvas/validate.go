package canvas

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlsafe"
	"github.com/yoavschneider/discussion-canvas/server/internal/infographic"
)

const (
	maxBarSeries    = 10
	maxBarPoints    = 50
	maxCardItems    = 50
	maxTableColumns = 20
	maxTableRows    = 50
)

// ValidKind reports whether kind is one of the VizKind values in api/openapi.yaml.
func ValidKind(kind string) bool {
	switch kind {
	case KindBar, KindComparisonTable, KindCards, KindTimeline, KindTree, KindNetwork, KindMap, KindScatter, KindSVG, KindHTML, KindInfographic:
		return true
	default:
		return false
	}
}

// ValidateVizData validates kind and data against api/openapi.yaml shapes.
// Error messages are written to be actionable by an LLM fixing a tool call.
func ValidateVizData(kind string, data json.RawMessage) error {
	if !ValidKind(kind) {
		return fmt.Errorf("unknown viz kind %q; expected one of bar, comparison_table, cards, timeline, tree, network, map, scatter, svg, html, infographic", kind)
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return fmt.Errorf("data for %s must be a non-empty JSON object", kind)
	}

	var rawObj map[string]json.RawMessage
	if err := json.Unmarshal(trimmed, &rawObj); err != nil {
		return fmt.Errorf("data for %s is invalid JSON object: %w", kind, err)
	}
	if len(rawObj) == 0 {
		return fmt.Errorf("data for %s must not be an empty JSON object {}", kind)
	}

	switch kind {
	case KindBar:
		return validateBarData(trimmed)
	case KindCards:
		return validateCardsData(trimmed)
	case KindComparisonTable:
		return validateComparisonTableData(trimmed)
	case KindHTML:
		return validateHTMLData(trimmed)
	case KindInfographic:
		return validateInfographicData(trimmed)
	default:
		return nil
	}
}

func validateHTMLData(data json.RawMessage) error {
	var spec struct {
		HTML string `json:"html"`
	}
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("invalid html data: %w", err)
	}
	if strings.TrimSpace(spec.HTML) == "" {
		return fmt.Errorf("html data requires non-empty \"html\" string")
	}
	return nil
}

// SanitizeGenericVizData prepares data supplied through the generic create/update/replace
// mutations for storage. Only kind html needs it: its markup is inserted into the DOM by
// HTML-capable clients, so it must pass the same allowlist sanitizer (htmlsafe) as the
// generate_html pipeline before it is persisted or broadcast. Generic callers have no
// pre-allocated image slots, so <img> elements are dropped. Other kinds are returned as is.
func SanitizeGenericVizData(kind string, data json.RawMessage) (json.RawMessage, error) {
	if kind != KindHTML {
		return data, nil
	}
	if err := ValidateVizData(kind, data); err != nil {
		return nil, err
	}
	var spec struct {
		HTML   string `json:"html"`
		Layout string `json:"layout"`
	}
	if err := json.Unmarshal(bytes.TrimSpace(data), &spec); err != nil {
		return nil, fmt.Errorf("invalid html data: %w", err)
	}
	clean, _, err := htmlsafe.SanitizeAndBind(spec.HTML, nil)
	if err != nil {
		return nil, fmt.Errorf("html data rejected by sanitizer: %w", err)
	}
	out := map[string]any{
		"html":   clean,
		"images": []any{},
	}
	if strings.TrimSpace(spec.Layout) != "" {
		out["layout"] = spec.Layout
	}
	b, err := json.Marshal(out)
	if err != nil {
		return nil, fmt.Errorf("encode html data: %w", err)
	}
	return b, nil
}

func validateInfographicData(data json.RawMessage) error {
	var spec infographic.Data
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("invalid infographic data: %w", err)
	}
	return spec.Validate()
}

type barDataSpec struct {
	Unit       string   `json:"unit"`
	Categories []string `json:"categories"`
	Series     []struct {
		Name   string `json:"name"`
		Points []struct {
			Label string   `json:"label"`
			Value *float64 `json:"value"`
		} `json:"points"`
	} `json:"series"`
}

func validateBarData(data json.RawMessage) error {
	var spec barDataSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("invalid bar data: %w", err)
	}
	if len(spec.Series) == 0 {
		return fmt.Errorf("bar data requires non-empty \"series\" array")
	}
	if len(spec.Series) > maxBarSeries {
		return fmt.Errorf("bar data has %d series; max is %d", len(spec.Series), maxBarSeries)
	}
	for i, s := range spec.Series {
		if strings.TrimSpace(s.Name) == "" {
			return fmt.Errorf("bar series[%d] requires non-empty \"name\"", i)
		}
		if len(s.Points) == 0 {
			return fmt.Errorf("bar series[%d] (%q) requires non-empty \"points\" array", i, s.Name)
		}
		if len(s.Points) > maxBarPoints {
			return fmt.Errorf("bar series[%d] (%q) has %d points; max is %d", i, s.Name, len(s.Points), maxBarPoints)
		}
		for j, p := range s.Points {
			if strings.TrimSpace(p.Label) == "" {
				return fmt.Errorf("bar series[%d].points[%d] requires non-empty \"label\"", i, j)
			}
			if p.Value == nil {
				return fmt.Errorf("bar series[%d].points[%d] (%q) requires numeric \"value\"", i, j, p.Label)
			}
		}
	}
	return nil
}

type cardsDataSpec struct {
	Items []struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		Attributes []struct {
			Label string `json:"label"`
			Value any    `json:"value"`
		} `json:"attributes"`
	} `json:"items"`
}

func validateCardsData(data json.RawMessage) error {
	var spec cardsDataSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("invalid cards data: %w", err)
	}
	if len(spec.Items) == 0 {
		return fmt.Errorf("cards data requires non-empty \"items\" array")
	}
	if len(spec.Items) > maxCardItems {
		return fmt.Errorf("cards data has %d items; max is %d", len(spec.Items), maxCardItems)
	}
	for i, item := range spec.Items {
		if strings.TrimSpace(item.ID) == "" {
			return fmt.Errorf("cards items[%d] requires non-empty \"id\"", i)
		}
		if strings.TrimSpace(item.Title) == "" {
			return fmt.Errorf("cards items[%d] requires non-empty \"title\"", i)
		}
		for j, attr := range item.Attributes {
			if strings.TrimSpace(attr.Label) == "" {
				return fmt.Errorf("cards items[%d].attributes[%d] requires non-empty \"label\"", i, j)
			}
			if attr.Value == nil {
				return fmt.Errorf("cards items[%d].attributes[%d] (%q) requires \"value\"", i, j, attr.Label)
			}
		}
	}
	return nil
}

type comparisonTableSpec struct {
	Columns []struct {
		Key   string `json:"key"`
		Label string `json:"label"`
		Type  string `json:"type"`
	} `json:"columns"`
	Rows []struct {
		ID    string         `json:"id"`
		Cells map[string]any `json:"cells"`
	} `json:"rows"`
}

func validateComparisonTableData(data json.RawMessage) error {
	var spec comparisonTableSpec
	if err := json.Unmarshal(data, &spec); err != nil {
		return fmt.Errorf("invalid comparison_table data: %w", err)
	}
	if len(spec.Columns) == 0 {
		return fmt.Errorf("comparison_table data requires non-empty \"columns\" array")
	}
	if len(spec.Columns) > maxTableColumns {
		return fmt.Errorf("comparison_table has %d columns; max is %d", len(spec.Columns), maxTableColumns)
	}
	for i, col := range spec.Columns {
		if strings.TrimSpace(col.Key) == "" {
			return fmt.Errorf("comparison_table columns[%d] requires non-empty \"key\"", i)
		}
		if strings.TrimSpace(col.Label) == "" {
			return fmt.Errorf("comparison_table columns[%d] requires non-empty \"label\"", i)
		}
		switch col.Type {
		case "", "text", "number", "rating", "boolean":
		default:
			return fmt.Errorf("comparison_table columns[%d] has invalid type %q; expected text, number, rating, or boolean", i, col.Type)
		}
	}
	if len(spec.Rows) == 0 {
		return fmt.Errorf("comparison_table data requires non-empty \"rows\" array")
	}
	if len(spec.Rows) > maxTableRows {
		return fmt.Errorf("comparison_table has %d rows; max is %d", len(spec.Rows), maxTableRows)
	}
	for i, row := range spec.Rows {
		if strings.TrimSpace(row.ID) == "" {
			return fmt.Errorf("comparison_table rows[%d] requires non-empty \"id\"", i)
		}
		if row.Cells == nil {
			return fmt.Errorf("comparison_table rows[%d] requires \"cells\" object", i)
		}
	}
	return nil
}
