package api

import (
	"archive/zip"
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/ids"
)

// Limits from the uploadDocument operation in api/openapi.yaml.
const (
	maxDocumentBytes     = 15 << 20 // the file itself; Gemini takes ≤ 20 MB inline per request
	maxDocumentTextRunes = 120_000  // extracted text sent to the model; the rest is cut
	maxDocumentNoteRunes = 2000
	maxDocumentNameRunes = 200
	// Uncompressed bytes read from a .docx's document.xml (zip bomb guard).
	maxDocxXMLBytes = 64 << 20
)

// DocumentReader hands a dropped document to a session's agent (*Live).
type DocumentReader interface {
	ReadDocument(eng *canvas.Engine, doc agent.Document)
}

// RegisterDocumentRoutes mounts the document endpoints. engines must be the
// manager the WebSocket handler uses.
func RegisterDocumentRoutes(mux *http.ServeMux, engines *canvas.Manager, reader DocumentReader) {
	h := &documentHandlers{engines: engines, reader: reader}
	mux.HandleFunc("POST /api/sessions/{sessionId}/documents", h.upload)
	mux.HandleFunc("GET /api/sessions/{sessionId}/documents", h.list)
}

type documentHandlers struct {
	engines *canvas.Manager
	reader  DocumentReader
}

// docFormat is how the model gets a format: extracted text, or the file itself.
type docFormat struct {
	mime   string
	native bool                         // sent as an attachment the model reads itself
	text   func([]byte) (string, error) // extractor for non-native formats
}

var plainText = func(b []byte) (string, error) {
	b = bytes.TrimPrefix(b, []byte("\xef\xbb\xbf")) // UTF-8 BOM
	if !utf8.Valid(b) {
		return "", errors.New("the file is not UTF-8 text")
	}
	return string(b), nil
}

// documentFormats maps file extensions to the formats the agent reads.
var documentFormats = map[string]docFormat{
	".txt":      {mime: "text/plain", text: plainText},
	".text":     {mime: "text/plain", text: plainText},
	".md":       {mime: "text/markdown", text: plainText},
	".markdown": {mime: "text/markdown", text: plainText},
	".csv":      {mime: "text/csv", text: plainText},
	".tsv":      {mime: "text/tab-separated-values", text: plainText},
	".json":     {mime: "application/json", text: plainText},
	".html":     {mime: "text/html", text: plainText},
	".htm":      {mime: "text/html", text: plainText},
	".vtt":      {mime: "text/vtt", text: plainText},
	".srt":      {mime: "application/x-subrip", text: plainText},
	".docx":     {mime: "application/vnd.openxmlformats-officedocument.wordprocessingml.document", text: docxText},
	".pdf":      {mime: "application/pdf", native: true},
	".png":      {mime: "image/png", native: true},
	".jpg":      {mime: "image/jpeg", native: true},
	".jpeg":     {mime: "image/jpeg", native: true},
	".webp":     {mime: "image/webp", native: true},
}

// formatByMIME is the fallback when the file name has no known extension.
var formatByMIME = func() map[string]string {
	m := map[string]string{}
	for ext, f := range documentFormats {
		if _, ok := m[f.mime]; !ok || ext == ".txt" || ext == ".md" || ext == ".jpg" || ext == ".html" {
			m[f.mime] = ext
		}
	}
	return m
}()

// upload accepts one file (multipart field `file`, optional `note`), records
// it on the session (status reading, document.updated) and starts the agent's
// document turn: a summary of the document and 2–8 opening slides.
func (h *documentHandlers) upload(w http.ResponseWriter, r *http.Request) {
	eng, err := h.engines.Get(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	if eng.Session().Status == canvas.SessionEnded {
		writeError(w, http.StatusConflict, "session_ended", "session has ended")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxDocumentBytes+(1<<20))
	if err := r.ParseMultipartForm(maxDocumentBytes + (1 << 20)); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the file is larger than %d MB", maxDocumentBytes>>20))
			return
		}
		writeError(w, http.StatusBadRequest, "invalid_request", "expected multipart/form-data with a `file` field")
		return
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()

	file, header, err := r.FormFile("file")
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "missing `file` field")
		return
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxDocumentBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "could not read the file")
		return
	}
	if len(data) > maxDocumentBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the file is larger than %d MB", maxDocumentBytes>>20))
		return
	}
	if len(data) == 0 {
		writeError(w, http.StatusBadRequest, "invalid_request", "the file is empty")
		return
	}
	note := strings.TrimSpace(r.FormValue("note"))
	if utf8.RuneCountInString(note) > maxDocumentNoteRunes {
		writeError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("note is longer than %d characters", maxDocumentNoteRunes))
		return
	}

	name := documentName(header.Filename)
	doc, err := prepareDocument(name, header.Header.Get("Content-Type"), data)
	if err != nil {
		writeError(w, http.StatusUnsupportedMediaType, "unsupported_document", err.Error())
		return
	}
	doc.ID, doc.Note = ids.NewDocument(), note

	stored, err := eng.AddDocument(r.Context(), canvas.DocumentRef{
		ID: doc.ID, Name: name, MimeType: doc.MIMEType, SizeBytes: int64(len(data)), Note: note,
	})
	if err != nil {
		slog.ErrorContext(r.Context(), "add document", "session_id", eng.Session().ID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not add the document")
		return
	}
	h.reader.ReadDocument(eng, doc)
	writeJSON(w, http.StatusAccepted, stored)
}

func (h *documentHandlers) list(w http.ResponseWriter, r *http.Request) {
	eng, err := h.engines.Get(r.Context(), r.PathValue("sessionId"))
	if err != nil {
		writeReadError(w, r, err)
		return
	}
	docs := eng.Documents()
	if docs == nil {
		docs = []canvas.Document{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": docs})
}

// documentName keeps the base name of an uploaded file, without directories,
// control characters or excess length.
func documentName(raw string) string {
	name := path.Base(strings.ReplaceAll(raw, "\\", "/"))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		name = "document"
	}
	if utf8.RuneCountInString(name) > maxDocumentNameRunes {
		name = string([]rune(name)[:maxDocumentNameRunes])
	}
	return name
}

// prepareDocument works out the file's format (by extension, else by the
// part's content type) and turns it into what the model reads.
func prepareDocument(name, contentType string, data []byte) (agent.Document, error) {
	ext := strings.ToLower(path.Ext(name))
	f, ok := documentFormats[ext]
	if !ok {
		mt, _, _ := mime.ParseMediaType(contentType)
		if e, found := formatByMIME[mt]; found {
			f, ok = documentFormats[e], true
		}
	}
	if !ok {
		return agent.Document{}, errors.New("unsupported file type; use PDF, Word (.docx), text, Markdown, CSV, JSON, HTML, subtitles (.vtt/.srt) or an image (PNG, JPEG, WebP)")
	}
	doc := agent.Document{Name: name, MIMEType: f.mime}
	if f.native {
		if sniffed := http.DetectContentType(data); !sniffMatches(f.mime, sniffed) {
			return agent.Document{}, fmt.Errorf("the file does not look like %s", f.mime)
		}
		doc.Data = data
		return doc, nil
	}
	text, err := f.text(data)
	if err != nil {
		return agent.Document{}, err
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return agent.Document{}, errors.New("the document has no text")
	}
	if utf8.RuneCountInString(text) > maxDocumentTextRunes {
		text, doc.Truncated = string([]rune(text)[:maxDocumentTextRunes]), true
	}
	doc.Text = text
	return doc, nil
}

func sniffMatches(want, sniffed string) bool {
	mt, _, _ := mime.ParseMediaType(sniffed)
	return mt == want
}

// docxText extracts the text of a Word document: paragraphs on their own
// lines, tabs and line breaks kept, formatting dropped.
func docxText(data []byte) (string, error) {
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", errors.New("the file is not a valid .docx")
	}
	var body *zip.File
	for _, f := range zr.File {
		if f.Name == "word/document.xml" {
			body = f
			break
		}
	}
	if body == nil {
		return "", errors.New("the .docx has no document body")
	}
	rc, err := body.Open()
	if err != nil {
		return "", errors.New("the file is not a valid .docx")
	}
	defer rc.Close()

	var b strings.Builder
	dec := xml.NewDecoder(io.LimitReader(rc, maxDocxXMLBytes))
	inText := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", errors.New("the .docx body could not be read")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			switch t.Name.Local {
			case "t":
				inText = true
			case "tab":
				b.WriteByte('\t')
			case "br", "cr":
				b.WriteByte('\n')
			}
		case xml.EndElement:
			switch t.Name.Local {
			case "t":
				inText = false
			case "p":
				b.WriteByte('\n')
			}
		case xml.CharData:
			if inText {
				b.Write(t)
			}
		}
		if b.Len() > 4*maxDocumentTextRunes { // plenty; the caller cuts to size
			break
		}
	}
	return b.String(), nil
}
