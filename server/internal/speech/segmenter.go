package speech

import (
	"math"
	"strings"
)

// segmenter groups Gradium word events into utterance segments.
//
// Gradium emits one word per "text" message (followed by "end_text" with its
// stop time) about 1 s after the word ends, and a VAD "step" every 80 ms in
// audio time. Observed against the live API:
//   - a word's start_s is the previous word's stop, so it swallows any silence
//     before it ("which" after a 1.7 s pause reads 1.12–2.88 s);
//   - the 0.5 s-horizon VAD crosses 0.75 about 0.3 s after speech stops.
//
// So: an utterance ends when the VAD flips from speaking to paused at audio
// time T. The words for audio before T are still in flight, so the segment is
// finalised once steps reach T + lag, taking every word that stopped by T.
// Later words begin the next segment. A segment's start is the VAD speech
// onset inside its first word, which corrects the swallowed silence.
//
// It is pure (no I/O, no wall clock), so it is driven directly in tests.
type segmenter struct {
	horizon   float64
	threshold float64
	lag       float64 // seconds to wait after a pause before finalising
	newID     func() string
	offsetMs  int64 // added to segment times (stream offset + earlier connections)

	words    []word
	id       string
	speaking bool
	cutoffs  []float64 // pause times waiting to be finalised, ascending
	onsets   []float64 // speech onsets (audio time) not yet before a finalised segment
}

// speakingBelow is the inactivity probability under which the speaker counts
// as talking again; the gap to the pause threshold stops the detector from
// flickering on borderline readings.
const speakingBelow = 0.5

type word struct {
	text        string
	start, stop float64
	ended       bool // end_text received, so stop is known
}

// finalizeMarginS is added to the model's reported text delay before an
// utterance is closed, to absorb words whose end is only known once the next
// one starts.
const finalizeMarginS = 0.4

func newSegmenter(opts StreamOptions, ready Message, newID func() string, offsetMs int64) *segmenter {
	lag := 0.8 // Gradium's default model: 10 frames × 80 ms
	if ready.DelayInFrames > 0 && ready.FrameSize > 0 && ready.SampleRate > 0 {
		lag = float64(ready.DelayInFrames*ready.FrameSize) / float64(ready.SampleRate)
	}
	return &segmenter{
		horizon:   opts.PauseHorizonS,
		threshold: opts.PauseThreshold,
		lag:       lag + finalizeMarginS,
		newID:     newID,
		offsetMs:  offsetMs,
	}
}

// on consumes one server message and returns the segments it produces.
func (s *segmenter) on(m Message) []Segment {
	switch m.Type {
	case "text":
		if s.id == "" {
			s.id = s.newID()
		}
		s.words = append(s.words, word{text: m.Text, start: m.StartS, stop: m.StartS})
		return []Segment{s.segment(s.words, false)}
	case "end_text":
		if n := len(s.words); n > 0 {
			s.words[n-1].stop = m.StopS
			s.words[n-1].ended = true
		}
	case "step":
		t := m.TotalDurationS
		if p, ok := m.Inactivity(s.horizon); ok {
			switch {
			case p < speakingBelow && !s.speaking:
				s.speaking = true
				s.onsets = append(s.onsets, t)
			case p > s.threshold && s.speaking:
				s.speaking = false
				s.cutoffs = append(s.cutoffs, t)
			}
		}
		var out []Segment
		for len(s.cutoffs) > 0 && t >= s.cutoffs[0]+s.lag {
			out = append(out, s.finalize(s.cutoffs[0])...)
			s.cutoffs = s.cutoffs[1:]
		}
		return out
	case "end_of_stream":
		return s.flush()
	}
	return nil
}

// flush finalises everything still pending (end of stream or connection loss).
func (s *segmenter) flush() []Segment {
	s.cutoffs = nil
	return s.finalize(math.Inf(1))
}

// finalize closes the current segment with the words that stopped by cutoff,
// and returns the final plus, if words remain, a partial for the next.
func (s *segmenter) finalize(cutoff float64) []Segment {
	n := 0
	all := math.IsInf(cutoff, 1)
	for n < len(s.words) && (all || s.words[n].ended && s.words[n].stop <= cutoff) {
		n++
	}
	if n == 0 {
		return nil
	}
	out := []Segment{s.segment(s.words[:n], true)}
	end := s.words[n-1].stop
	s.words = append([]word(nil), s.words[n:]...)
	for len(s.onsets) > 0 && s.onsets[0] <= end {
		s.onsets = s.onsets[1:]
	}
	s.id = ""
	if len(s.words) > 0 {
		s.id = s.newID()
		out = append(out, s.segment(s.words, false))
	}
	return out
}

func (s *segmenter) segment(ws []word, final bool) Segment {
	parts := make([]string, 0, len(ws))
	for _, w := range ws {
		if t := strings.TrimSpace(w.text); t != "" {
			parts = append(parts, t)
		}
	}
	first, last := ws[0], ws[len(ws)-1]
	start := first.start
	for _, o := range s.onsets { // latest onset inside the first word
		if o > first.start && o <= max(first.stop, first.start) {
			start = o
		}
	}
	return Segment{
		ID:      s.id,
		Text:    strings.Join(parts, " "),
		StartMs: s.offsetMs + secToMs(start),
		EndMs:   s.offsetMs + secToMs(max(last.stop, last.start)),
		Final:   final,
	}
}

func secToMs(s float64) int64 { return int64(math.Round(s * 1000)) }
