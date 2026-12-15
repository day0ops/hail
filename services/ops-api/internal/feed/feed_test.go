package feed_test

import (
	"bufio"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/day0ops/hail/services/ops-api/internal/feed"
)

// TestFeedReplaysNothingOnConnectAndHeartbeats checks that a new stream
// gets no event published before it connected, heartbeats while idle, and
// then receives events published after.
func TestFeedReplaysNothingOnConnectAndHeartbeats(t *testing.T) {
	hub := feed.New(50 * time.Millisecond)
	srv := httptest.NewServer(hub)
	defer srv.Close()
	hub.Publish("step", map[string]string{"scenario": "before"})

	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q, want text/event-stream", ct)
	}

	lines := make(chan string)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		for sc.Scan() {
			if sc.Text() != "" {
				lines <- sc.Text()
			}
		}
		close(lines)
	}()
	next := func() string {
		t.Helper()
		select {
		case l := <-lines:
			return l
		case <-time.After(2 * time.Second):
			t.Fatal("no line within 2s")
			return ""
		}
	}

	if l := next(); l != ": hb" {
		t.Fatalf("first line = %q, want a heartbeat and no earlier event", l)
	}
	hub.Publish("step", map[string]string{"scenario": "after"})
	for {
		l := next()
		if l == ": hb" {
			continue
		}
		if l != "event: step" {
			t.Fatalf("line = %q, want event: step", l)
		}
		if data := next(); !strings.Contains(data, `"after"`) {
			t.Fatalf("data = %q, want the event published after connecting", data)
		}
		return
	}
}

// TestFeedDropsSlowSubscriber checks that Publish never blocks on a stream
// that stopped reading: the stream is closed instead.
func TestFeedDropsSlowSubscriber(t *testing.T) {
	hub := feed.New(time.Hour)
	srv := httptest.NewServer(hub)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	done := make(chan struct{})
	go func() {
		defer close(done)
		payload := strings.Repeat("x", 4096)
		for range 10000 {
			hub.Publish("domain", payload)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Publish blocked on a stream that is not reading")
	}
}

// TestFeedCloseEndsStreams checks that Close ends open streams, so server
// shutdown does not wait on them, and new streams end at once.
func TestFeedCloseEndsStreams(t *testing.T) {
	hub := feed.New(time.Hour)
	srv := httptest.NewServer(hub)
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer resp.Body.Close()

	hub.Close()
	ended := make(chan error, 1)
	go func() {
		_, err := io.ReadAll(resp.Body)
		ended <- err
	}()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("stream ended with %v, want a clean end", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("stream still open after Close")
	}

	late, err := srv.Client().Get(srv.URL)
	if err != nil {
		t.Fatalf("connect after Close: %v", err)
	}
	defer late.Body.Close()
	if body, err := io.ReadAll(late.Body); err != nil || len(body) != 0 {
		t.Fatalf("stream after Close = %q, %v; want an immediate empty end", body, err)
	}
}
