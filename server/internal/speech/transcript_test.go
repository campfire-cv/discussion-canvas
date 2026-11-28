package speech

import (
	"bytes"
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"
)

func TestTranscriptRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	segs := []Segment{
		{Text: "we should get a dog", StartMs: 0, Final: true},
		{Text: "partial, skipped", StartMs: 500},
		{Text: "which breeds?", StartMs: 2880, Final: true},
	}
	for _, s := range segs {
		if err := WriteFinal(&buf, s); err != nil {
			t.Fatal(err)
		}
	}
	if want := "[+0.0s] we should get a dog\n[+2.9s] which breeds?\n"; buf.String() != want {
		t.Fatalf("written:\n%s\nwant:\n%s", buf.String(), want)
	}
	got, err := ReadTranscript(strings.NewReader("# comment\n\n" + buf.String()))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Text != "we should get a dog" || got[1].StartMs != 2900 || !got[1].Final {
		t.Errorf("read back %+v", got)
	}
}

func TestParseLineErrors(t *testing.T) {
	for _, line := range []string{"no timestamp", "[+1.0s]", "[1.0s] missing plus", "[+abc s] x"} {
		if _, err := ParseLine(line); err == nil {
			t.Errorf("ParseLine(%q): want error", line)
		}
	}
	if _, err := ReadTranscript(strings.NewReader("[+0s] ok\nbad line\n")); err == nil || !strings.Contains(err.Error(), "line 2") {
		t.Errorf("want error naming line 2, got %v", err)
	}
}

func TestScriptEmitsFinalsInOrder(t *testing.T) {
	sc, err := LoadScript("testdata/dogs.txt")
	if err != nil {
		t.Fatal(err)
	}
	sc.Speed = 100 // 4.5 s script in 45 ms
	st, err := sc.Start(context.Background(), StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var texts []string
	deadline := time.After(5 * time.Second)
	for done := false; !done; {
		select {
		case s, ok := <-st.Results():
			if !ok {
				done = true
				break
			}
			if s.ID == "" {
				t.Errorf("segment without ID: %+v", s)
			}
			if s.Final {
				texts = append(texts, s.Text)
			}
		case <-deadline:
			t.Fatal("script did not finish")
		}
	}
	want := "we should get a dog|which breeds are good with kids?|maybe a golden retriever, or a beagle"
	if strings.Join(texts, "|") != want {
		t.Errorf("finals = %q", texts)
	}
}

func TestScriptCloseStopsEarly(t *testing.T) {
	st, err := (&Script{Segments: []Segment{{Text: "later", StartMs: 60_000, Final: true}}}).Start(context.Background(), StreamOptions{})
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan struct{})
	go func() { st.Close(); close(closed) }()
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("Close blocked on a pending segment")
	}
}

func wavFile(rate uint32, channels uint16, samples []int16) []byte {
	var b bytes.Buffer
	data := new(bytes.Buffer)
	binary.Write(data, binary.LittleEndian, samples)
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+4+data.Len())) // +4: a LIST chunk to skip
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), channels, rate, rate * uint32(channels) * 2, channels * 2, uint16(16)} {
		binary.Write(&b, binary.LittleEndian, v)
	}
	b.WriteString("LIST")
	binary.Write(&b, binary.LittleEndian, uint32(0))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(data.Len()))
	b.Write(data.Bytes())
	return b.Bytes()
}

func pcmSamples(b []byte) []int16 {
	out := make([]int16, len(b)/2)
	binary.Read(bytes.NewReader(b), binary.LittleEndian, out)
	return out
}

func TestWAVToPCM(t *testing.T) {
	t.Run("24k mono passes through", func(t *testing.T) {
		in := []int16{0, 100, -100, 32767, -32768}
		out, err := WAVToPCM(wavFile(24000, 1, in))
		if err != nil {
			t.Fatal(err)
		}
		if got := pcmSamples(out); len(got) != len(in) || got[3] != 32767 || got[4] != -32768 {
			t.Errorf("got %v", got)
		}
	})
	t.Run("48k stereo is downmixed and halved", func(t *testing.T) {
		var in []int16 // L=1000, R=3000 → mono 2000
		for range 480 {
			in = append(in, 1000, 3000)
		}
		out, err := WAVToPCM(wavFile(48000, 2, in))
		if err != nil {
			t.Fatal(err)
		}
		got := pcmSamples(out)
		if len(got) != 240 {
			t.Fatalf("len = %d, want 240", len(got))
		}
		if got[0] != 2000 || got[239] != 2000 {
			t.Errorf("samples = %d…%d, want 2000", got[0], got[239])
		}
	})
	t.Run("rejects non-WAV and float WAV", func(t *testing.T) {
		if _, err := WAVToPCM([]byte("not a wav file")); err == nil {
			t.Error("want error for non-WAV")
		}
		f := wavFile(24000, 1, []int16{0})
		binary.LittleEndian.PutUint16(f[20:], 3) // IEEE float
		if _, err := WAVToPCM(f); err == nil {
			t.Error("want error for float WAV")
		}
	})
}
