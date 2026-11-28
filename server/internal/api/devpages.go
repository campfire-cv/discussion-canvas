package api

import (
	_ "embed"
	"net/http"
)

//go:embed devmic.html
var devMicPage []byte

// RegisterDevPages mounts developer test pages: GET /dev/mic streams the
// browser microphone into a session through the real REST + WebSocket API.
// Static HTML only (no secrets); disable with DEV_PAGES=false.
func RegisterDevPages(mux *http.ServeMux) {
	mux.HandleFunc("GET /dev/mic", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(devMicPage)
	})
}
