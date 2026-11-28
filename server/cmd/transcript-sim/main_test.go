package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestTranscriptSimOfflineDogs(t *testing.T) {
	t.Setenv("MONGO_URI", "")
	t.Setenv("TAVILY_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")

	var out bytes.Buffer
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	if err := run(context.Background(), simOptions{Script: "testdata/dogs.txt", Fast: true}, &out, logger); err != nil {
		t.Fatalf("run failed: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		`"type":"transcript"`,
		`"type":"topic.set"`,
		`"type":"topic.updated"`,
		`"type":"viz.created"`,
		`"type":"viz.focus"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in simulator output:\n%s", want, got)
		}
	}
}

func TestTranscriptSimAudioNeedsKey(t *testing.T) {
	t.Setenv("GRADIUM_API_KEY", "")
	t.Setenv("MONGO_URI", "")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := run(context.Background(), simOptions{Audio: "talk.wav"}, io.Discard, logger)
	if err == nil || !strings.Contains(err.Error(), "GRADIUM_API_KEY") {
		t.Fatalf("want GRADIUM_API_KEY error, got %v", err)
	}
}
