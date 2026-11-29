package agent

import (
	"strings"
	"time"
	"unicode"
)

// How a transcript line ends. Gradium punctuates its output ("dog.", "kids?"),
// so a line without end punctuation is usually a sentence cut by a pause.
type lineEnd int

const (
	endNone      lineEnd = iota // unfinished: wait longer for the rest
	endStatement                // . or !
	endQuestion                 // ? — answer sooner
)

// earlyTurnTools are the tools an early (long speech) turn may use: research
// and reading. research/read_url with a topic title may create the topic.
var earlyTurnTools = map[string]bool{
	"research": true, "read_url": true, "get_topic_context": true, "list_topics": true,
	"get_canvas_state": true, "get_viz": true,
}

// liveSpeechFresh is how recent a partial must be to count as "still speaking"
// when a turn starts.
const liveSpeechFresh = 1500 * time.Millisecond

func sentenceEnd(text string) lineEnd {
	t := strings.TrimRightFunc(text, func(r rune) bool {
		return unicode.IsSpace(r) || strings.ContainsRune(`"'”’)]`, r)
	})
	switch {
	case strings.HasSuffix(t, "?"):
		return endQuestion
	case strings.HasSuffix(t, "."), strings.HasSuffix(t, "!"), strings.HasSuffix(t, "…"):
		return endStatement
	}
	return endNone
}

// fillerWords are backchannel words that carry no content on their own.
// "yes" and "no" are left out: they can answer something.
var fillerWords = map[string]bool{
	"yeah": true, "yep": true, "yup": true, "ok": true, "okay": true, "alright": true, "right": true,
	"sure": true, "cool": true, "nice": true, "great": true, "wow": true, "oh": true, "ah": true,
	"uh": true, "um": true, "uhm": true, "erm": true, "hmm": true, "hm": true, "mm": true, "mhm": true,
	"huh": true, "so": true, "well": true, "mm-hmm": true, "uh-huh": true, "i": true, "see": true,
	"got": true, "it": true, "thanks": true, "thank": true, "you": true, "and": true,
}

// isFiller reports whether a line is only backchannel ("yeah.", "okay, got it",
// "mm-hmm"): not worth an agent turn on its own.
func isFiller(text string) bool {
	words := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(unicode.IsLetter(r) || r == '-' || r == '\'')
	})
	if len(words) == 0 || len(words) > 4 {
		return len(words) == 0
	}
	for _, w := range words {
		if !fillerWords[strings.Trim(w, "-'")] {
			return false
		}
	}
	return true
}
