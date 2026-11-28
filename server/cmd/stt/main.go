// Command stt transcribes an audio file with Gradium realtime STT.
//
//	GRADIUM_API_KEY=... go run ./cmd/stt speech.wav        # any WAV
//	GRADIUM_API_KEY=... go run ./cmd/stt -pcm speech.raw   # raw PCM16 mono 24 kHz
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
)

func main() {
	pcm := flag.Bool("pcm", false, "input is raw PCM16 mono 24 kHz instead of WAV")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: stt [-pcm] <file>")
		os.Exit(2)
	}
	if err := run(flag.Arg(0), *pcm); err != nil {
		slog.Error("stt failed", "err", err)
		os.Exit(1)
	}
}

func run(path string, pcm bool) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	audio, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read audio: %w", err)
	}
	client, err := speech.NewFromEnv()
	if err != nil {
		return err
	}
	format := "wav"
	if pcm {
		format = "pcm"
	}
	stream, err := client.Open(ctx, speech.Config{InputFormat: format})
	if err != nil {
		return err
	}
	defer stream.Close()

	go func() {
		for i := 0; i < len(audio); i += speech.ChunkBytes {
			if err := stream.SendAudio(audio[i:min(i+speech.ChunkBytes, len(audio))]); err != nil {
				slog.Error("send audio", "err", err)
				return
			}
		}
		if err := stream.EndOfStream(); err != nil {
			slog.Error("send end_of_stream", "err", err)
		}
	}()

	var words []string
	for m := range stream.Messages() {
		if m.Type == "text" {
			fmt.Printf("[%6.2fs] %s\n", m.StartS, m.Text)
			words = append(words, strings.TrimSpace(m.Text))
		}
	}
	if err := stream.Err(); err != nil {
		return err
	}
	fmt.Println("\n" + strings.Join(words, " "))
	return nil
}
