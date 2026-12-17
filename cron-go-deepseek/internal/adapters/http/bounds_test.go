package httpx

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBodyBoundsJSONMediaAndOverrides(t *testing.T) {
	t.Run("json declared length over bound fails on read", func(t *testing.T) {
		client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse(req, 200, "ok")
			resp.ContentLength = DefaultJSONBodyLimit + 1
			return resp, nil
		}), nil, &fakeMetrics{})
		resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x"))
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("read error = %v, want ErrBodyTooLarge", err)
		}
		var tooLarge *BodyTooLargeError
		if !errors.As(err, &tooLarge) || tooLarge.Limit != DefaultJSONBodyLimit {
			t.Fatalf("error = %#v", err)
		}
	})

	mediaTypes := []string{"video/mp4", "audio/mpeg", "image/png", "text/event-stream", "application/octet-stream"}
	for _, contentType := range mediaTypes {
		t.Run("media "+contentType, func(t *testing.T) {
			client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				resp := jsonResponse(req, 200, "media")
				resp.Header.Set("Content-Type", contentType)
				resp.ContentLength = DefaultJSONBodyLimit + 1
				return resp, nil
			}), nil, &fakeMetrics{})
			resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x"))
			if err != nil {
				t.Fatalf("Do: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || string(body) != "media" {
				t.Fatalf("body = %q, err = %v", body, err)
			}
		})
	}

	t.Run("streaming option overrides json content type", func(t *testing.T) {
		client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse(req, 200, "stream")
			resp.ContentLength = DefaultJSONBodyLimit + 1
			return resp, nil
		}), nil, &fakeMetrics{})
		ctx := WithStreaming(context.Background())
		resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(body) != "stream" {
			t.Fatalf("body = %q, err = %v", body, err)
		}
	})

	t.Run("explicit body limit wins over media", func(t *testing.T) {
		client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
			resp := jsonResponse(req, 200, "ok")
			resp.Header.Set("Content-Type", "video/mp4")
			return resp, nil
		}), nil, &fakeMetrics{})
		ctx := WithBodyLimit(context.Background(), 1)
		resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		if !errors.Is(err, ErrBodyTooLarge) {
			t.Fatalf("read error = %v, want ErrBodyTooLarge", err)
		}
	})
}

func TestBodyLimitReadsStreamingBodyWithoutContentLength(t *testing.T) {
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, "hello!")
		resp.ContentLength = -1
		resp.Body = io.NopCloser(strings.NewReader("hello!"))
		return resp, nil
	}), nil, &fakeMetrics{})
	ctx := WithBodyLimit(context.Background(), 5)
	resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	_, err = io.ReadAll(resp.Body)
	var tooLarge *BodyTooLargeError
	if !errors.Is(err, ErrBodyTooLarge) || !errors.As(err, &tooLarge) || tooLarge.ContentLength != -1 {
		t.Fatalf("read error = %#v", err)
	}

	exact := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp := jsonResponse(req, 200, "hello")
		resp.ContentLength = -1
		resp.Body = io.NopCloser(strings.NewReader("hello"))
		return resp, nil
	}), nil, &fakeMetrics{})
	resp, err = exact.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do exact: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || string(body) != "hello" {
		t.Fatalf("exact body = %q, err = %v", body, err)
	}
}

func TestStreamingMediaClassification(t *testing.T) {
	tests := []struct {
		contentType string
		want        bool
	}{
		{"application/json; charset=utf-8", false},
		{"application/problem+json", false},
		{"application/xml", false},
		{"text/plain", false},
		{"application/x-www-form-urlencoded", false},
		{"text/event-stream", true},
		{"audio/mpeg", true},
		{"video/mp4", true},
		{"image/png", true},
		{"application/octet-stream", true},
		{"VIDEO/MP4; codecs=avc1", true},
		{"", false},
	}
	for _, tc := range tests {
		if got := isStreamingMedia(tc.contentType); got != tc.want {
			t.Fatalf("isStreamingMedia(%q) = %v, want %v", tc.contentType, got, tc.want)
		}
	}
}

func TestIdleTimeoutWrappingAndClose(t *testing.T) {
	factory := &fakeTimerFactory{}
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, "ok"), nil
	}), nil, &fakeMetrics{})
	client.newTimer = factory.newTimer
	resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x"))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if factory.count() != 1 || factory.duration(0) != DefaultIdleTimeout {
		t.Fatalf("timers = %d, duration = %v", factory.count(), factory.duration(0))
	}
	if err := resp.Body.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !factory.timer(0).isStopped() {
		t.Fatal("closing body did not stop idle timer")
	}
}

func TestIdleTimeoutOptions(t *testing.T) {
	factory := &fakeTimerFactory{}
	client := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, "ok"), nil
	}), nil, &fakeMetrics{})
	client.newTimer = factory.newTimer
	ctx := WithIdleTimeout(context.Background(), 3*time.Second)
	resp, err := client.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(ctx))
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	_ = resp.Body.Close()
	if factory.count() != 1 || factory.duration(0) != 3*time.Second {
		t.Fatalf("timers = %d, duration = %v", factory.count(), factory.duration(0))
	}

	disabledFactory := &fakeTimerFactory{}
	disabled := newTestClient(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		return jsonResponse(req, 200, "ok"), nil
	}), nil, &fakeMetrics{})
	disabled.newTimer = disabledFactory.newTimer
	resp, err = disabled.Do(mustRequest(t, http.MethodGet, "https://api.twitch.tv/x").WithContext(WithIdleTimeout(context.Background(), 0)))
	if err != nil {
		t.Fatalf("Do disabled: %v", err)
	}
	_ = resp.Body.Close()
	if disabledFactory.count() != 0 {
		t.Fatalf("timers = %d, want 0", disabledFactory.count())
	}
}

func TestIdleBodyClosesBlockedReadDeterministically(t *testing.T) {
	factory := &fakeTimerFactory{}
	clock := &fakeClock{now: time.Unix(100, 0).UTC()}
	body := newBlockingReadBody()
	wrapped := newIdleBody(body, 5*time.Second, factory.newTimer, clock.Now)

	result := make(chan error, 1)
	go func() {
		buf := make([]byte, 8)
		_, err := wrapped.Read(buf)
		result <- err
	}()
	<-body.started
	clock.Advance(6 * time.Second)
	factory.fire(0)
	err := <-result
	if !errors.Is(err, ErrIdleTimeout) {
		t.Fatalf("read error = %v, want ErrIdleTimeout", err)
	}
	if err := wrapped.Close(); err != nil {
		t.Fatalf("Close after timeout: %v", err)
	}
}

func TestIdleBodyExtendsDeadline(t *testing.T) {
	factory := &fakeTimerFactory{}
	clock := &fakeClock{now: time.Unix(200, 0).UTC()}
	body := io.NopCloser(bytes.NewReader([]byte("ab")))
	wrapped := newIdleBody(body, 5*time.Second, factory.newTimer, clock.Now)

	clock.Advance(4 * time.Second) // t=204, original deadline was t=205
	buf := make([]byte, 2)
	if n, err := wrapped.Read(buf); err != nil || n != 2 {
		t.Fatalf("first read = %d, %v", n, err)
	}
	// Reading bytes moved the deadline to t=209. The original timer fires now
	// at t=204 and must reschedule for the remaining 5 seconds.
	factory.fire(0)
	timer := factory.timer(0)
	resets := timer.resetDurations()
	if len(resets) != 1 || resets[0] != 5*time.Second {
		t.Fatalf("timer resets = %v, want [5s]", resets)
	}

	// Advance past the extended deadline and fire again: body is closed instead.
	clock.Advance(6 * time.Second) // t=210
	factory.fire(0)
	if !errors.Is(readAllError(wrapped), ErrIdleTimeout) {
		t.Fatal("expected ErrIdleTimeout after extended deadline")
	}
}

func readAllError(r io.Reader) error {
	_, err := io.ReadAll(r)
	return err
}
