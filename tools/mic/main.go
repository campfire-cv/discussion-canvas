// Command mic streams your computer's microphone into a Discussion Canvas
// session over the real API (REST + WebSocket), and prints live captions and
// what the agent does.
//
//	go run . -server http://localhost:8080                 # new session
//	go run . -server http://localhost:8080 -session s_123  # join an existing one
//	go run . -list                                          # list microphones
//	go run . -device 2 -o talk.txt                          # pick a mic, save transcript
//	go run . -wav talk.wav                                  # play a WAV instead of the mic (tests)
//
// Ctrl-C stops the mic (audio.stop), waits for the last transcript lines and exits.
// It is its own Go module because capture uses cgo (miniaudio via malgo); the
// server stays pure Go.
package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"
	"github.com/gen2brain/malgo"
)

const (
	sampleRate  = 24000
	frameBytes  = 1920 * 2 // 80 ms of PCM16 mono at 24 kHz
	queueFrames = 64       // ~5 s of audio may wait for the network
)

type options struct {
	server, session, title, lang, out, wav string
	device                                 int
	verbose                                bool
}

func main() {
	var o options
	flag.StringVar(&o.server, "server", "http://localhost:8080", "server base URL")
	flag.StringVar(&o.session, "session", "", "join this session id instead of creating one")
	flag.StringVar(&o.title, "title", "Mic session", "title for a new session")
	flag.StringVar(&o.lang, "lang", "en", "speech language (en, fr, de, …, any)")
	list := flag.Bool("list", false, "list microphones and exit")
	flag.IntVar(&o.device, "device", -1, "microphone index from -list (default: system default)")
	flag.StringVar(&o.out, "o", "", "also write final transcript lines to this file")
	flag.BoolVar(&o.verbose, "v", false, "print every event")
	flag.StringVar(&o.wav, "wav", "", "stream this WAV (PCM16 mono 24 kHz) at real-time pace instead of the mic")
	flag.Parse()
	log.SetFlags(0)

	mctx, err := malgo.InitContext(nil, malgo.ContextConfig{}, nil)
	if err != nil {
		log.Fatalf("audio: %v", err)
	}
	defer func() { _ = mctx.Uninit(); mctx.Free() }()
	if *list {
		if err := listDevices(mctx); err != nil {
			log.Fatal(err)
		}
		return
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, mctx, o); err != nil {
		log.Fatal(err)
	}
}

func listDevices(mctx *malgo.AllocatedContext) error {
	devs, err := mctx.Devices(malgo.Capture)
	if err != nil {
		return fmt.Errorf("list microphones: %w", err)
	}
	for i, d := range devs {
		mark := " "
		if d.IsDefault != 0 {
			mark = "*"
		}
		fmt.Printf("%s %d  %s\n", mark, i, d.Name())
	}
	return nil
}

// --- API ---

type session struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	WSURL string `json:"ws_url"`
}

func openSession(ctx context.Context, base string, o options) (session, error) {
	var req *http.Request
	if o.session != "" {
		req, _ = http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/sessions/"+url.PathEscape(o.session), nil)
	} else {
		body, _ := json.Marshal(map[string]string{"title": o.title})
		req, _ = http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/sessions", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return session{}, fmt.Errorf("server unreachable at %s: %w", base, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return session{}, fmt.Errorf("%s %s: %s %s", req.Method, req.URL.Path, resp.Status, strings.TrimSpace(string(raw)))
	}
	var s session
	if err := json.Unmarshal(raw, &s); err != nil || s.WSURL == "" {
		return session{}, fmt.Errorf("unexpected session response: %s", raw)
	}
	return s, nil
}

type event struct {
	Type      string          `json:"type"`
	Seq       int64           `json:"seq"`
	Ephemeral bool            `json:"ephemeral"`
	Payload   json.RawMessage `json:"payload"`
}

type segment struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	StartMs int64  `json:"start_ms"`
	Final   bool   `json:"final"`
}

// --- session run ---

func run(ctx context.Context, mctx *malgo.AllocatedContext, o options) error {
	base := strings.TrimRight(o.server, "/")
	sess, err := openSession(ctx, base, o)
	if err != nil {
		return err
	}
	wsURL := "ws" + strings.TrimPrefix(base, "http") + sess.WSURL
	conn, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		return fmt.Errorf("connect %s: %w", wsURL, err)
	}
	defer conn.CloseNow()
	conn.SetReadLimit(8 << 20)
	fmt.Printf("session %s %q\n", sess.ID, sess.Title)

	var transcript *os.File
	if o.out != "" {
		if transcript, err = os.Create(o.out); err != nil {
			return err
		}
		defer transcript.Close()
	}

	// Events → terminal. finals counts transcript lines, so shutdown can wait for the last ones.
	p := &printer{verbose: o.verbose, transcript: transcript}
	readDone := make(chan error, 1)
	go func() { readDone <- p.readLoop(context.WithoutCancel(ctx), conn) }()

	// Microphone → frames → WebSocket.
	frames := make(chan []byte, queueFrames)
	var mic *mic
	if o.wav != "" {
		mic, err = startWAV(o.wav, frames, p)
	} else {
		mic, err = startMic(mctx, o.device, frames, p)
	}
	if err != nil {
		return err
	}
	if err := sendJSON(ctx, conn, map[string]any{"type": "audio.start", "sample_rate": sampleRate, "encoding": "pcm16le", "channels": 1, "language": o.lang}); err != nil {
		mic.stop()
		return err
	}
	fmt.Println("listening… speak now (Ctrl-C to stop)")

	sendErr := make(chan error, 1)
	go func() {
		for f := range frames {
			if err := conn.Write(context.WithoutCancel(ctx), websocket.MessageBinary, f); err != nil {
				sendErr <- err
				return
			}
		}
		sendErr <- nil
	}()

	select {
	case <-ctx.Done(): // Ctrl-C
	case <-mic.ended: // -wav finished
	case err := <-readDone:
		mic.stop()
		return fmt.Errorf("connection closed: %w", err)
	case err := <-sendErr:
		mic.stop()
		return fmt.Errorf("send audio: %w", err)
	}

	mic.stop() // closes frames once the device is stopped
	if err := <-sendErr; err != nil {
		return fmt.Errorf("send audio: %w", err)
	}
	p.clearCaption()
	fmt.Println("stopping… waiting for the last lines")
	bg := context.Background()
	if err := sendJSON(bg, conn, map[string]string{"type": "audio.stop"}); err != nil {
		return err
	}
	p.waitQuiet(1500*time.Millisecond, 10*time.Second)
	_ = conn.Close(websocket.StatusNormalClosure, "")
	fmt.Printf("done: %d transcript lines, %s of audio sent", p.finalCount(), mic.duration().Round(time.Second))
	if mic.dropped() > 0 {
		fmt.Printf(", %d frames dropped (network too slow)", mic.dropped())
	}
	fmt.Println()
	return nil
}

func sendJSON(ctx context.Context, c *websocket.Conn, v any) error {
	b, _ := json.Marshal(v)
	return c.Write(ctx, websocket.MessageText, b)
}

// --- microphone ---

type mic struct {
	dev       *malgo.DeviceHandle
	ended     chan struct{} // closed when a -wav source runs out (never for a real mic)
	quit      chan struct{}
	frames    chan []byte
	mu        sync.Mutex
	buf       []byte
	sent      int64
	drops     int
	stopped   bool
	onDropped func()
}

func startMic(mctx *malgo.AllocatedContext, index int, frames chan []byte, p *printer) (*mic, error) {
	cfg := malgo.DefaultDeviceConfig(malgo.Capture)
	cfg.Capture.Format = malgo.FormatS16 // miniaudio converts and resamples for us
	cfg.Capture.Channels = 1
	cfg.SampleRate = sampleRate
	cfg.Alsa.NoMMap = 1
	if index >= 0 {
		devs, err := mctx.Devices(malgo.Capture)
		if err != nil {
			return nil, fmt.Errorf("list microphones: %w", err)
		}
		if index >= len(devs) {
			return nil, fmt.Errorf("no microphone %d (see -list)", index)
		}
		cfg.Capture.DeviceID = devs[index].ID.Pointer()
	}
	m := &mic{frames: frames, onDropped: p.warnDrop, ended: make(chan struct{}), quit: make(chan struct{})}
	dev, err := malgo.InitDevice(mctx.Context, cfg, malgo.DeviceCallbacks{Data: m.onData})
	if err != nil {
		return nil, fmt.Errorf("open microphone: %w", err)
	}
	if err := dev.Start(); err != nil {
		dev.Uninit()
		return nil, fmt.Errorf("start microphone (allow microphone access for your terminal in System Settings → Privacy & Security): %w", err)
	}
	m.dev = dev
	return m, nil
}

// onData runs on the audio thread: cut 80 ms frames, never block.
func (m *mic) onData(_, in []byte, _ uint32) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped {
		return
	}
	m.buf = append(m.buf, in...)
	for len(m.buf) >= frameBytes {
		f := make([]byte, frameBytes)
		copy(f, m.buf[:frameBytes])
		m.buf = m.buf[frameBytes:]
		select {
		case m.frames <- f:
			m.sent += frameBytes
		default:
			m.drops++
			if m.drops == 1 {
				go m.onDropped()
			}
		}
	}
}

func (m *mic) stop() {
	if m.dev != nil {
		_ = m.dev.Stop()
		m.dev.Uninit()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.stopped {
		m.stopped = true
		close(m.quit)
		close(m.frames)
	}
}

// startWAV plays a PCM16 mono 24 kHz WAV through the same path as the mic,
// one 80 ms frame per 80 ms.
func startWAV(path string, frames chan []byte, p *printer) (*mic, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	pcm, err := wavData(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	m := &mic{frames: frames, onDropped: p.warnDrop, ended: make(chan struct{}), quit: make(chan struct{})}
	go func() {
		defer close(m.ended)
		tick := time.NewTicker(80 * time.Millisecond)
		defer tick.Stop()
		for i := 0; i < len(pcm); i += frameBytes {
			select {
			case <-tick.C:
			case <-m.quit:
				return
			}
			m.onData(nil, pcm[i:min(i+frameBytes, len(pcm))], 0)
		}
	}()
	return m, nil
}

// wavData returns the samples of a PCM16 mono 24 kHz WAV file.
func wavData(b []byte) ([]byte, error) {
	if len(b) < 12 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, errors.New("not a WAV file")
	}
	var fmtOK bool
	for off := 12; off+8 <= len(b); {
		id := string(b[off : off+4])
		size := int(binary.LittleEndian.Uint32(b[off+4 : off+8]))
		body := b[off+8 : min(off+8+size, len(b))]
		switch id {
		case "fmt ":
			if len(body) < 16 {
				return nil, errors.New("short fmt chunk")
			}
			format, ch := binary.LittleEndian.Uint16(body[0:2]), binary.LittleEndian.Uint16(body[2:4])
			rate, bits := binary.LittleEndian.Uint32(body[4:8]), binary.LittleEndian.Uint16(body[14:16])
			if format != 1 || ch != 1 || rate != sampleRate || bits != 16 {
				return nil, fmt.Errorf("need PCM16 mono %d Hz, got format %d, %d ch, %d Hz, %d bit (convert: afconvert -f WAVE -d LEI16@24000 -c 1 in out.wav)", sampleRate, format, ch, rate, bits)
			}
			fmtOK = true
		case "data":
			if !fmtOK {
				return nil, errors.New("data before fmt chunk")
			}
			return body, nil
		}
		off += 8 + size + size%2
	}
	return nil, errors.New("no data chunk")
}

func (m *mic) duration() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return time.Duration(m.sent) * time.Second / (sampleRate * 2)
}

func (m *mic) dropped() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.drops
}

// --- terminal output ---

type printer struct {
	verbose    bool
	transcript io.Writer

	mu        sync.Mutex
	caption   bool // a partial caption is on the current line
	finals    int
	lastEvent time.Time
}

func (p *printer) readLoop(ctx context.Context, conn *websocket.Conn) error {
	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusNormalClosure {
				return nil
			}
			return err
		}
		var ev event
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		p.show(ev, data)
	}
}

// terminalEscape matches ANSI escape sequences: OSC (terminated by BEL or ST),
// DCS/SOS/PM/APC strings, CSI, and two-byte escapes.
var terminalEscape = regexp.MustCompile(
	`\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)?` +
		`|\x1b[PX^_][^\x1b]*(?:\x1b\\)?` +
		`|\x1b\[[0-?]*[ -/]*[@-~]?` +
		`|\x1b[ -/]*[0-~]?`)

// sanitize removes escape sequences and control characters from text received
// from the session so it cannot drive the terminal.
func sanitize(s string) string {
	s = terminalEscape.ReplaceAllString(s, "")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\t':
			return ' '
		case unicode.IsControl(r):
			return -1
		}
		return r
	}, s)
}

func (p *printer) show(ev event, raw []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lastEvent = time.Now()
	line := func(format string, args ...any) {
		if p.caption {
			fmt.Print("\r\033[K")
			p.caption = false
		}
		fmt.Printf(format+"\n", args...)
	}
	switch ev.Type {
	case "transcript":
		var s segment
		_ = json.Unmarshal(ev.Payload, &s)
		s.Text = sanitize(s.Text)
		if !s.Final {
			fmt.Printf("\r\033[K  … %s", s.Text)
			p.caption = true
			return
		}
		p.finals++
		stamp := fmt.Sprintf("[%02d:%02d]", s.StartMs/60000, s.StartMs/1000%60)
		line("%s %s", stamp, s.Text)
		if p.transcript != nil {
			fmt.Fprintf(p.transcript, "[+%.1fs] %s\n", float64(s.StartMs)/1000, s.Text)
		}
	case "topic.set":
		var t struct{ Topic struct{ Title string } }
		_ = json.Unmarshal(ev.Payload, &t)
		line("  » topic: %s", t.Topic.Title)
	case "viz.created", "viz.replaced", "viz.updated":
		var v struct {
			Viz struct {
				ID, Title string
				Version   int
			}
		}
		_ = json.Unmarshal(ev.Payload, &v)
		line("  » %s: %q (%s v%d)", strings.TrimPrefix(ev.Type, "viz."), v.Viz.Title, v.Viz.ID, v.Viz.Version)
	case "viz.focus":
		var f struct {
			VizID string `json:"viz_id"`
		}
		_ = json.Unmarshal(ev.Payload, &f)
		line("  » focus: %s", f.VizID)
	case "error":
		var e struct{ Code, Message string }
		_ = json.Unmarshal(ev.Payload, &e)
		line("  ! %s: %s", e.Code, e.Message)
	case "agent.status":
		if p.verbose {
			line("  · agent %s", ev.Payload)
		}
	default:
		if p.verbose {
			line("  · %s", raw)
		}
	}
}

func (p *printer) clearCaption() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.caption {
		fmt.Print("\r\033[K")
		p.caption = false
	}
}

func (p *printer) warnDrop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	fmt.Print("\r\033[K")
	p.caption = false
	fmt.Println("  ! audio is backing up: the connection is too slow, frames are being dropped")
}

func (p *printer) finalCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.finals
}

// waitQuiet returns once no event arrived for `quiet`, or after `max`.
func (p *printer) waitQuiet(quiet, max time.Duration) {
	deadline := time.Now().Add(max)
	p.mu.Lock()
	p.lastEvent = time.Now()
	p.mu.Unlock()
	for time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
		p.mu.Lock()
		idle := time.Since(p.lastEvent)
		p.mu.Unlock()
		if idle >= quiet {
			return
		}
	}
}
