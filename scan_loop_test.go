package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The scanner runs this test program as if it were rtl_fm, so the loop is
// tested with real processes and pipes but no dongle.
func TestMain(m *testing.M) {
	if dir := os.Getenv("FAKE_RTL_FM_DIR"); dir != "" && len(os.Args) > 1 && os.Args[1] == "-f" {
		fakeRTL(dir)
	}
	os.Exit(m.Run())
}

const (
	busyFreq   = 100_000_000 // steady tone
	quietFreq  = 200_000_000 // next to nothing
	quietFreq2 = 200_000_002
	gatedFreq  = 300_000_000 // no output at all, like a shut RF squelch
	burstFreq  = 400_000_000 // a short transmission, a pause, then another
)

func fakeRTL(dir string) {
	f, err := os.OpenFile(filepath.Join(dir, "calls"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(2)
	}
	fmt.Fprintln(f, strings.Join(os.Args[1:], " "))
	f.Close()
	// Each "fail" file is good for one failure, "dead" fails every time.
	if _, err := os.Stat(filepath.Join(dir, "dead")); err == nil || os.Remove(filepath.Join(dir, "fail")) == nil {
		fmt.Fprintln(os.Stderr, "usb_claim_interface error -6")
		os.Exit(1)
	}
	if os.Args[2] == fmt.Sprint(gatedFreq) {
		time.Sleep(time.Minute)
	}
	if os.Args[2] == fmt.Sprint(burstFreq) {
		os.Stdout.Write(bytes.Repeat([]byte("A"), 2000)) // not a whole block
		time.Sleep(3 * noDataGap)
		os.Stdout.Write(bytes.Repeat([]byte("B"), 3200))
		time.Sleep(time.Minute)
	}
	amp := 1.0
	if os.Args[2] == fmt.Sprint(busyFreq) {
		amp = 12000
	}
	block := make([]byte, 3200) // 100 ms at 16 kHz
	for {
		for i := 0; i < len(block)/2; i++ {
			binary.LittleEndian.PutUint16(block[2*i:], uint16(int16(amp*math.Sin(float64(i)*0.3))))
		}
		if _, err := os.Stdout.Write(block); err != nil {
			os.Exit(0)
		}
		time.Sleep(20 * time.Millisecond) // faster than real time, to keep the tests short
	}
}

type rig struct {
	t    *testing.T
	dir  string
	st   *Store
	scan *Scanner
}

func newRig(t *testing.T, chs ...Channel) *rig {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FAKE_RTL_FM_DIR", dir)
	st := mustLoad(t, filepath.Join(dir, "config.json"))
	r := &rig{t: t, dir: dir, st: st}
	r.edit(func(c *Config) { c.Channels, c.Settings.Dwell = chs, 0.2 })
	r.scan = newScanner(st, newAudio("lame", 16000, 1), os.Args[0])
	r.scan.retry = 100 * time.Millisecond // long enough for a test to see the error
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.scan.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	return r
}

func (r *rig) edit(fn func(c *Config)) {
	r.t.Helper()
	if err := r.st.Update(func(c *Config) error { fn(c); return nil }); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) try(c command) error {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	return r.scan.Send(ctx, c)
}

func (r *rig) send(c command) {
	r.t.Helper()
	if err := r.try(c); err != nil {
		r.t.Fatalf("command %d: %v", c.kind, err)
	}
}

func (r *rig) calls() []string {
	raw, _ := os.ReadFile(filepath.Join(r.dir, "calls"))
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func (r *rig) touch(name string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.dir, name), nil, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) waitFor(what string, ok func(Status) bool) {
	r.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok(r.scan.Status()) {
			return
		}
	}
	r.t.Fatalf("never happened: %s. Status: %+v", what, r.scan.Status())
}

func on(id string) func(Status) bool {
	return func(st Status) bool { return st.Channel != nil && st.Channel.ID == id }
}

func TestLoopHopsBetweenQuietChannels(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: quietFreq, Mode: "fm"}, Channel{ID: "b", Freq: quietFreq2, Mode: "fm"})
	r.send(command{kind: cmdStart})
	r.waitFor("on a", on("a"))
	r.waitFor("on b", on("b"))
	r.waitFor("back on a", on("a"))
}

func TestLoopStaysOnTheOnlyChannel(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: quietFreq, Mode: "fm"}, Channel{ID: "b", Freq: quietFreq2, Mode: "fm", Lockout: true})
	r.send(command{kind: cmdStart})
	r.waitFor("on a", on("a"))
	time.Sleep(time.Second) // five dwell times
	if n := len(r.calls()); n != 1 {
		t.Fatalf("rtl_fm started %d times for one channel", n)
	}
	if err := r.try(command{kind: cmdSkip}); err == nil {
		t.Fatal("skipped to nowhere")
	}
	// A second channel turns the scan back on.
	r.edit(func(c *Config) { c.Channels[1].Lockout = false })
	r.send(command{kind: cmdReload})
	r.waitFor("on b", on("b"))
}

func TestLoopErrorGoesAwayAndFailuresDoNotAddUp(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: quietFreq, Mode: "fm"}, Channel{ID: "b", Freq: quietFreq2, Mode: "fm"})
	r.send(command{kind: cmdStart})
	for range maxFailures + 1 {
		r.touch("fail")
		r.waitFor("the error shows", func(st Status) bool { return strings.Contains(st.Error, "usb_claim") })
		r.waitFor("the error clears", func(st Status) bool { return st.Error == "" })
		// A full hop, so the failures are not in a row.
		was := r.scan.Status().Channel.ID
		r.waitFor("a hop", func(st Status) bool { return st.Channel != nil && st.Channel.ID != was })
	}
	if !r.scan.Status().Running {
		t.Fatal("isolated failures stopped the scan")
	}
}

func TestLoopStopsAfterFailuresInARow(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: quietFreq, Mode: "fm"})
	r.touch("dead")
	r.send(command{kind: cmdStart})
	r.waitFor("the scan stops", func(st Status) bool { return !st.Running })
	if st := r.scan.Status(); !strings.Contains(st.Error, "usb_claim") {
		t.Fatalf("stopped without saying why: %+v", st)
	}
	if n := len(r.calls()); n != maxFailures {
		t.Fatalf("%d tries, want %d", n, maxFailures)
	}
}

func TestLoopResumeLeavesALockedOutChannel(t *testing.T) {
	r := newRig(t, Channel{ID: "noisy", Freq: busyFreq, Mode: "fm", Lockout: true}, Channel{ID: "b", Freq: quietFreq, Mode: "fm"})
	r.send(command{kind: cmdTune, id: "noisy"})
	r.waitFor("holding on the noisy one", func(st Status) bool { return on("noisy")(st) && st.Held && st.Open })
	r.send(command{kind: cmdHold})
	r.waitFor("scanning b", func(st Status) bool { return on("b")(st) && !st.Held })
}

func TestLoopTuneWithEverythingLockedOut(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: busyFreq, Mode: "fm", Lockout: true})
	if err := r.try(command{kind: cmdStart}); err == nil {
		t.Fatal("started a scan with nothing to scan")
	}
	r.send(command{kind: cmdTune, id: "a"})
	r.waitFor("holding on a", func(st Status) bool { return on("a")(st) && st.Held })
}

func TestLoopDeletingTheHeldChannelEndsTheHold(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: busyFreq, Mode: "fm"}, Channel{ID: "b", Freq: quietFreq, Mode: "fm"})
	r.send(command{kind: cmdTune, id: "a"})
	r.waitFor("holding on a", func(st Status) bool { return on("a")(st) && st.Held })
	r.edit(func(c *Config) { c.Channels = c.Channels[1:] })
	r.send(command{kind: cmdReload})
	r.waitFor("scanning b", func(st Status) bool { return on("b")(st) && !st.Held })
}

func TestLoopSettings(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: busyFreq, Mode: "fm"})
	r.send(command{kind: cmdStart})
	r.waitFor("open", func(st Status) bool { return st.Open })
	r.edit(func(c *Config) { c.Settings.SquelchDB = -1 })
	r.send(command{kind: cmdReload})
	r.waitFor("closed by the new threshold", func(st Status) bool { return on("a")(st) && !st.Open })
	if n := len(r.calls()); n != 1 {
		t.Fatalf("a threshold change restarted rtl_fm (%d starts)", n)
	}
	r.edit(func(c *Config) { c.Settings.Gain = "40" })
	r.send(command{kind: cmdReload})
	r.waitFor("a restart with the new gain", func(Status) bool {
		c := r.calls()
		return len(c) == 2 && strings.Contains(c[1], "-g 40")
	})
}

// A shut RF squelch sends nothing. That is a working rtl_fm, not a failed one.
func TestLoopGatedChannel(t *testing.T) {
	r := newRig(t, Channel{ID: "gated", Freq: gatedFreq, Mode: "fm"}, Channel{ID: "b", Freq: busyFreq, Mode: "fm"})
	r.edit(func(c *Config) { c.Settings.SquelchMode, c.Settings.RFSquelch = "rf", 20 })
	r.touch("fail")
	r.send(command{kind: cmdStart})
	r.waitFor("the error shows", func(st Status) bool { return st.Error != "" })
	r.waitFor("it moves on, error gone", func(st Status) bool { return on("b")(st) && st.Error == "" })
}

func TestLoopDropsTheTailBetweenTransmissions(t *testing.T) {
	r := newRig(t, Channel{ID: "a", Freq: burstFreq, Mode: "fm"})
	r.edit(func(c *Config) { c.Settings.SquelchMode, c.Settings.RFSquelch = "rf", 20 })
	r.send(command{kind: cmdStart})
	var got []byte
	r.waitFor("the second transmission", func(Status) bool {
		r.scan.audio.mu.Lock()
		defer r.scan.audio.mu.Unlock()
		got = bytes.Clone(r.scan.audio.fifo)
		return len(got) > 0
	})
	if n := bytes.Count(got, []byte("A")); n != 0 {
		t.Fatalf("%d bytes of the first transmission lead the second", n)
	}
}

func TestSendGivesUp(t *testing.T) {
	s := newScanner(nil, nil, "") // nobody is running the loop
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := s.Send(ctx, command{kind: cmdStop}); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("want a message for the page, got %v", err)
	}
}
