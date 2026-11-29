package agent

import "testing"

func TestSentenceEnd(t *testing.T) {
	for text, want := range map[string]lineEnd{
		"we should get a dog.":             endStatement,
		"which breeds are good":            endNone,
		"which breeds are good with kids?": endQuestion,
		`he said "wow!" `:                  endStatement,
		"maybe a golden retriever,":        endNone,
	} {
		if got := sentenceEnd(text); got != want {
			t.Errorf("sentenceEnd(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestIsFiller(t *testing.T) {
	for text, want := range map[string]bool{
		"yeah.": true, "Okay, got it.": true, "mm-hmm": true, "uh huh, right": true,
		"yes.": false, "no": false, "draw cats.": false, "okay so what about beagles?": false,
		"okay okay okay okay okay": false, // long: not filler-only by rule
	} {
		if got := isFiller(text); got != want {
			t.Errorf("isFiller(%q) = %v, want %v", text, got, want)
		}
	}
}
