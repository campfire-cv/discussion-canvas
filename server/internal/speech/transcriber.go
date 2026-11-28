package speech

import "context"

// Transcriber turns a stream of audio into transcript segments.
// Implementations: Gradium (live STT) and Script (replays a transcript file).
type Transcriber interface {
	Start(ctx context.Context, opts StreamOptions) (Stream, error)
}

// Stream is one transcription session.
type Stream interface {
	// Write sends audio: PCM16LE mono 24 kHz, or WAV bytes when
	// StreamOptions.InputFormat is "wav".
	Write(audio []byte) error
	// Results yields partial and final segments; it is closed when the stream
	// ends. Keep draining it until then.
	Results() <-chan Segment
	// Close ends the audio, waits for the remaining finals, and returns the
	// error that ended the stream, if any.
	Close() error
}

// Segment is one utterance. Partials share the ID of the final that
// replaces them. The microphone transcriber leaves Speaker unset.
type Segment struct {
	ID      string
	Text    string
	Speaker *string
	StartMs int64 // from the start of the stream
	EndMs   int64
	Final   bool
	// LatencyMs (finals only, when the transcriber measures it) is the wall
	// time from receiving the audio at EndMs to emitting this final: model
	// delay + pause detection + finalize margin, as experienced live.
	LatencyMs int64
}

// StreamOptions configure a transcription session. Zero values get defaults.
type StreamOptions struct {
	// Language for Gradium (en, fr, de, …, "any", or "en,fr"). Default "en".
	Language string
	// InputFormat is "pcm" (default) or "wav".
	InputFormat string
	// PauseHorizonS selects which VAD prediction ends an utterance (Gradium
	// offers 0.5, 1, 2 and 3 s). Default 0.5.
	PauseHorizonS float64
	// PauseThreshold is the inactivity probability above which the speaker is
	// considered paused. Default 0.75.
	PauseThreshold float64
	// OffsetMs is added to every segment time, so a session's transcript keeps
	// counting across audio.stop/start and reloads (pass the end of the
	// transcript so far, e.g. canvas.Engine.TranscriptEndMs()).
	OffsetMs int64
}

func (o StreamOptions) withDefaults() StreamOptions {
	if o.Language == "" {
		o.Language = "en"
	}
	if o.InputFormat == "" {
		o.InputFormat = "pcm"
	}
	if o.PauseHorizonS == 0 {
		o.PauseHorizonS = 0.5
	}
	if o.PauseThreshold == 0 {
		o.PauseThreshold = 0.75
	}
	return o
}
