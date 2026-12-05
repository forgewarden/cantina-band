package discord

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/disgoorg/disgo/gateway"
	"github.com/gorilla/websocket"
)

func TestGatewayAttemptsLimitSuccessfulReconnects(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var attempts gatewayAttempts
	for i := 0; i < gatewayMaxAttempts; i++ {
		if delay := attempts.wait(now); delay != 0 {
			t.Fatalf("attempt %d delayed by %s", i, delay)
		}
		attempts.times = append(attempts.times, now)
		now = now.Add(gatewayMinInterval)
	}
	want := gatewayAttemptWindow - gatewayMaxAttempts*gatewayMinInterval
	if delay := attempts.wait(now); delay != want {
		t.Fatalf("attempt limit delay = %s, want %s", delay, want)
	}
	now = now.Add(want)
	if delay := attempts.wait(now); delay != 0 {
		t.Fatalf("attempt window did not expire: %s", delay)
	}
}

func TestGatewayDialLimiterCoversInternalReconnects(t *testing.T) {
	dials := 0
	limiter := &gatewayDialLimiter{
		dial: func(context.Context, string, string) (net.Conn, error) {
			dials++
			return nil, errors.New("dial failed")
		},
		stop: make(chan struct{}),
	}
	_, _ = limiter.DialContext(context.Background(), "tcp", "example.com:443")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := limiter.DialContext(ctx, "tcp", "example.com:443"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("second dial error = %v, want context deadline", err)
	}
	if dials != 1 {
		t.Fatalf("dial attempts = %d, want 1", dials)
	}
}

func TestGatewayCloseCodes(t *testing.T) {
	if gatewayCanReconnect(&websocket.CloseError{Code: 4004}) {
		t.Fatal("authentication failure must not reconnect")
	}
	if gatewayCanReconnect(&websocket.CloseError{Code: 4014}) {
		t.Fatal("disallowed intents must not reconnect")
	}
	if !gatewayCanReconnect(&websocket.CloseError{Code: 1006}) {
		t.Fatal("transient disconnect should reconnect")
	}
	if !gatewayCanReconnect(errors.New("network timeout")) {
		t.Fatal("transient network failure should reconnect")
	}
}

type testGateway struct {
	gateway.Gateway
	opens chan struct{}
}

func (g *testGateway) Open(ctx context.Context) error {
	g.opens <- struct{}{}
	return nil
}

func TestRunGatewayStopsOnTerminalClose(t *testing.T) {
	g := &testGateway{opens: make(chan struct{}, 2)}
	closed := make(chan gatewayClose, 1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		runGateway(ctx, g, closed)
		close(done)
	}()
	select {
	case <-g.opens:
	case <-time.After(time.Second):
		t.Fatal("gateway was not opened")
	}
	closed <- gatewayClose{err: &websocket.CloseError{Code: 4014}, reconnect: false}
	select {
	case <-g.opens:
		t.Fatal("terminal close triggered another connection")
	case <-time.After(20 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("gateway did not stop after shutdown")
	}
}
