package api

import (
	"archive/zip"
	"bytes"
	"compress/zlib"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func pngBytes(t *testing.T, w, h int, c color.Color) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for i := 0; i < w*h; i++ {
		img.Set(i%w, i/w, c)
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func jpegBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, w, h)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func docxWithMedia(t *testing.T, media map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("word/document.xml")
	_, _ = w.Write([]byte(`<w:document xmlns:w="x"><w:body><w:p><w:r><w:t>Hi</w:t></w:r></w:p></w:body></w:document>`))
	for name, data := range media {
		w, _ := zw.Create("word/media/" + name)
		_, _ = w.Write(data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// pdfWith builds a minimal PDF holding the given image XObject streams.
func pdfWith(streams ...string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	for i, s := range streams {
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, s)
	}
	b.WriteString("trailer\n<< >>\n%%EOF\n")
	return b.Bytes()
}

func TestDocumentImages(t *testing.T) {
	big := pngBytes(t, 200, 100, color.NRGBA{200, 0, 0, 255})
	other := pngBytes(t, 120, 120, color.NRGBA{0, 0, 200, 255})
	tiny := pngBytes(t, 16, 16, color.Black)
	jpg := jpegBytes(t, 300, 200)

	var rgb bytes.Buffer
	zw := zlib.NewWriter(&rgb)
	_, _ = zw.Write(bytes.Repeat([]byte{10, 200, 30}, 64*64))
	_ = zw.Close()

	pdf := pdfWith(
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 300 /Height 200 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /DCTDecode /Length 9 0 R >>\nstream\n%s\nendstream", jpg),
		fmt.Sprintf("<< /Type /XObject /Subtype /Image /Width 64 /Height 64 /ColorSpace /DeviceRGB /BitsPerComponent 8 /Filter /FlateDecode /Length %d >>\nstream\n%s\nendstream", rgb.Len(), rgb.Bytes()),
		"<< /Type /XObject /Subtype /Image /Width 64 /Height 64 /ColorSpace /DeviceCMYK /BitsPerComponent 8 /Filter /FlateDecode >>\nstream\nxx\nendstream",
		"<< /Type /XObject /Subtype /Form /BBox [0 0 10 10] >>\nstream\n0 0 m 10 10 l S\nendstream",
	)

	tests := []struct {
		name, file, mime string
		data             []byte
		want             []string // content types, in order
		wantLabels       []string
	}{
		{"image upload", "board.png", "image/png", big, []string{"image/png"}, []string{"the dropped image itself"}},
		{"tiny image upload", "dot.png", "image/png", tiny, nil, nil},
		{"docx media in order, deduped, tiny and odd formats dropped", "a.docx", "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
			docxWithMedia(t, map[string][]byte{"image10.png": other, "image2.jpeg": jpg, "image3.png": big, "image4.png": big, "image5.png": tiny, "image6.emf": {1, 2}}),
			[]string{"image/jpeg", "image/png", "image/png"}, []string{"image2.jpeg", "image3.png", "image10.png"}},
		{"pdf jpeg and rgb bitmap", "r.pdf", "application/pdf", pdf, []string{"image/jpeg", "image/png"}, []string{"image 1 in the PDF", "image 2 in the PDF"}},
		{"text has none", "n.txt", "text/plain", []byte("hello"), nil, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := documentImages(tc.file, tc.mime, tc.data)
			if len(got) != len(tc.want) {
				t.Fatalf("got %d images (%+v), want %d", len(got), labels(got), len(tc.want))
			}
			for i, img := range got {
				if img.contentType != tc.want[i] || img.label != tc.wantLabels[i] || img.width == 0 {
					t.Errorf("image %d = %s %q %dx%d, want %s %q", i, img.contentType, img.label, img.width, img.height, tc.want[i], tc.wantLabels[i])
				}
				if img.contentType == "image/png" {
					if _, err := png.Decode(bytes.NewReader(img.data)); err != nil {
						t.Errorf("image %d is not a valid PNG: %v", i, err)
					}
				}
			}
		})
	}
}

func labels(imgs []docImage) []string {
	var out []string
	for _, i := range imgs {
		out = append(out, i.label)
	}
	return out
}

func TestDocumentImagesCapped(t *testing.T) {
	media := map[string][]byte{}
	for i := 0; i < maxDocImages+5; i++ {
		media[fmt.Sprintf("image%d.png", i+1)] = pngBytes(t, 60+i, 60, color.White)
	}
	if got := documentImages("a.docx", "", docxWithMedia(t, media)); len(got) != maxDocImages {
		t.Fatalf("got %d images, want %d", len(got), maxDocImages)
	}
}
