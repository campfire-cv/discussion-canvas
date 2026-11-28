// Package htmlsafe sanitizes LLM-generated HTML page fragments for Discussion Canvas,
// guarantees a single root <div> element, and binds <img> slots to pre-allocated
// session asset URLs.
package htmlsafe

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const (
	// DefaultMaxBytes caps sanitized HTML fragment size.
	DefaultMaxBytes = 256 * 1024
)

var (
	ErrEmpty    = errors.New("htmlsafe: empty html")
	ErrTooLarge = errors.New("htmlsafe: html exceeds size limit")
)

// ImageBinding describes one pre-allocated session image slot referenced inside the HTML.
type ImageBinding struct {
	ID         string
	AssetID    string
	ContentURL string
	Alt        string
	Status     string // "generating" | "ready" | "failed"
	Width      int
	Height     int
}

// allowedElements is the strict allowlist of semantic HTML elements permitted inside a page <div>.
// Scripts, styles, forms, iframes, objects, embeds, and raw inline <svg> are intentionally excluded
// (all drawings/icons must come from F13 as <img> assets).
var allowedElements = map[string]bool{
	"div": true, "header": true, "footer": true, "section": true, "article": true,
	"aside": true, "main": true, "nav": true, "figure": true, "figcaption": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
	"p": true, "span": true, "strong": true, "em": true, "b": true, "i": true,
	"u": true, "s": true, "small": true, "mark": true, "code": true, "pre": true,
	"br": true, "hr": true,
	"ul": true, "ol": true, "li": true, "dl": true, "dt": true, "dd": true,
	"table": true, "thead": true, "tbody": true, "tfoot": true, "tr": true,
	"th": true, "td": true, "caption": true,
	"blockquote": true, "time": true, "progress": true, "meter": true,
	"img": true,
}

// dropSubtreeElements have their entire subtree discarded (including text children).
var dropSubtreeElements = map[string]bool{
	"script": true, "style": true, "iframe": true, "object": true, "embed": true,
	"applet": true, "svg": true, "math": true, "template": true, "noscript": true,
	"canvas": true, "form": true, "textarea": true, "select": true, "option": true,
	"head": true, "title": true, "link": true, "meta": true, "base": true,
}

var allowedGlobalAttrs = map[string]bool{
	"class": true, "id": true, "role": true, "title": true, "lang": true, "dir": true,
}

var allowedTagAttrs = map[string]map[string]bool{
	"th":       {"colspan": true, "rowspan": true, "scope": true},
	"td":       {"colspan": true, "rowspan": true},
	"time":     {"datetime": true},
	"progress": {"value": true, "max": true},
	"meter":    {"value": true, "min": true, "max": true, "low": true, "high": true, "optimum": true},
	"ol":       {"start": true, "reversed": true},
}

// SanitizeAndBind parses rawHTML, strips unsafe tags and attributes, binds each <img>
// referencing a declared slot to its pre-allocated asset URL/metadata, ensures a single
// root <div>, and returns the sanitized HTML along with the ordered list of bound image IDs.
func SanitizeAndBind(rawHTML string, images []ImageBinding) (string, []string, error) {
	if int64(len(rawHTML)) > DefaultMaxBytes {
		return "", nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, len(rawHTML))
	}
	trimmed := strings.TrimSpace(rawHTML)
	if trimmed == "" {
		return "", nil, ErrEmpty
	}

	bodyCtx := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(trimmed), bodyCtx)
	if err != nil {
		return "", nil, fmt.Errorf("htmlsafe: parse fragment: %w", err)
	}

	byID := make(map[string]ImageBinding, len(images))
	for _, img := range images {
		if id := strings.TrimSpace(img.ID); id != "" {
			byID[id] = img
		}
	}

	var boundOrder []string
	boundSeen := map[string]bool{}
	recordBound := func(id string) {
		if !boundSeen[id] {
			boundSeen[id] = true
			boundOrder = append(boundOrder, id)
		}
	}

	cleaned := make([]*html.Node, 0, len(nodes))
	for _, n := range nodes {
		for _, c := range sanitizeNode(n, byID, recordBound) {
			if c.Type == html.TextNode && strings.TrimSpace(c.Data) == "" {
				continue
			}
			cleaned = append(cleaned, c)
		}
	}
	if len(cleaned) == 0 {
		return "", nil, ErrEmpty
	}

	var root *html.Node
	if len(cleaned) == 1 && cleaned[0].Type == html.ElementNode && cleaned[0].Data == "div" {
		root = cleaned[0]
		ensureClass(root, "dc-page")
	} else {
		root = &html.Node{
			Type:     html.ElementNode,
			DataAtom: atom.Div,
			Data:     "div",
			Attr:     []html.Attribute{{Key: "class", Val: "dc-page"}},
		}
		for _, c := range cleaned {
			root.AppendChild(c)
		}
	}

	var out bytes.Buffer
	if err := html.Render(&out, root); err != nil {
		return "", nil, fmt.Errorf("htmlsafe: render: %w", err)
	}
	if int64(out.Len()) > DefaultMaxBytes {
		return "", nil, fmt.Errorf("%w: %d bytes", ErrTooLarge, out.Len())
	}
	return out.String(), boundOrder, nil
}

// UpdateImageStatus updates data-status (and optional width/height) on every
// <img data-image-id="imageID"> element inside an already-sanitized HTML fragment.
func UpdateImageStatus(sanitizedHTML, imageID, status string, width, height int) (string, error) {
	if strings.TrimSpace(sanitizedHTML) == "" {
		return "", ErrEmpty
	}
	bodyCtx := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	nodes, err := html.ParseFragment(strings.NewReader(sanitizedHTML), bodyCtx)
	if err != nil {
		return "", fmt.Errorf("htmlsafe: parse: %w", err)
	}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "img" && getAttr(n, "data-image-id") == imageID {
			setAttr(n, "data-status", status)
			if width > 0 {
				setAttr(n, "width", strconv.Itoa(width))
			}
			if height > 0 {
				setAttr(n, "height", strconv.Itoa(height))
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, n := range nodes {
		walk(n)
	}
	var out bytes.Buffer
	for _, n := range nodes {
		if err := html.Render(&out, n); err != nil {
			return "", fmt.Errorf("htmlsafe: render: %w", err)
		}
	}
	return out.String(), nil
}

func sanitizeNode(n *html.Node, byID map[string]ImageBinding, recordBound func(string)) []*html.Node {
	switch n.Type {
	case html.TextNode:
		return []*html.Node{{Type: html.TextNode, Data: n.Data}}
	case html.ElementNode:
		tag := strings.ToLower(n.Data)
		if dropSubtreeElements[tag] {
			return nil
		}
		if tag == "img" {
			imgNode := sanitizeImg(n, byID, recordBound)
			if imgNode == nil {
				return nil
			}
			return []*html.Node{imgNode}
		}
		if !allowedElements[tag] {
			// Unwrap unknown non-dangerous containers, keeping safe children.
			var promoted []*html.Node
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				promoted = append(promoted, sanitizeNode(c, byID, recordBound)...)
			}
			return promoted
		}
		clone := &html.Node{
			Type:     html.ElementNode,
			DataAtom: n.DataAtom,
			Data:     tag,
			Attr:     sanitizeAttrs(tag, n.Attr),
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			for _, sc := range sanitizeNode(c, byID, recordBound) {
				clone.AppendChild(sc)
			}
		}
		return []*html.Node{clone}
	default:
		// Drop comments, doctypes, etc.
		return nil
	}
}

func sanitizeImg(n *html.Node, byID map[string]ImageBinding, recordBound func(string)) *html.Node {
	id := resolveImageSlotID(n)
	if id == "" {
		return nil
	}
	binding, ok := byID[id]
	if !ok || strings.TrimSpace(binding.ContentURL) == "" {
		return nil
	}
	recordBound(binding.ID)

	status := binding.Status
	if status == "" {
		status = "generating"
	}
	alt := strings.TrimSpace(getAttr(n, "alt"))
	if alt == "" {
		alt = binding.Alt
	}

	cls := strings.TrimSpace(getAttr(n, "class"))
	attrs := []html.Attribute{
		{Key: "class", Val: addClass(cls, "dc-img")},
		{Key: "data-image-id", Val: binding.ID},
		{Key: "data-asset-id", Val: binding.AssetID},
		{Key: "data-status", Val: status},
		{Key: "src", Val: binding.ContentURL},
		{Key: "alt", Val: alt},
	}
	if binding.Width > 0 {
		attrs = append(attrs, html.Attribute{Key: "width", Val: strconv.Itoa(binding.Width)})
	}
	if binding.Height > 0 {
		attrs = append(attrs, html.Attribute{Key: "height", Val: strconv.Itoa(binding.Height)})
	}
	return &html.Node{
		Type:     html.ElementNode,
		DataAtom: atom.Img,
		Data:     "img",
		Attr:     attrs,
	}
}

// resolveImageSlotID extracts the declared image slot id from an <img> element,
// supporting data-image-id="img_1", data-slot="img_1", or src="image:img_1" / "slot:img_1" / "{{img_1}}".
func resolveImageSlotID(n *html.Node) string {
	for _, key := range []string{"data-image-id", "data-slot", "data-img"} {
		if v := strings.TrimSpace(getAttr(n, key)); v != "" {
			return v
		}
	}
	src := strings.TrimSpace(getAttr(n, "src"))
	for _, prefix := range []string{"image:", "slot:", "asset:", "#"} {
		if strings.HasPrefix(src, prefix) {
			return strings.TrimSpace(strings.TrimPrefix(src, prefix))
		}
	}
	if strings.HasPrefix(src, "{{") && strings.HasSuffix(src, "}}") {
		inner := strings.TrimSpace(src[2 : len(src)-2])
		inner = strings.TrimPrefix(inner, "image:")
		inner = strings.TrimPrefix(inner, "asset:")
		return strings.TrimSpace(inner)
	}
	return ""
}

func sanitizeAttrs(tag string, attrs []html.Attribute) []html.Attribute {
	tagAllowed := allowedTagAttrs[tag]
	out := make([]html.Attribute, 0, len(attrs))
	for _, a := range attrs {
		if a.Namespace != "" {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(a.Key))
		if k == "" || strings.HasPrefix(k, "on") || k == "style" {
			continue
		}
		if allowedGlobalAttrs[k] || tagAllowed[k] || strings.HasPrefix(k, "data-") || strings.HasPrefix(k, "aria-") {
			out = append(out, html.Attribute{Key: k, Val: a.Val})
		}
	}
	return out
}

func getAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func setAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if strings.EqualFold(n.Attr[i].Key, key) {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

func ensureClass(n *html.Node, cls string) {
	setAttr(n, "class", addClass(getAttr(n, "class"), cls))
}

func addClass(existing, cls string) string {
	for _, part := range strings.Fields(existing) {
		if part == cls {
			return existing
		}
	}
	if strings.TrimSpace(existing) == "" {
		return cls
	}
	return cls + " " + strings.TrimSpace(existing)
}
