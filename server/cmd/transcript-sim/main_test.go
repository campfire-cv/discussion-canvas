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
	if err := run(context.Background(), "testdata/dogs.txt", true, &out, logger); err != nil {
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
