package main

import (
	"bytes"
	"testing"
	"time"
)

func TestTakeCollectsBeforePlaying(t *testing.T) {
	a := newAudio("lame", 16000, 1)
	ms := func(n int) []byte { return bytes.Repeat([]byte{1}, 16000*n/1000*2) }

	a.Push(16000, ms(100))
	if got := a.take(640); got != nil {
		t.Fatal("played before there was a cushion")
	}
	a.Push(16000, ms(100))
	a.Push(16000, ms(100))
	total := 0
	for {
		n := len(a.take(640))
		total += n
		if n < 640 {
			break
		}
	}
	if total != len(ms(300)) {
		t.Fatalf("played %d bytes, want %d", total, len(ms(300)))
	}
	// It ran dry, so it has to collect again.
	a.Push(16000, ms(100))
	if got := a.take(640); got != nil {
		t.Fatal("played from an almost empty queue")
	}
	// Unless nothing more is coming, then the rest gets played.
	a.lastPush = time.Now().Add(-jitterWait)
	if got := a.take(640); len(got) != 640 {
		t.Fatalf("the last %d bytes are stuck", len(ms(100)))
	}
	// PCM at another rate would play at the wrong speed.
	a.fifo = nil
	a.Push(8000, ms(100))
	if len(a.fifo) != 0 {
		t.Fatal("queued PCM at the wrong rate")
	}
}

func TestNewListenerGetsEnoughToStart(t *testing.T) {
	a := newAudio("lame", 48000, 2)
	const chunk = 192 // one 48 kHz frame at 64 kbps, the most chunks per second
	for range 1000 {
		a.broadcast(0, make([]byte, chunk))
	}
	l, err := a.Subscribe()
	if err != nil {
		t.Fatal(err)
	}
	if n := len(<-l.C); n < burstBytes || n >= burstBytes+chunk {
		t.Fatalf("burst is %d bytes, want just over %d", n, burstBytes)
	}
	if len(l.C) != 0 {
		t.Fatal("the burst has to leave the queue free")
	}
}

func TestFirstFrame(t *testing.T) {
	for _, c := range []struct {
		rate, size int
		header     []byte
	}{
		{16000, 288, []byte{0xFF, 0xF3, 0x88}},
		{44100, 209, []byte{0xFF, 0xFB, 0x52}}, // 208 and a padding byte
		{8000, 576, []byte{0xFF, 0xE3, 0x88}},
	} {
		stream := bytes.Repeat(append(bytes.Clone(c.header), make([]byte, c.size-3)...), 5)
		copy(stream[c.size-20:], c.header) // looks like a header, is not one
		for _, cut := range []int{0, 1, c.size / 2, c.size - 1} {
			want := (c.size - cut) % c.size
			if got := firstFrame(stream[cut:], c.rate); got != want {
				t.Errorf("%d Hz cut at %d: got %d want %d", c.rate, cut, got, want)
			}
		}
	}
	if got := firstFrame([]byte{0xFF, 0xF3}, 16000); got != 0 {
		t.Errorf("too short to tell: got %d", got)
	}
}

func TestOldEncoderOutputIsDropped(t *testing.T) {
	a := newAudio("lame", 16000, 2)
	old, _ := a.Subscribe()
	a.SetRate(32000)
	if _, ok := <-old.C; ok {
		t.Fatal("the old listener was not disconnected")
	}
	l, _ := a.Subscribe()
	a.broadcast(0, []byte("old rate"))
	a.broadcast(1, []byte("new rate"))
	if got := string(<-l.C); got != "new rate" {
		t.Fatalf("got %q", got)
	}
	if len(a.burst) != 1 {
		t.Fatalf("burst has %d chunks, want only the new one", len(a.burst))
	}
}

func TestSlowListenerIsCutLoose(t *testing.T) {
	a := newAudio("lame", 16000, 1)
	l, _ := a.Subscribe()
	if _, err := a.Subscribe(); err != errFull {
		t.Fatalf("over the limit: %v", err)
	}
	for range cap(l.C) + 1 {
		a.broadcast(0, []byte{1})
	}
	if a.Count() != 0 {
		t.Fatal("still counted")
	}
	a.Unsubscribe(l) // what the handler does afterwards, must not panic
}
