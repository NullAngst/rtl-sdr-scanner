package main

import (
	"context"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

// With the browser's own checks on, a value that does not fit an input's step,
// or a bad one in a hidden field, blocks the whole form without a word.
func TestSettingsFormSkipsBrowserChecks(t *testing.T) {
	html, err := webFS.ReadFile("web/index.html")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`<form id="set-form"[^>]*\snovalidate[\s>]`).Match(html) {
		t.Fatal("the settings form needs novalidate")
	}
}

// Whatever changes while the first state is being put together has to reach
// the page too, so the page is registered by then.
func TestEventsMissNothingWhileConnecting(t *testing.T) {
	h := newHub()
	ctx, cancel := context.WithCancel(context.Background())
	w := httptest.NewRecorder()
	h.Serve(w, httptest.NewRequest("GET", "/api/events", nil).WithContext(ctx), func() []byte {
		h.mu.Lock()
		n := len(h.clients)
		h.mu.Unlock()
		if n != 1 {
			t.Errorf("%d clients registered while building the first state", n)
		}
		cancel()
		return sseFrame("state", map[string]int{"n": 1})
	})
	if !strings.Contains(w.Body.String(), "event: state\ndata: {\"n\":1}\n\n") {
		t.Fatalf("got %q", w.Body.String())
	}
	if len(h.clients) != 0 {
		t.Fatal("client left behind")
	}
}
