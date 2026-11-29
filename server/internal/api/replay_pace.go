package api

import (
	"regexp"
	"strings"
	"time"
)

// Pacing for replay lines that carry no [+Xs] stamp.
//
// A pasted conversation has no timings in it, and the flat 1.5 s this used to
// give every line was wrong in both directions: a four-word line sat there for
// longer than anyone would take to say it, and a whole paragraph on one line
// went past in the same 1.5 s and was replaced before it could be read. Since
// the canvas shows each committed line as a subtitle, the second was the one
// that hurt — and it also arrives at the agent as one enormous final segment,
// which is nothing like what the live transcriber produces.
//
// So an untimed line is treated as speech: broken into utterance-sized pieces,
// each given the time a person would take to say it. A paste then plays at
// roughly the pace of the conversation it came from, and each subtitle is up
// for as long as its words are being spoken.
const (
	// Time a word takes to say: 450 ms, or about 133 words a minute.
	//
	// Deliberately the unhurried end of conversational speech (which runs
	// ~130–170), because the words are also being read, and read by someone
	// whose eye is on the canvas as much as on the subtitle: at a true middling
	// 150 the pieces were each gone slightly before they had been taken in. The
	// one number sets both the pace of the paste and the time a subtitle holds,
	// so this is the knob to turn if replay still reads fast or starts to drag.
	speechWordTime = 450 * time.Millisecond

	// Floor under a piece's time, so a three-word line still registers — and
	// is not past before the eye has gone to it.
	minSpeechTime = 1500 * time.Millisecond

	// Breath between the pieces of one line, and the longer beat between two
	// lines — a different person starting to talk, or the same one moving on.
	// They also buy a moment's blank between subtitles, which is what stops two
	// pieces in a row reading as one run-on line.
	piecePause = 450 * time.Millisecond
	linePause  = 800 * time.Millisecond

	// Before the first untimed line, so playback does not start mid-word.
	openingPause = 600 * time.Millisecond

	// A piece people can take in at a glance: about two subtitle lines. Both
	// limits matter — fifteen long words overflow the band, and ninety
	// characters of short ones are more words than one breath.
	maxPieceWords = 15
	maxPieceChars = 90
)

// speechTime is how long a person takes to say text — which is also how long
// it is left on screen to be read.
func speechTime(text string) time.Duration {
	words := len(strings.Fields(text))
	if words == 0 {
		return 0
	}
	return max(minSpeechTime, time.Duration(words)*speechWordTime)
}

var (
	// Sentence and clause ends. Both require whitespace after the punctuation,
	// which is what keeps "1.5s" and "e.g." in one piece, and both allow a
	// closing quote or bracket to come first.
	sentenceEnd = regexp.MustCompile(`[.!?…]+["'”’)\]]*\s`)
	clauseEnd   = regexp.MustCompile(`[,;:—–]["'”’)\]]*\s`)
)

// fits reports whether text is small enough to be one piece.
func fits(text string) bool {
	return len(strings.Fields(text)) <= maxPieceWords && len([]rune(text)) <= maxPieceChars
}

// splitSpoken breaks one transcript line into the pieces it would be said in.
//
// It gives way at the strongest boundary that is available: whole sentences
// first, then clauses inside a sentence that is still too long, and only then a
// cut between words — which is where a line with no punctuation at all, the
// usual shape of a pasted wall of text, ends up.
func splitSpoken(text string) []string {
	if fits(text) {
		return []string{text}
	}
	var pieces []string
	for _, sentence := range splitAfter(sentenceEnd, text) {
		if fits(sentence) {
			pieces = append(pieces, sentence)
			continue
		}
		for _, clause := range splitAfter(clauseEnd, sentence) {
			if fits(clause) {
				pieces = append(pieces, clause)
				continue
			}
			pieces = append(pieces, splitWords(clause)...)
		}
	}
	return pack(pieces)
}

// splitAfter cuts text after every match of re, so the punctuation a piece ends
// on stays with it.
func splitAfter(re *regexp.Regexp, text string) []string {
	var parts []string
	rest := text
	for {
		at := re.FindStringIndex(rest)
		if at == nil {
			break
		}
		if part := strings.TrimSpace(rest[:at[1]]); part != "" {
			parts = append(parts, part)
		}
		rest = rest[at[1]:]
	}
	if rest = strings.TrimSpace(rest); rest != "" {
		parts = append(parts, rest)
	}
	return parts
}

// splitWords is the last resort, for a stretch with no punctuation left to give
// way at: as few cuts as the limits allow, placed to leave the pieces the same
// length.
//
// Even pieces rather than pieces filled to the limit, because filling leaves a
// remainder — a seventeen-word clause came out as fifteen words and then "bills
// can apparently be enormous.", so the cut fell mid-phrase and the tail read as
// an afterthought. Halving it lands the cut nearer the middle, which is where a
// sentence with no comma in it is most likely to have a joint.
func splitWords(text string) []string {
	words := strings.Fields(text)
	if len(words) == 0 {
		return nil
	}
	// Both limits set a floor on the number of pieces; take whichever is
	// higher and go up from there until the characters fit as well.
	runes := len([]rune(text))
	least := max(
		(len(words)+maxPieceWords-1)/maxPieceWords,
		(runes+maxPieceChars-1)/maxPieceChars,
		1,
	)
	for pieces := least; pieces < len(words); pieces++ {
		if parts, ok := share(words, pieces); ok {
			return parts
		}
	}
	// A word a piece: there is nothing finer to try, so a single very long word
	// is let through over the character limit.
	parts, _ := share(words, len(words))
	return parts
}

// share cuts words into `pieces` pieces of as near the same length as it can,
// reporting false if one of them still breaks the character limit.
func share(words []string, pieces int) ([]string, bool) {
	total := len(words)
	parts := make([]string, 0, pieces)
	for i := range pieces {
		// The first `total % pieces` pieces carry the odd word each.
		size := total / pieces
		if i < total%pieces {
			size++
		}
		part := strings.Join(words[:size], " ")
		if size > 1 && len([]rune(part)) > maxPieceChars {
			return nil, false
		}
		parts = append(parts, part)
		words = words[size:]
	}
	return parts, true
}

// whole reports whether text ends where a speaker would pause — the test of
// whether a piece is a unit in its own right, as against a fragment left behind
// by a cut between words.
func whole(text string) bool {
	trimmed := []rune(strings.TrimRight(text, `"'”’)]`))
	if len(trimmed) == 0 {
		return false
	}
	switch trimmed[len(trimmed)-1] {
	case '.', ',', ';', ':', '!', '?', '…', '—', '–':
		return true
	}
	return false
}

// pack puts neighbours back together while they still fit, so two short
// sentences share a subtitle instead of flashing past one after the other.
//
// Only a whole unit is packed onto the piece before it. Half of a hard-split
// clause is not one, and gluing it on moved the cut rather than removing it:
// "…getting a dog, and the main thing is that it has" / "to work in a small
// apartment in Berlin," out of a line that read better as the three pieces the
// commas had already found.
func pack(pieces []string) []string {
	var packed []string
	for _, piece := range pieces {
		if len(packed) > 0 && whole(piece) {
			if joined := packed[len(packed)-1] + " " + piece; fits(joined) {
				packed[len(packed)-1] = joined
				continue
			}
		}
		packed = append(packed, piece)
	}
	// A two-word tail of its own reads as a stutter — "and that was it." on
	// screen by itself — so it rides with the piece before it, over the limit.
	if n := len(packed); n > 1 && len(strings.Fields(packed[n-1])) <= 2 {
		packed[n-2] += " " + packed[n-1]
		packed = packed[:n-1]
	}
	return packed
}
