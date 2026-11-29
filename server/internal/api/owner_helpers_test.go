package api

import (
	"net/http"
	"os"
	"testing"
)

// Session routes and the WebSocket answer only the session's owner. Tests act
// as one fixed owner: every request through http.DefaultClient (which
// http.Get and websocket.Dial use by default) carries testOwnerToken, and
// sessions seeded straight into a store carry testOwnerHash.
const testOwnerToken = "test-owner-token-0123456789abcdefghijklmnopqrstuvwxyz"

var testOwnerHash = hashOwnerToken(testOwnerToken)

type ownerTransport struct{ next http.RoundTripper }

func (o ownerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if _, err := r.Cookie(ownerCookie); err != nil {
		r.AddCookie(&http.Cookie{Name: ownerCookie, Value: testOwnerToken})
	}
	return o.next.RoundTrip(r)
}

func TestMain(m *testing.M) {
	http.DefaultClient.Transport = ownerTransport{next: http.DefaultTransport}
	os.Exit(m.Run())
}
