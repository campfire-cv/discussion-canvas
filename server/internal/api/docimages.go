package api

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"crypto/sha256"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"  // DecodeConfig
	_ "image/jpeg" // DecodeConfig
	"image/png"
	"io"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Limits for pictures taken out of a document.
const (
	maxDocImages      = 12      // per document, in document order
	maxDocImageBytes  = 5 << 20 // per picture
	minDocImageSide   = 48      // smaller ones are bullets, icons, rules
	maxDocImagePixels = 25_000_000

	// Aggregate bounds for the media entries of one .docx, which is a ZIP and
	// so can expand far beyond its compressed size.
	maxDocxCandidates = 4 * maxDocImages // entries decompressed; filtering keeps maxDocImages
	maxDocxTotalBytes = 32 << 20         // decompressed bytes over all entries

	// Bounds on the work done to find the pictures of one PDF.
	maxPDFStreamMarkers   = 20_000 // `stream` markers examined
	maxPDFImageCandidates = 10 * maxDocImages
)

// docImage is one picture found in a document, before it is stored.
type docImage struct {
	data          []byte
	contentType   string // image/png | image/jpeg | image/gif | image/webp
	ext           string // ".png", ...
	width, height int    // 0 when unknown
	label         string
}

var imageTypes = map[string]string{ // extension → content type of pictures we keep
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".webp": "image/webp",
}

func extOf(contentType string) string {
	switch contentType {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	}
	return ""
}

// documentImages returns the pictures in a document worth showing: the file
// itself for an image upload, the media of a .docx, and the JPEG and plain
// RGB/grey bitmaps embedded in a PDF (vector drawings in a PDF are not
// pictures and are not found). Tiny and duplicate pictures are left out.
func documentImages(name, mimeType string, data []byte) []docImage {
	var found []docImage
	switch {
	case strings.HasPrefix(mimeType, "image/"):
		found = []docImage{{data: data, contentType: mimeType, ext: extOf(mimeType), label: "the dropped image itself"}}
	case mimeType == "application/pdf":
		found = pdfImages(data)
	case strings.HasSuffix(strings.ToLower(name), ".docx"):
		found = docxImages(data)
	}

	seen := map[[32]byte]bool{}
	out := make([]docImage, 0, min(len(found), maxDocImages))
	for _, img := range found {
		if len(out) == maxDocImages {
			break
		}
		if len(img.data) == 0 || len(img.data) > maxDocImageBytes || img.ext == "" {
			continue
		}
		if img.width == 0 && img.contentType != "image/webp" {
			cfg, _, err := image.DecodeConfig(bytes.NewReader(img.data))
			if err != nil {
				continue // not a picture we can show
			}
			img.width, img.height = cfg.Width, cfg.Height
		}
		if img.width > 0 && (img.width < minDocImageSide || img.height < minDocImageSide) {
			continue
		}
		sum := sha256.Sum256(img.data)
		if seen[sum] {
			continue
		}
		seen[sum] = true
		out = append(out, img)
	}
	return out
}

// docxImages returns the pictures under word/media/, in name order
// (image1, image2, … is roughly document order).
func docxImages(data []byte) []docImage {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil
	}
	var files []*zip.File
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "word/media/") && imageTypes[strings.ToLower(path.Ext(f.Name))] != "" {
			files = append(files, f)
		}
	}
	slices.SortFunc(files, func(a, b *zip.File) int { return naturalCompare(a.Name, b.Name) })
	var out []docImage
	opened, total := 0, 0 // entries decompressed so far, and the bytes they produced
	for _, f := range files {
		// Bound the work done for one document: the caller keeps at most
		// maxDocImages pictures, so a bounded number of candidates and of
		// decompressed bytes is enough, however many entries the archive has.
		if opened >= maxDocxCandidates || total >= maxDocxTotalBytes {
			break
		}
		if f.UncompressedSize64 > maxDocImageBytes {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			continue
		}
		opened++
		limit := min(int64(maxDocImageBytes)+1, int64(maxDocxTotalBytes-total))
		b, err := io.ReadAll(io.LimitReader(rc, limit))
		rc.Close()
		total += len(b)
		if err != nil || len(b) > maxDocImageBytes {
			continue
		}
		ext := strings.ToLower(path.Ext(f.Name))
		ct := imageTypes[ext]
		out = append(out, docImage{data: b, contentType: ct, ext: extOf(ct), label: path.Base(f.Name)})
	}
	return out
}

// naturalCompare orders "image2" before "image10".
func naturalCompare(a, b string) int {
	na, nb := trailingNumber(a), trailingNumber(b)
	if pa, pb := strings.TrimRight(strings.TrimSuffix(a, path.Ext(a)), "0123456789"), strings.TrimRight(strings.TrimSuffix(b, path.Ext(b)), "0123456789"); pa != pb || na < 0 || nb < 0 {
		return strings.Compare(a, b)
	}
	return na - nb
}

func trailingNumber(s string) int {
	s = strings.TrimSuffix(s, path.Ext(s))
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	n, err := strconv.Atoi(s[i:])
	if err != nil {
		return -1
	}
	return n
}

var (
	pdfStreamRe = regexp.MustCompile(`stream\r?\n`)
	pdfNameRe   = func(key string) *regexp.Regexp {
		return regexp.MustCompile(`/` + key + `\s*(/[A-Za-z0-9]+|\[[^\]]*\])`)
	}
	pdfSubtypeRe = pdfNameRe("Subtype")
	pdfFilterRe  = pdfNameRe("Filter")
	pdfColorRe   = regexp.MustCompile(`/ColorSpace\s*(/[A-Za-z0-9]+|\[[^\]]*\]|\d+\s+\d+\s+R)`)
	pdfRefRe     = regexp.MustCompile(`^(\d+)\s+\d+\s+R$`)
	pdfICCRe     = regexp.MustCompile(`^\[\s*/ICCBased\s+(\d+)\s+\d+\s+R\s*\]$`)
	pdfNRe       = pdfIntRe("N")
	pdfIntRe     = func(key string) *regexp.Regexp { return regexp.MustCompile(`/` + key + `\s+(\d+)(\s+\d+\s+R)?`) }
	pdfWidthRe   = pdfIntRe("Width")
	pdfHeightRe  = pdfIntRe("Height")
	pdfBitsRe    = pdfIntRe("BitsPerComponent")
	pdfPredRe    = pdfIntRe("Predictor")
)

// pdfImages finds image XObjects in a PDF without a full parser: each
// `stream` whose dictionary says /Subtype /Image. JPEGs (/DCTDecode) are
// taken as they are; Flate-compressed 8-bit DeviceRGB/DeviceGray bitmaps are
// re-encoded as PNG. Anything else (JPEG 2000, fax, indexed colour,
// predictors, encrypted files) is skipped.
func pdfImages(data []byte) []docImage {
	var out []docImage
	n := 0
	// The work done for one file is bounded whatever the input looks like:
	// markers are located lazily and never revisited (pos only moves forward),
	// the number of markers examined and of image candidates attempted is
	// capped, and a missing `endstream` ends the scan, since no later marker
	// can have one either. Each byte is then scanned for `endstream` at most once.
	pos, examined, attempts := 0, 0, 0
	for pos < len(data) {
		if len(out) >= 4*maxDocImages || examined >= maxPDFStreamMarkers || attempts >= maxPDFImageCandidates {
			break // enough candidates; filtering keeps maxDocImages
		}
		loc := pdfStreamRe.FindIndex(data[pos:])
		if loc == nil {
			break
		}
		loc[0] += pos
		loc[1] += pos
		pos = loc[1]
		examined++
		dict, ok := pdfDictBefore(data, loc[0])
		if !ok || !strings.Contains(firstMatch(pdfSubtypeRe, dict), "/Image") {
			continue
		}
		attempts++
		end := bytes.Index(data[loc[1]:], []byte("endstream"))
		if end < 0 {
			break // unterminated: no later stream can be terminated either
		}
		body := bytes.TrimRight(data[loc[1]:loc[1]+end], "\r\n")
		pos = loc[1] + end // markers inside this stream's body are not streams
		n++
		label := fmt.Sprintf("image %d in the PDF", n)
		if img, ok := pdfImage(data, dict, body); ok {
			img.label = label
			out = append(out, img)
		}
	}
	return out
}

// pdfDictBefore returns the dictionary `<< … >>` that ends just before pos.
func pdfDictBefore(data []byte, pos int) (string, bool) {
	i := pos - 1
	for i >= 0 && (data[i] == ' ' || data[i] == '\r' || data[i] == '\n' || data[i] == '\t') {
		i--
	}
	if i < 1 || data[i] != '>' || data[i-1] != '>' {
		return "", false
	}
	depth := 0
	for j := i; j > 0 && i-j < 8192; j-- {
		switch {
		case data[j] == '>' && data[j-1] == '>':
			depth++
			j--
		case data[j] == '<' && data[j-1] == '<':
			depth--
			j--
			if depth == 0 {
				return string(data[j : i+1]), true
			}
		}
	}
	return "", false
}

func firstMatch(re *regexp.Regexp, s string) string {
	if m := re.FindStringSubmatch(s); m != nil {
		return m[1]
	}
	return ""
}

func pdfInt(re *regexp.Regexp, dict string) int {
	m := re.FindStringSubmatch(dict)
	if m == nil || m[2] != "" { // missing, or an indirect reference
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

func pdfImage(data []byte, dict string, body []byte) (docImage, bool) {
	filters := strings.Fields(strings.NewReplacer("[", " ", "]", " ", "/", " /").Replace(firstMatch(pdfFilterRe, dict)))
	w, h := pdfInt(pdfWidthRe, dict), pdfInt(pdfHeightRe, dict)
	if w > 0 && h > 0 && w*h > maxDocImagePixels {
		return docImage{}, false
	}
	switch {
	case slices.Equal(filters, []string{"/DCTDecode"}):
		return jpegImage(body, w, h)
	case slices.Equal(filters, []string{"/FlateDecode", "/DCTDecode"}):
		raw, ok := inflate(body, maxDocImageBytes)
		if !ok {
			return docImage{}, false
		}
		return jpegImage(raw, w, h)
	case slices.Equal(filters, []string{"/FlateDecode"}):
		if w == 0 || h == 0 || pdfInt(pdfBitsRe, dict) != 8 || pdfInt(pdfPredRe, dict) > 1 {
			return docImage{}, false
		}
		comps := pdfComponents(data, firstMatch(pdfColorRe, dict), 2)
		if comps != 1 && comps != 3 {
			return docImage{}, false
		}
		raw, ok := inflate(body, w*h*comps)
		if !ok || len(raw) < w*h*comps {
			return docImage{}, false
		}
		var img image.Image
		if comps == 1 {
			img = &image.Gray{Pix: raw[:w*h], Stride: w, Rect: image.Rect(0, 0, w, h)}
		} else {
			rgba := image.NewNRGBA(image.Rect(0, 0, w, h))
			for i := 0; i < w*h; i++ {
				rgba.SetNRGBA(i%w, i/w, color.NRGBA{raw[3*i], raw[3*i+1], raw[3*i+2], 255})
			}
			img = rgba
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			return docImage{}, false
		}
		return docImage{data: buf.Bytes(), contentType: "image/png", ext: ".png", width: w, height: h}, true
	}
	return docImage{}, false
}

// pdfComponents returns how many colour components a colour space has: 3 for
// RGB-like (DeviceRGB, CalRGB, a 3-component ICC profile), 1 for grey ones,
// 0 for anything else (CMYK, indexed, patterns). cs may be a reference to an
// object holding the colour space, followed up to depth times.
func pdfComponents(data []byte, cs string, depth int) int {
	cs = strings.TrimSpace(cs)
	switch {
	case cs == "/DeviceRGB" || strings.HasPrefix(cs, "[/CalRGB") || strings.HasPrefix(cs, "[ /CalRGB"):
		return 3
	case cs == "/DeviceGray" || strings.HasPrefix(cs, "[/CalGray") || strings.HasPrefix(cs, "[ /CalGray"):
		return 1
	}
	if m := pdfICCRe.FindStringSubmatch(cs); m != nil {
		obj := pdfObject(data, m[1])
		if n := pdfInt(pdfNRe, obj); n == 1 || n == 3 {
			return n
		}
		return 0
	}
	if m := pdfRefRe.FindStringSubmatch(cs); m != nil && depth > 0 {
		obj := strings.TrimSpace(pdfObject(data, m[1]))
		if i := strings.IndexAny(obj, "[/"); i >= 0 {
			obj = obj[i:]
			if obj[0] == '[' {
				if j := strings.IndexByte(obj, ']'); j > 0 {
					obj = obj[:j+1]
				}
			} else if f := strings.Fields(obj); len(f) > 0 {
				obj = f[0]
			}
			return pdfComponents(data, obj, depth-1)
		}
	}
	return 0
}

// pdfObject returns the start of object num's body (up to its stream or
// endobj, at most 4 KB), or "".
func pdfObject(data []byte, num string) string {
	re := regexp.MustCompile(`(?:^|[\r\n\s])` + num + `\s+0\s+obj`)
	loc := re.FindIndex(data)
	if loc == nil {
		return ""
	}
	rest := data[loc[1]:min(len(data), loc[1]+4096)]
	for _, stop := range []string{"stream", "endobj"} {
		if i := bytes.Index(rest, []byte(stop)); i >= 0 {
			rest = rest[:i]
		}
	}
	return string(rest)
}

func jpegImage(b []byte, w, h int) (docImage, bool) {
	if len(b) < 4 || b[0] != 0xFF || b[1] != 0xD8 {
		return docImage{}, false // encrypted, or not a JPEG
	}
	return docImage{data: b, contentType: "image/jpeg", ext: ".jpg", width: w, height: h}, true
}

// inflate decompresses zlib data, reading at most limit bytes.
func inflate(b []byte, limit int) ([]byte, bool) {
	zr, err := zlib.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, false
	}
	defer zr.Close()
	out, err := io.ReadAll(io.LimitReader(zr, int64(limit)))
	if err != nil && len(out) < limit {
		return nil, false
	}
	return out, true
}
