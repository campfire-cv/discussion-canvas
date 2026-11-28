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
	stored, err := l.eng.AppendTranscript(ctx, canvas.TranscriptSegment{
		ID: seg.ID, Text: seg.Text, StartMs: seg.StartMs, EndMs: seg.EndMs, Final: seg.Final,
	})
	if err != nil {
		return fmt.Errorf("append transcript: %w", err)
	}
	l.NotifySegment(stored)
	return nil
}
