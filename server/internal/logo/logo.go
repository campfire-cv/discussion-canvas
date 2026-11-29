// Package logo fetches real brand marks (Simple Icons) so an infographic shows a
// product's actual logo instead of an illustrator's guess at it.
package logo

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// DefaultSimpleIconsURL serves each Simple Icons logo in its brand colour at /{slug}.
const DefaultSimpleIconsURL = "https://cdn.simpleicons.org"

// ErrNotFound means no logo exists for the slug.
var ErrNotFound = errors.New("logo: not found")

// Source returns a brand's logo as SVG bytes.
type Source interface {
	Logo(ctx context.Context, slug string) ([]byte, error)
}

// slugPattern is a Simple Icons slug: lowercase letters, digits and underscores.
var slugPattern = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

// NormalizeSlug lowercases s and returns it when it is a well-formed slug, else "".
func NormalizeSlug(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if !slugPattern.MatchString(s) {
		return ""
	}
	return s
}

// SimpleIcons fetches logos from a Simple Icons CDN. Every answer, misses
// included, is cached for the life of the process.
type SimpleIcons struct {
	BaseURL string
	Client  *http.Client

	mu    sync.Mutex
	cache map[string]entry
}

type entry struct {
	svg []byte
	err error
}

// NewSimpleIcons returns a client for baseURL (DefaultSimpleIconsURL when empty).
func NewSimpleIcons(baseURL string) *SimpleIcons {
	if baseURL == "" {
		baseURL = DefaultSimpleIconsURL
	}
	return &SimpleIcons{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Client:  &http.Client{Timeout: 10 * time.Second},
	}
}

// maxLogoBytes bounds one logo download; Simple Icons logos are a few KB.
const maxLogoBytes = 256 << 10

func (s *SimpleIcons) Logo(ctx context.Context, slug string) ([]byte, error) {
	slug = NormalizeSlug(slug)
	if slug == "" {
		return nil, fmt.Errorf("%w: invalid slug", ErrNotFound)
	}
	s.mu.Lock()
	if e, ok := s.cache[slug]; ok {
		s.mu.Unlock()
		return e.svg, e.err
	}
	s.mu.Unlock()

	svg, err := s.fetch(ctx, slug)
	if ctx.Err() != nil {
		return nil, err // don't cache a cancelled lookup
	}
	var transient bool
	if err != nil && !errors.Is(err, ErrNotFound) {
		transient = true
	}
	if !transient {
		s.mu.Lock()
		if s.cache == nil {
			s.cache = map[string]entry{}
		}
		s.cache[slug] = entry{svg: svg, err: err}
		s.mu.Unlock()
	}
	return svg, err
}

func (s *SimpleIcons) fetch(ctx context.Context, slug string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.BaseURL+"/"+url.PathEscape(slug), nil)
	if err != nil {
		return nil, fmt.Errorf("logo: %w", err)
	}
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("logo: fetch %q: %w", slug, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("%w: %q", ErrNotFound, slug)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("logo: fetch %q: status %d", slug, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxLogoBytes+1))
	if err != nil {
		return nil, fmt.Errorf("logo: read %q: %w", slug, err)
	}
	if len(body) > maxLogoBytes || !bytes.Contains(body, []byte("<svg")) {
		return nil, fmt.Errorf("logo: %q: not an svg", slug)
	}
	return Pad(body), nil
}

// iconViewBox is the square canvas every Simple Icons logo is drawn on.
var iconViewBox = regexp.MustCompile(`viewBox="0 0 24 24"`)

// Pad gives a 24×24 Simple Icons mark a quarter of breathing room on each side and
// an explicit size, so it sits in an illustration slot like a centred subject
// rather than filling it edge to edge.
func Pad(svg []byte) []byte {
	loc := iconViewBox.FindIndex(svg)
	if loc == nil {
		return svg
	}
	out := make([]byte, 0, len(svg)+48)
	out = append(out, svg[:loc[0]]...)
	out = append(out, `viewBox="-6 -6 36 36" width="360" height="360"`...)
	return append(out, svg[loc[1]:]...)
}
