package agent

import (
	"context"
	"fmt"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
)

// Listen connects a speech stream to the session: every segment is published
// as a transcript event (finals are also persisted), and finals are queued
// for the agent. It returns when the stream's Results channel closes.
func (l *Loop) Listen(ctx context.Context, stream speech.Stream) error {
	for seg := range stream.Results() {
		if err := l.AddSegment(ctx, seg); err != nil {
			return err
		}
	}
	return nil
}

// AddSegment publishes one speech segment and, if final, queues it for the agent.
func (l *Loop) AddSegment(ctx context.Context, seg speech.Segment) error {
	stored, err := l.engine.AppendTranscript(ctx, canvas.TranscriptSegment{
		ID: seg.ID, Text: seg.Text, Speaker: seg.Speaker, StartMs: seg.StartMs, EndMs: seg.EndMs, Final: seg.Final,
	})
	if err != nil {
		return fmt.Errorf("append transcript: %w", err)
	}
	l.OnSegment(stored)
	return nil
}

// StartListening opens a transcription stream that continues the session's
// transcript (its times start where the transcript so far ends, unless
// opts.OffsetMs is set) and feeds it to the loop in the background. Write
// audio to the returned stream and Close it on audio.stop or disconnect; the
// error channel yields Listen's result once the stream has ended.
func (l *Loop) StartListening(ctx context.Context, tr speech.Transcriber, opts speech.StreamOptions) (speech.Stream, <-chan error, error) {
	if opts.OffsetMs == 0 {
		opts.OffsetMs = l.engine.TranscriptEndMs()
	}
	stream, err := tr.Start(ctx, opts)
	if err != nil {
		return nil, nil, fmt.Errorf("start transcription: %w", err)
	}
	done := make(chan error, 1)
	go func() { done <- l.Listen(ctx, stream) }()
	return stream, done, nil
}
