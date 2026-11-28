package research

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"
)

// FakeTavilyServer serves POST /search in Tavily's wire format, backed by a
// Searcher (usually *Mock). Point the real Tavily client's base URL at
// URL() to test request encoding, auth and error mapping without the network.
//
//	401 missing/wrong Bearer key · 400 bad JSON / invalid params
//	429 when the backing searcher returns ErrRateLimited
type FakeTavilyServer struct {
	*httptest.Server
	APIKey  string
	Backend Searcher
}

// NewFakeTavilyServer starts a server; call Close when done.
func NewFakeTavilyServer(apiKey string, backend Searcher) *FakeTavilyServer {
	f := &FakeTavilyServer{APIKey: apiKey, Backend: backend}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /search", f.handleSearch)
	f.Server = httptest.NewServer(mux)
	return f
}

func (f *FakeTavilyServer) handleSearch(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	if r.Header.Get("Authorization") != "Bearer "+f.APIKey {
		writeErr(w, http.StatusUnauthorized, "Unauthorized: missing or invalid API key.")
		return
	}
	var body TavilyRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if body.SearchDepth != "" && body.SearchDepth != "basic" && body.SearchDepth != "advanced" {
		writeErr(w, http.StatusBadRequest, "search_depth must be basic or advanced")
		return
	}
	req := SearchRequest{
		Query: body.Query, MaxResults: body.MaxResults, SearchDepth: body.SearchDepth,
		Topic: body.Topic, IncludeAnswer: body.IncludeAnswer,
		IncludeDomains: body.IncludeDomains, ExcludeDomains: body.ExcludeDomains,
	}
	res, err := f.Backend.Search(r.Context(), req)
	switch {
	case errors.Is(err, ErrRateLimited):
		writeErr(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	case errors.Is(err, ErrEmptyQuery), errors.Is(err, ErrInvalidLimit):
		writeErr(w, http.StatusBadRequest, strings.TrimPrefix(err.Error(), "research: "))
		return
	case errors.Is(err, context.Canceled):
		return
	case err != nil:
		writeErr(w, http.StatusInternalServerError, "internal error")
		return
	}
	resp := TavilyResponse{
		Query:        res.Query,
		Answer:       res.Answer,
		Images:       []string{},
		Results:      make([]TavilyResult, 0, len(res.Findings)),
		ResponseTime: time.Since(start).Seconds(),
		RequestID:    "mock-request",
	}
	for _, fd := range res.Findings {
		resp.Results = append(resp.Results, TavilyResult{
			Title: fd.Title, URL: fd.URL, Content: fd.Snippet, Score: fd.Score,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func writeErr(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"detail": map[string]string{"error": msg}})
}
