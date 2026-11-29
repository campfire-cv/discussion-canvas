package api

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
)

// Session ownership. A caller is identified by a random secret that the server
// issues in an HttpOnly cookie the first time it creates a session. Only the
// SHA-256 of that secret is stored with the session (Session.OwnerHash), so a
// leaked database does not yield usable credentials. A session is readable,
// writable and deletable only by the caller whose secret hashes to its owner.
//
// The cookie is host-only and same-site (the SPA and the API share an origin,
// also behind the dev proxy), so it accompanies fetch, XHR, <img> and
// WebSocket requests without any client-side change.
const (
	ownerCookie       = "dc_owner"
	ownerTokenBytes   = 32
	ownerTokenLen     = 43 // base64url (unpadded) length of ownerTokenBytes
	ownerCookieMaxAge = 365 * 24 * time.Hour
)

func hashOwnerToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// requestOwner returns the owner hash of the caller, or "" when the request
// carries no well-formed owner cookie.
func requestOwner(r *http.Request) string {
	c, err := r.Cookie(ownerCookie)
	if err != nil || len(c.Value) < ownerTokenLen {
		return ""
	}
	return hashOwnerToken(c.Value)
}

// ensureOwner returns the owner hash of the caller, issuing a new owner cookie
// on w when the request does not carry one.
func ensureOwner(w http.ResponseWriter, r *http.Request) (string, error) {
	if h := requestOwner(r); h != "" {
		return h, nil
	}
	buf := make([]byte, ownerTokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	token := base64.RawURLEncoding.EncodeToString(buf)
	http.SetCookie(w, &http.Cookie{
		Name:     ownerCookie,
		Value:    token,
		Path:     "/",
		MaxAge:   int(ownerCookieMaxAge / time.Second),
		HttpOnly: true,
		Secure:   r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https",
		SameSite: http.SameSiteLaxMode,
	})
	return hashOwnerToken(token), nil
}

// ownsSession reports whether the caller is the owner of sess. A session with
// no recorded owner is owned by nobody, so the check fails closed.
func ownsSession(r *http.Request, sess canvas.Session) bool {
	got := requestOwner(r)
	if got == "" || sess.OwnerHash == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(sess.OwnerHash)) == 1
}

// writeSessionNotFound answers for a missing session and for one the caller
// does not own alike, so the response does not reveal which ids exist.
func writeSessionNotFound(w http.ResponseWriter) {
	writeError(w, http.StatusNotFound, "not_found", "session not found")
}
