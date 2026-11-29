// Package geocode turns street addresses into coordinates so map pins land on the
// real building instead of on a model's guess.
package geocode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Point is a WGS84 position.
type Point struct {
	Lat, Lon float64
}

// ErrNotFound means the address matched no place.
var ErrNotFound = errors.New("geocode: address not found")

// Geocoder resolves a free-form address ("Weserstraße 166, 12045 Berlin").
type Geocoder interface {
	Geocode(ctx context.Context, address string) (Point, error)
}

// DefaultNominatimURL is OpenStreetMap's public Nominatim instance.
const DefaultNominatimURL = "https://nominatim.openstreetmap.org"

// Nominatim queries a Nominatim server. The public instance allows at most one request
// per second from an identified client, so requests are serialized and spaced, and every
// answer (including misses) is cached in a bounded, oldest-first-evicted cache.
type Nominatim struct {
	BaseURL   string
	UserAgent string
	Client    *http.Client
	Interval  time.Duration // minimum gap between requests; default 1.1 s

	mu    sync.Mutex
	last  time.Time
	cache map[string]cached
	order []string // cache keys, oldest first, for eviction
}

const (
	// maxCacheEntries caps the number of retained answers (hits and misses).
	maxCacheEntries = 4096
	// maxAddressLen caps the normalized address length accepted for lookup.
	maxAddressLen = 512
)

type cached struct {
	p   Point
	err error
}

// NewNominatim returns a client for baseURL (DefaultNominatimURL when empty).
func NewNominatim(baseURL string) *Nominatim {
	if baseURL == "" {
		baseURL = DefaultNominatimURL
	}
	return &Nominatim{
		BaseURL:   strings.TrimRight(baseURL, "/"),
		UserAgent: "discussion-canvas/1.0 (map infographics)",
		Client:    &http.Client{Timeout: 10 * time.Second},
		Interval:  1100 * time.Millisecond,
	}
}

func (n *Nominatim) Geocode(ctx context.Context, address string) (Point, error) {
	key := strings.ToLower(strings.Join(strings.Fields(address), " "))
	if key == "" || len(key) > maxAddressLen {
		// Empty or implausibly long: no real street address, so neither query
		// the upstream service nor retain the string in memory.
		return Point{}, ErrNotFound
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if c, ok := n.cache[key]; ok {
		return c.p, c.err
	}
	if wait := n.Interval - time.Since(n.last); wait > 0 {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return Point{}, ctx.Err()
		}
	}
	p, err := n.lookup(ctx, address)
	n.last = time.Now()
	if err == nil || errors.Is(err, ErrNotFound) {
		if n.cache == nil {
			n.cache = make(map[string]cached)
		}
		if _, exists := n.cache[key]; !exists {
			// Bound the process-wide cache: evict the oldest entry (FIFO) when full.
			for len(n.order) >= maxCacheEntries {
				delete(n.cache, n.order[0])
				n.order[0] = ""
				n.order = n.order[1:]
			}
			n.order = append(n.order, key)
		}
		n.cache[key] = cached{p, err}
	}
	return p, err
}

func (n *Nominatim) lookup(ctx context.Context, address string) (Point, error) {
	q := url.Values{"q": {address}, "format": {"jsonv2"}, "limit": {"1"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.BaseURL+"/search?"+q.Encode(), nil)
	if err != nil {
		return Point{}, fmt.Errorf("geocode: build request: %w", err)
	}
	req.Header.Set("User-Agent", n.UserAgent)
	req.Header.Set("Accept", "application/json")
	resp, err := n.Client.Do(req)
	if err != nil {
		return Point{}, fmt.Errorf("geocode: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return Point{}, fmt.Errorf("geocode: nominatim status %d", resp.StatusCode)
	}
	var hits []struct {
		Lat string `json:"lat"`
		Lon string `json:"lon"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&hits); err != nil {
		return Point{}, fmt.Errorf("geocode: decode: %w", err)
	}
	if len(hits) == 0 {
		return Point{}, ErrNotFound
	}
	lat, err1 := strconv.ParseFloat(hits[0].Lat, 64)
	lon, err2 := strconv.ParseFloat(hits[0].Lon, 64)
	if err1 != nil || err2 != nil {
		return Point{}, fmt.Errorf("geocode: bad coordinates %q, %q", hits[0].Lat, hits[0].Lon)
	}
	return Point{lat, lon}, nil
}

// Mock answers from a fixed table, for tests and offline use.
type Mock map[string]Point

func (m Mock) Geocode(_ context.Context, address string) (Point, error) {
	if p, ok := m[address]; ok {
		return p, nil
	}
	return Point{}, ErrNotFound
}
