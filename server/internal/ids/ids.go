// Package ids generates and validates prefixed URL-safe identifiers matching api/openapi.yaml.
package ids

import (
	"crypto/rand"
	"math/big"
	"regexp"
)

const (
	alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	randLen  = 10
)

var (
	sessionRe = regexp.MustCompile(`^s_[A-Za-z0-9]+$`)
	topicRe   = regexp.MustCompile(`^t_[A-Za-z0-9]+$`)
	vizRe     = regexp.MustCompile(`^v_[A-Za-z0-9]+$`)
	assetRe   = regexp.MustCompile(`^a_[A-Za-z0-9]+$`)
)

func NewSession() string  { return "s_" + randomBase62(randLen) }
func NewTopic() string    { return "t_" + randomBase62(randLen) }
func NewViz() string      { return "v_" + randomBase62(randLen) }
func NewAsset() string    { return "a_" + randomBase62(randLen) }
func NewSegment() string  { return "seg_" + randomBase62(randLen) }
func NewDocument() string { return "d_" + randomBase62(randLen) }

func ValidSession(s string) bool { return sessionRe.MatchString(s) }
func ValidTopic(s string) bool   { return topicRe.MatchString(s) }
func ValidViz(s string) bool     { return vizRe.MatchString(s) }
func ValidAsset(s string) bool   { return assetRe.MatchString(s) }

func randomBase62(n int) string {
	buf := make([]byte, n)
	max := big.NewInt(int64(len(alphabet)))
	for i := range n {
		idx, err := rand.Int(rand.Reader, max)
		if err != nil {
			panic("ids: crypto/rand failed: " + err.Error())
		}
		buf[i] = alphabet[idx.Int64()]
	}
	return string(buf)
}
