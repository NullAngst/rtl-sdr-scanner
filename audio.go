package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Audio turns the scanner's PCM into one continuous MP3 stream with lame and
// fans it out to every listener. The encoder runs for as long as the server
// does. Between hops, while rtl_fm restarts, it gets silence, so players never
// see a gap or a new stream.
type Audio struct {
	lame string
	max  int

	mu        sync.Mutex
	rate      int
	gen       int       // goes up with every rate change
	fifo      []byte    // PCM waiting for the pacer
	flowing   bool      // the pacer is playing from fifo, not filling it up
	lastPush  time.Time // when fifo last got PCM
	listeners map[*Listener]struct{}
	burst     [][]byte // the most recent MP3, sent to new listeners
	burstLen  int
	restart   chan struct{}
	onChange  func()
}

type Listener struct {
	C    chan []byte
	once sync.Once
}

func (l *Listener) close() { l.once.Do(func() { close(l.C) }) }

var errFull = errors.New("listener limit reached")

func newAudio(lame string, rate, max int) *Audio {
	return &Audio{
		lame:      lame,
		max:       max,
		rate:      rate,
		listeners: map[*Listener]struct{}{},
		restart:   make(chan struct{}, 1),
		onChange:  func() {},
	}
}

const (
	// Chrome plays nothing until it has 32 KB, so the bitrate decides how far
	// behind live a listener ends up: about 4 s at 64 kbps, 16 s at 16. 64 is
	// also the most MP3 allows at 8000 and 11025 Hz.
	mp3Kbps = 64

	// What a new listener gets up front. A little over those 32 KB, so
	// playback starts right away instead of waiting for them to trickle in.
	burstBytes = 34 << 10

	// How much PCM to collect before playing any. rtl_fm's output comes 4096
	// bytes at a time, up to 256 ms apart, and playing from the first byte
	// leaves short holes at the start of every hop.
	jitterMS = 300

	// With no new PCM for this long, play what there is instead of waiting.
	jitterWait = 400 * time.Millisecond

	maxEncoderDelay = 30 * time.Second
)

// firstFrame finds where the first whole MP3 frame starts. lame's output does
// not arrive in whole frames, and Chrome wants twice the data before it plays
// a stream that starts in the middle of one.
func firstFrame(b []byte, rate int) int {
	size, kbps64 := 72*mp3Kbps*1000/rate, byte(8)
	if rate >= 32000 { // MPEG-1: twice the samples per frame, other bitrate table
		size, kbps64 = size*2, 5
	}
	isFrame := func(i int) bool { // sync bits, layer III, 64 kbps
		return i+2 < len(b) && b[i] == 0xFF && b[i+1]&0xE6 == 0xE2 && b[i+2]>>4 == kbps64
	}
	for i := 0; i+2 < len(b); i++ {
		// Audio data can look like a header by chance. Not twice, exactly one
		// frame (plus the padding bit) apart.
		if isFrame(i) && isFrame(i+size+int(b[i+2]>>1&1)) {
			return i
		}
	}
	return 0
}

// Push queues PCM for the encoder. Audio for a sample rate the encoder is not
// running at is dropped; it only shows up for a moment around a rate change.
func (a *Audio) Push(rate int, pcm []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if rate != a.rate {
		return
	}
	a.lastPush = time.Now()
	a.fifo = append(a.fifo, pcm...)
	// Keep at most one second queued. rtl_fm's clock is the dongle's crystal
	// and ours is the host's, so they drift apart a little over time.
	if limit := a.rate * 2; len(a.fifo) > limit {
		a.fifo = append([]byte(nil), a.fifo[len(a.fifo)-limit:]...)
	}
}

// take returns up to need bytes of queued PCM, or nothing while the queue is
// still filling up. The caller plays silence for whatever is missing.
func (a *Audio) take(need int) []byte {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.flowing {
		if len(a.fifo) < a.rate*jitterMS/1000*2 && time.Since(a.lastPush) < jitterWait {
			return nil
		}
		a.flowing = true
	}
	n := min(need, len(a.fifo)&^1)
	out := append([]byte(nil), a.fifo[:n]...)
	a.fifo = a.fifo[n:]
	if n < need {
		a.flowing = false
	}
	return out
}

// SetRate restarts the encoder at a new rate. Listeners get disconnected,
// since an MP3 stream cannot change rate halfway, and the page reconnects.
func (a *Audio) SetRate(rate int) {
	a.mu.Lock()
	if rate == a.rate {
		a.mu.Unlock()
		return
	}
	a.rate = rate
	a.gen++
	a.fifo, a.flowing = nil, false
	a.burst, a.burstLen = nil, 0
	a.dropListenersLocked()
	a.mu.Unlock()
	select {
	case a.restart <- struct{}{}:
	default:
	}
	a.onChange()
}

func (a *Audio) Subscribe() (*Listener, error) {
	a.mu.Lock()
	if len(a.listeners) >= a.max {
		a.mu.Unlock()
		return nil, errFull
	}
	l := &Listener{C: make(chan []byte, 256)}
	// Browsers fill a buffer before they play anything. Handing them the
	// recent past up front makes Listen start right away, the same trick
	// Icecast uses. It adds no delay, they would wait for those bytes anyway.
	if len(a.burst) > 0 {
		b := bytes.Join(a.burst, nil)
		l.C <- b[firstFrame(b, a.rate):]
	}
	a.listeners[l] = struct{}{}
	a.mu.Unlock()
	a.onChange()
	return l, nil
}

func (a *Audio) Unsubscribe(l *Listener) {
	a.mu.Lock()
	_, ok := a.listeners[l]
	delete(a.listeners, l)
	a.mu.Unlock()
	l.close()
	if ok {
		a.onChange()
	}
}

func (a *Audio) Count() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.listeners)
}

func (a *Audio) dropListenersLocked() {
	for l := range a.listeners {
		delete(a.listeners, l)
		l.close()
	}
}

// broadcast sends MP3 from the encoder of generation gen to everyone. The last
// output of an encoder that is being replaced is dropped, since listeners who
// already reconnected are waiting for the new rate.
func (a *Audio) broadcast(gen int, b []byte) {
	a.mu.Lock()
	if gen != a.gen {
		a.mu.Unlock()
		return
	}
	a.burst = append(a.burst, b)
	a.burstLen += len(b)
	for a.burstLen-len(a.burst[0]) >= burstBytes {
		a.burstLen -= len(a.burst[0])
		a.burst = a.burst[1:]
	}
	dropped := false
	for l := range a.listeners {
		select {
		case l.C <- b:
		default:
			// Too far behind to ever catch up. Cut it loose; the page
			// reconnects and starts again from live.
			delete(a.listeners, l)
			l.close()
			dropped = true
		}
	}
	a.mu.Unlock()
	if dropped {
		a.onChange()
	}
}

// Run keeps lame running until ctx ends.
func (a *Audio) Run(ctx context.Context) {
	delay := time.Second
	for ctx.Err() == nil {
		// A restart asked for before now is covered by reading the rate below.
		select {
		case <-a.restart:
		default:
		}
		a.mu.Lock()
		rate, gen := a.rate, a.gen
		a.mu.Unlock()
		started := time.Now()
		err := a.encode(ctx, rate, gen)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			// Back off, so a missing lame does not log a line every second.
			if time.Since(started) > maxEncoderDelay {
				delay = time.Second
			}
			log.Printf("audio: lame stopped: %v, restarting in %s", err, delay)
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, maxEncoderDelay)
		}
	}
}

func (a *Audio) encode(parent context.Context, rate, gen int) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	khz := strconv.FormatFloat(float64(rate)/1000, 'f', -1, 64)
	cmd := exec.CommandContext(ctx, a.lame,
		"-r", "-s", khz, "--bitwidth", "16", "--signed", "--little-endian",
		"-m", "m", "--cbr", "-b", strconv.Itoa(mp3Kbps),
		"--flush", "--quiet", "-", "-")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	log.Printf("audio: encoding %d Hz mono MP3 at %d kbps", rate, mp3Kbps)

	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			// Distro builds of lame linked against libsndfile print this on
			// every start. It does not apply to stdin input.
			if line == "" || strings.Contains(line, "libsndfile") {
				continue
			}
			log.Printf("lame: %s", line)
		}
	}()

	readDone := make(chan error, 1)
	go func() {
		buf := make([]byte, 4096)
		for {
			n, err := stdout.Read(buf)
			if n > 0 {
				a.broadcast(gen, append([]byte(nil), buf[:n]...))
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					err = errors.New("encoder exited")
				}
				readDone <- err
				return
			}
		}
	}()

	pacerDone := make(chan error, 1)
	go func() { pacerDone <- a.pace(ctx, stdin, rate) }()

	var result error
	select {
	case <-ctx.Done():
	case <-a.restart:
	case result = <-readDone:
	case result = <-pacerDone:
	}
	cancel()
	stdin.Close()
	_ = cmd.Wait()
	return result
}

// pace feeds lame exactly `rate` samples per second of wall-clock time:
// queued PCM if there is any, silence if not.
func (a *Audio) pace(ctx context.Context, w io.Writer, rate int) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	start := time.Now()
	var written int64
	zeros := make([]byte, rate) // half a second of silence
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-tick.C:
		}
		due := int64(time.Since(start).Seconds()*float64(rate)) - written
		if due <= 0 {
			continue
		}
		if max := int64(rate / 2); due > max {
			// The host stalled. Skip ahead instead of bursting.
			written += due - max
			due = max
		}
		need := int(due) * 2
		out := a.take(need)
		for len(out) < need {
			out = append(out, zeros[:min(len(zeros), need-len(out))]...)
		}
		if _, err := w.Write(out); err != nil {
			return err
		}
		written += due
	}
}
