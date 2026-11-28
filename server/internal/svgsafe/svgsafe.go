// Package svgsafe sanitizes untrusted or LLM-generated SVG documents so they
// are safe to store and serve as image/svg+xml assets.
package svgsafe

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
)

// DefaultMaxBytes is the default SVG size cap (2 MiB, matching ASSET_MAX_BYTES).
const DefaultMaxBytes int64 = 2097152

var (
	ErrTooLarge    = errors.New("svgsafe: svg exceeds maximum size")
	ErrInvalidSVG  = errors.New("svgsafe: invalid svg")
	ErrUnsafeInput = errors.New("svgsafe: unsafe xml construct")
)

// Info describes metadata extracted from the sanitized SVG.
type Info struct {
	Width  int
	Height int
	SHA256 string
}

// Sanitize cleans raw SVG bytes using DefaultMaxBytes.
func Sanitize(raw []byte) ([]byte, Info, error) {
	return SanitizeWithLimit(raw, DefaultMaxBytes)
}

// SanitizeWithLimit parses raw as XML, strips unsafe elements and attributes,
// enforces maxBytes on both input and output, and returns the sanitized SVG
// bytes along with extracted dimensions and SHA-256 hex digest.
func SanitizeWithLimit(raw []byte, maxBytes int64) ([]byte, Info, error) {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBytes
	}
	if int64(len(raw)) > maxBytes {
		return nil, Info{}, fmt.Errorf("%w: %d bytes (limit %d)", ErrTooLarge, len(raw), maxBytes)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, Info{}, fmt.Errorf("%w: empty document", ErrInvalidSVG)
	}

	dec := xml.NewDecoder(bytes.NewReader(trimmed))
	dec.Strict = true

	var out bytes.Buffer
	enc := xml.NewEncoder(&out)

	var (
		sawRoot    bool
		rootClosed bool
		depth      int
		skipDepth  int
		width      int
		height     int
	)

	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, Info{}, fmt.Errorf("%w: %v", ErrInvalidSVG, err)
		}

		switch t := tok.(type) {
		case xml.Directive:
			upper := strings.ToUpper(string(t))
			if strings.Contains(upper, "ENTITY") {
				return nil, Info{}, fmt.Errorf("%w: xml entity declarations are forbidden", ErrUnsafeInput)
			}
			// Drop DOCTYPE and other directives.
			continue

		case xml.ProcInst:
			// Drop processing instructions (e.g. <?xml-stylesheet ...?>).
			continue

		case xml.Comment:
			// Drop XML comments.
			continue

		case xml.StartElement:
			if rootClosed {
				return nil, Info{}, fmt.Errorf("%w: multiple root elements", ErrInvalidSVG)
			}
			local := strings.ToLower(t.Name.Local)
			if !sawRoot {
				if local != "svg" {
					return nil, Info{}, fmt.Errorf("%w: root element is <%s>, want <svg>", ErrInvalidSVG, t.Name.Local)
				}
				sawRoot = true
			}
			depth++
			if skipDepth > 0 {
				continue
			}
			if isForbiddenElement(local) {
				skipDepth = depth
				continue
			}

			cleanAttrs, w, h := sanitizeAttrs(t.Attr, depth == 1, local == "image")
			if depth == 1 {
				width, height = w, h
			}

			cleanStart := xml.StartElement{
				Name: xml.Name{Local: t.Name.Local},
				Attr: cleanAttrs,
			}
			if err := enc.EncodeToken(cleanStart); err != nil {
				return nil, Info{}, fmt.Errorf("svgsafe: encode start <%s>: %w", t.Name.Local, err)
			}

		case xml.EndElement:
			if skipDepth > 0 {
				if depth == skipDepth {
					skipDepth = 0
				}
				depth--
				if depth == 0 {
					rootClosed = true
				}
				continue
			}
			cleanEnd := xml.EndElement{Name: xml.Name{Local: t.Name.Local}}
			if err := enc.EncodeToken(cleanEnd); err != nil {
				return nil, Info{}, fmt.Errorf("svgsafe: encode end </%s>: %w", t.Name.Local, err)
			}
			depth--
			if depth == 0 {
				rootClosed = true
			}

		case xml.CharData:
			if skipDepth > 0 {
				continue
			}
			if !sawRoot || rootClosed {
				if len(bytes.TrimSpace(t)) > 0 {
					return nil, Info{}, fmt.Errorf("%w: unexpected text outside <svg>", ErrInvalidSVG)
				}
				continue
			}
			if err := enc.EncodeToken(t.Copy()); err != nil {
				return nil, Info{}, fmt.Errorf("svgsafe: encode chardata: %w", err)
			}
		}
	}

	if !sawRoot || !rootClosed {
		return nil, Info{}, fmt.Errorf("%w: incomplete svg document", ErrInvalidSVG)
	}
	if err := enc.Flush(); err != nil {
		return nil, Info{}, fmt.Errorf("svgsafe: flush: %w", err)
	}

	cleaned := out.Bytes()
	if int64(len(cleaned)) > maxBytes {
		return nil, Info{}, fmt.Errorf("%w: sanitized size %d exceeds limit %d", ErrTooLarge, len(cleaned), maxBytes)
	}

	sum := sha256.Sum256(cleaned)
	return cleaned, Info{
		Width:  width,
		Height: height,
		SHA256: hex.EncodeToString(sum[:]),
	}, nil
}

func isForbiddenElement(localLower string) bool {
	return localLower == "script" || localLower == "foreignobject"
}

func sanitizeAttrs(attrs []xml.Attr, isRoot, isImage bool) ([]xml.Attr, int, int) {
	out := make([]xml.Attr, 0, len(attrs)+1)
	var (
		hasXMLNS bool
		rawW     string
		rawH     string
		rawVB    string
	)

	for _, a := range attrs {
		local := a.Name.Local
		localLower := strings.ToLower(local)

		// Drop event handlers (on*).
		if strings.HasPrefix(localLower, "on") {
			continue
		}

		// Handle xmlns declarations.
		if a.Name.Space == "xmlns" || localLower == "xmlns" {
			if isRoot && localLower == "xmlns" && a.Name.Space == "" {
				hasXMLNS = true
				out = append(out, xml.Attr{
					Name:  xml.Name{Local: "xmlns"},
					Value: "http://www.w3.org/2000/svg",
				})
			}
			// Drop secondary xmlns:* declarations (e.g. xlink) since we normalize xlink:href -> href.
			continue
		}

		// href / xlink:href: only allow local fragment references (#...).
		if localLower == "href" {
			val := strings.TrimSpace(a.Value)
			if !strings.HasPrefix(val, "#") && !(isImage && IsEmbeddedPNG(val)) {
				continue
			}
			out = append(out, xml.Attr{
				Name:  xml.Name{Local: "href"},
				Value: val,
			})
			continue
		}

		if hasDangerousValue(a.Value) {
			continue
		}

		if isRoot {
			switch localLower {
			case "width":
				rawW = a.Value
			case "height":
				rawH = a.Value
			case "viewbox":
				rawVB = a.Value
			}
		}

		out = append(out, xml.Attr{
			Name:  xml.Name{Local: local},
			Value: a.Value,
		})
	}

	if isRoot && !hasXMLNS {
		out = append([]xml.Attr{{
			Name:  xml.Name{Local: "xmlns"},
			Value: "http://www.w3.org/2000/svg",
		}}, out...)
	}

	var w, h int
	if isRoot {
		w, h = parseDimensions(rawW, rawH, rawVB)
	}
	return out, w, h
}

func hasDangerousValue(val string) bool {
	// Strip ASCII whitespace and control characters to defeat obfuscated schemes like "java\tscript:".
	var b strings.Builder
	b.Grow(len(val))
	for i := 0; i < len(val); i++ {
		c := val[i]
		if c <= 0x20 {
			continue
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		b.WriteByte(c)
	}
	norm := b.String()

	if strings.Contains(norm, "javascript:") || strings.Contains(norm, "vbscript:") {
		return true
	}
	if idx := strings.Index(norm, "data:"); idx >= 0 {
		rest := norm[idx:]
		if !strings.HasPrefix(rest, "data:image/png") && !strings.HasPrefix(rest, "data:image/jpeg") {
			return true
		}
	}
	return false
}

func parseDimensions(rawW, rawH, rawVB string) (int, int) {
	w := parseLength(rawW)
	h := parseLength(rawH)
	if w > 0 && h > 0 {
		return w, h
	}
	vbW, vbH := parseViewBox(rawVB)
	if w <= 0 {
		w = vbW
	}
	if h <= 0 {
		h = vbH
	}
	return w, h
}

func parseLength(s string) int {
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, "%") {
		return 0
	}
	s = strings.TrimSuffix(strings.ToLower(s), "px")
	s = strings.TrimSpace(s)
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || f <= 0 || math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return int(math.Round(f))
}

func parseViewBox(vb string) (int, int) {
	vb = strings.ReplaceAll(vb, ",", " ")
	fields := strings.Fields(vb)
	if len(fields) != 4 {
		return 0, 0
	}
	wf, err1 := strconv.ParseFloat(fields[2], 64)
	hf, err2 := strconv.ParseFloat(fields[3], 64)
	if err1 != nil || err2 != nil || wf <= 0 || hf <= 0 {
		return 0, 0
	}
	return int(math.Round(wf)), int(math.Round(hf))
}
