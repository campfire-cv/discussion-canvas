package svggen

import (
	"bytes"
	"encoding/xml"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

var iconFragmentURL = regexp.MustCompile(`(?i)url\(\s*["']?#([^\s"')]+)["']?\s*\)`)

// placeComparisonIcon embeds the icon in its own viewport and scopes its local fragment references.
func placeComparisonIcon(raw []byte, index, x, y, size int) ([]byte, error) {
	clean, info, err := svgsafe.Sanitize(raw)
	if err != nil {
		return nil, err
	}
	prefix := fmt.Sprintf("comparison-icon-%d-", index)
	dec := xml.NewDecoder(bytes.NewReader(clean))
	var result bytes.Buffer
	enc := xml.NewEncoder(&result)
	root := true
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		switch el := token.(type) {
		case xml.StartElement:
			// Style blocks apply to the containing SVG as well. Espresso drawings use inline paint.
			if strings.EqualFold(el.Name.Local, "style") {
				if err := dec.Skip(); err != nil {
					return nil, err
				}
				continue
			}
			attrs := make([]xml.Attr, 0, len(el.Attr)+6)
			hasViewBox := false
			for _, a := range el.Attr {
				name := a.Name.Local
				if name == "xmlns" || (root && (name == "x" || name == "y" || name == "width" || name == "height" || name == "preserveAspectRatio")) {
					continue
				}
				hasViewBox = hasViewBox || name == "viewBox"
				value := a.Value
				switch name {
				case "id":
					value = prefix + value
				case "href":
					value = "#" + prefix + strings.TrimPrefix(value, "#")
				case "aria-labelledby", "aria-describedby":
					ids := strings.Fields(value)
					for i, id := range ids {
						ids[i] = prefix + id
					}
					value = strings.Join(ids, " ")
				default:
					value = iconFragmentURL.ReplaceAllString(value, "url(#"+prefix+"${1})")
				}
				attrs = append(attrs, xml.Attr{Name: xml.Name{Local: name}, Value: value})
			}
			if root {
				if !hasViewBox {
					if info.Width <= 0 || info.Height <= 0 {
						return nil, fmt.Errorf("icon is missing dimensions")
					}
					attrs = append(attrs, xml.Attr{Name: xml.Name{Local: "viewBox"}, Value: fmt.Sprintf("0 0 %d %d", info.Width, info.Height)})
				}
				attrs = append(attrs,
					xml.Attr{Name: xml.Name{Local: "x"}, Value: strconv.Itoa(x)},
					xml.Attr{Name: xml.Name{Local: "y"}, Value: strconv.Itoa(y)},
					xml.Attr{Name: xml.Name{Local: "width"}, Value: strconv.Itoa(size)},
					xml.Attr{Name: xml.Name{Local: "height"}, Value: strconv.Itoa(size)},
					xml.Attr{Name: xml.Name{Local: "preserveAspectRatio"}, Value: "xMidYMid meet"},
				)
				root = false
			}
			token = xml.StartElement{Name: xml.Name{Local: el.Name.Local}, Attr: attrs}
		case xml.EndElement:
			token = xml.EndElement{Name: xml.Name{Local: el.Name.Local}}
		}
		if err := enc.EncodeToken(token); err != nil {
			return nil, err
		}
	}
	if err := enc.Flush(); err != nil {
		return nil, err
	}
	return result.Bytes(), nil
}
