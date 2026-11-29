// Package api serves HTTP requests for Discussion Canvas.
package api

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

// RegisterVisualizationRoutes registers read-only visualization history and image content routes.
func RegisterVisualizationRoutes(mux *http.ServeMux, st store.Store, assets blob.BlobStore) {
	mux.HandleFunc("GET /api/sessions/{sessionId}/visualizations/{vizId}", func(w http.ResponseWriter, r *http.Request) {
		version := 0
		if r.URL.Query().Has("version") {
			var err error
			version, err = strconv.Atoi(r.URL.Query().Get("version"))
			if err != nil || version < 1 {
				writeError(w, http.StatusBadRequest, "invalid_request", "version must be a positive integer")
				return
			}
		}
		viz, err := st.GetVizVersion(r.Context(), r.PathValue("sessionId"), r.PathValue("vizId"), version)
		if err != nil {
			writeReadError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, viz)
	})
	mux.HandleFunc("GET /api/sessions/{sessionId}/visualizations/{vizId}/versions", func(w http.ResponseWriter, r *http.Request) {
		versions, err := st.ListVizVersions(r.Context(), r.PathValue("sessionId"), r.PathValue("vizId"))
		if err != nil {
			writeReadError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string][]int{"versions": versions})
	})
	mux.HandleFunc("GET /api/sessions/{sessionId}/assets/{assetId}/content", func(w http.ResponseWriter, r *http.Request) {
		// An asset is only served while its session exists: a write that raced
		// a session deletion must not keep the content reachable.
		if _, err := st.GetSession(r.Context(), r.PathValue("sessionId")); err != nil {
			writeReadError(w, r, err)
			return
		}
		asset, err := st.GetAsset(r.Context(), r.PathValue("sessionId"), r.PathValue("assetId"))
		if err != nil {
			writeReadError(w, r, err)
			return
		}
		key := asset.BlobKey
		if key == "" {
			key = blob.AssetKey(asset.SessionID, asset.ID)
		}
		file, _, err := assets.Get(r.Context(), key)
		if err != nil {
			writeReadError(w, r, err)
			return
		}
		defer file.Close()

		contentType := "image/svg+xml"
		switch asset.ContentType {
		case "image/png", "image/jpeg", "image/gif", "image/webp":
			contentType = asset.ContentType
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; img-src data:; sandbox")
		if asset.SHA256 != "" {
			w.Header().Set("ETag", strconv.Quote(asset.SHA256))
		}
		if reader, ok := file.(io.ReadSeeker); ok {
			http.ServeContent(w, r, asset.Name, asset.UpdatedAt, reader)
			return
		}
		_, _ = io.Copy(w, file)
	})
}

func writeReadError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, store.ErrNotFound) || errors.Is(err, blob.ErrNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "resource not found")
		return
	}
	slog.ErrorContext(r.Context(), "read visualization resource", "error", err)
	writeError(w, http.StatusInternalServerError, "internal_error", "could not read resource")
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	writeJSON(w, status, map[string]map[string]string{"error": {"code": code, "message": message}})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
