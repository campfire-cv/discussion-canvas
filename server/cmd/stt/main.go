// Command stt transcribes audio files with Gradium STT into transcript files,
// one utterance per line ("[+12.3s] text"), the format cmd/transcript-sim
// and speech.Script replay.
//
//	go run ./cmd/stt talk.wav                 # transcript to stdout
//	go run ./cmd/stt -o talk.txt talk.wav     # to a file
//	go run ./cmd/stt -o out/ a.wav b.wav      # out/a.txt, out/b.txt
//	go run ./cmd/stt -pcm -lang fr talk.raw   # raw PCM16LE mono 24 kHz
//	go run ./cmd/stt -v talk.wav              # also show partials on stderr
//
// 16-bit WAVs of any rate and channel count are converted to 24 kHz mono
// locally; other WAVs are passed to Gradium unchanged. Needs GRADIUM_API_KEY.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/speech"
)

func main() {
	out := flag.String("o", "", "output file, or directory when several inputs are given (default stdout)")
	pcm := flag.Bool("pcm", false, "inputs are raw PCM16LE mono 24 kHz instead of WAV")
	lang := flag.String("lang", "en", "language: en, fr, de, …, any, or a comma list")
	verbose := flag.Bool("v", false, "print partial segments to stderr")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: stt [-o out] [-pcm] [-lang en] [-v] <audio>...")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, flag.Args(), *out, *pcm, *lang, *verbose); err != nil {
		slog.Error("stt failed", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, inputs []string, out string, pcm bool, lang string, verbose bool) error {
	tr, err := speech.NewGradiumFromEnv()
	if err != nil {
		return err
	}
	opts := speech.StreamOptions{Language: lang}
	multi := len(inputs) > 1
	if multi && out == "" {
		return errors.New("several inputs need -o <directory>")
	}
	if multi {
		if err := os.MkdirAll(out, 0o755); err != nil {
			return fmt.Errorf("create output dir: %w", err)
		}
	}

	for _, in := range inputs {
		dst := out
		if multi {
			base := strings.TrimSuffix(filepath.Base(in), filepath.Ext(in))
			dst = filepath.Join(out, base+".txt")
		}
		if err := transcribeFile(ctx, tr, opts, in, dst, pcm, verbose); err != nil {
			return fmt.Errorf("%s: %w", in, err)
		}
		if dst != "" {
			slog.Info("transcribed", "input", in, "output", dst)
		}
	}
	return nil
}

func transcribeFile(ctx context.Context, tr speech.Transcriber, opts speech.StreamOptions, in, dst string, pcm, verbose bool) (err error) {
	audio, err := os.ReadFile(in)
	if err != nil {
		return fmt.Errorf("read audio: %w", err)
	}
	// Convert WAV to 24 kHz PCM ourselves so the stream can pad the end with
	// silence (Gradium otherwise truncates the last word). Fall back to
	// letting Gradium decode formats we don't handle.
	opts.InputFormat = "pcm"
	if !pcm {
		if converted, cerr := speech.WAVToPCM(audio); cerr == nil {
			audio = converted
		} else {
			slog.Warn("sending WAV as-is; the last word may be cut off", "input", in, "reason", cerr)
			opts.InputFormat = "wav"
		}
	}
	var w io.Writer = os.Stdout
	if dst != "" {
		f, err := os.Create(dst)
		if err != nil {
			return fmt.Errorf("create output: %w", err)
		}
		defer func() {
			if cerr := f.Close(); err == nil && cerr != nil {
				err = fmt.Errorf("close output: %w", cerr)
			}
		}()
		w = f
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()
	stream, err := tr.Start(ctx, opts)
	if err != nil {
		return err
	}

	writeErr := make(chan error, 1)
	go func() {
		var werr error
		for seg := range stream.Results() {
			if verbose && !seg.Final {
				fmt.Fprintf(os.Stderr, "… %s\n", seg.Text)
			}
			if werr == nil {
				werr = speech.WriteFinal(w, seg)
			}
		}
		writeErr <- werr
	}()

	var sendErr error
	for i := 0; i < len(audio) && sendErr == nil; i += speech.ChunkBytes {
		sendErr = stream.Write(audio[i:min(i+speech.ChunkBytes, len(audio))])
	}
	closeErr := stream.Close() // waits for the last finals
	return errors.Join(sendErr, closeErr, <-writeErr)
}
