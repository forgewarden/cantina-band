package discord

import (
	"context"
	"errors"
	"log"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/disgoorg/disgo"
	"github.com/disgoorg/disgo/bot"
	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/events"
	"github.com/disgoorg/disgo/gateway"
	"github.com/disgoorg/disgo/voice"
	"github.com/gorilla/websocket"
	"github.com/thomas-vilte/dave-go/session"
)

var musicDir string
var voiceManager *VoiceManager
var downloaderClient TrackDownloader

const (
	gatewayAttemptTimeout = 20 * time.Second
	gatewayMinInterval    = time.Minute
	gatewayAttemptWindow  = time.Hour
	gatewayMaxAttempts    = 10
)

type gatewayClose struct {
	err       error
	reconnect bool
}

type Bot struct {
	client  *bot.Client
	closed  chan gatewayClose
	limiter *gatewayDialLimiter
}

type gatewayDialLimiter struct {
	mu       sync.Mutex
	attempts gatewayAttempts
	dial     func(context.Context, string, string) (net.Conn, error)
	stop     chan struct{}
}

func (l *gatewayDialLimiter) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		delay := l.attempts.wait(time.Now())
		if delay == 0 {
			break
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-l.stop:
			timer.Stop()
			return nil, errors.New("gateway is shutting down")
		case <-timer.C:
		}
	}
	select {
	case <-l.stop:
		return nil, errors.New("gateway is shutting down")
	default:
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	l.attempts.times = append(l.attempts.times, time.Now())
	return l.dial(ctx, network, address)
}

type TrackDownloader interface {
	Download(context.Context, string) (string, string, error)
}

func NewBot(token string, dir string, downloader TrackDownloader, autoDisconnectDelay time.Duration) (*Bot, error) {
	musicDir = dir
	voiceManager = NewVoiceManager(autoDisconnectDelay)
	downloaderClient = downloader

	closed := make(chan gatewayClose, 1)
	dialer := *websocket.DefaultDialer
	limitedDialer := &gatewayDialLimiter{dial: (&net.Dialer{}).DialContext, stop: make(chan struct{})}
	dialer.NetDialContext = limitedDialer.DialContext
	client, err := disgo.New(token,
		bot.WithGatewayConfigOpts(gateway.WithIntents(
			gateway.IntentGuilds,
			gateway.IntentGuildMessages,
			gateway.IntentGuildVoiceStates,
			gateway.IntentMessageContent,
		), gateway.WithDialer(&dialer), gateway.WithAutoReconnect(false), gateway.WithCloseHandler(func(_ gateway.Gateway, err error, reconnect bool) {
			select {
			case closed <- gatewayClose{err: err, reconnect: reconnect}:
			default:
				log.Printf("dropping duplicate gateway close event: %v", err)
			}
		})),
		bot.WithCacheConfigOpts(cache.WithCaches(cache.FlagVoiceStates)),
		bot.WithEventManagerConfigOpts(
			bot.WithAsyncEventsEnabled(),
			bot.WithListenerFunc(func(event *events.MessageCreate) {
				handleCommands(event.Client(), event)
			}),
		),
		bot.WithVoiceManagerConfigOpts(
			voice.WithDaveSessionCreateFunc(session.CreateFunc()),
		),
	)
	if err != nil {
		return nil, err
	}
	return &Bot{client: client, closed: closed, limiter: limitedDialer}, nil
}

func Run(b *Bot) {
	sc := make(chan os.Signal, 1)
	signal.Notify(sc, syscall.SIGINT, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(sc)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-sc
		cancel()
	}()

	runGateway(ctx, b.client.Gateway, b.closed)

	log.Println("cleaning up Discord connections...")
	close(b.limiter.stop)
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer closeCancel()
	b.client.Close(closeCtx)
}

// gatewayAttempts bounds reconnects across successful sessions as well as failed opens.
// Disgo's own retry loop is bounded separately by gatewayAttemptTimeout.
type gatewayAttempts struct {
	times []time.Time
}

func (a *gatewayAttempts) wait(now time.Time) time.Duration {
	for len(a.times) > 0 && !a.times[0].Add(gatewayAttemptWindow).After(now) {
		a.times = a.times[1:]
	}
	var until time.Time
	if n := len(a.times); n > 0 {
		until = a.times[n-1].Add(gatewayMinInterval)
		if n >= gatewayMaxAttempts && a.times[0].Add(gatewayAttemptWindow).After(until) {
			until = a.times[0].Add(gatewayAttemptWindow)
		}
	}
	if until.After(now) {
		return until.Sub(now)
	}
	return 0
}

func runGateway(ctx context.Context, g gateway.Gateway, closed <-chan gatewayClose) {
	var attempts gatewayAttempts
	for ctx.Err() == nil {
		if delay := attempts.wait(time.Now()); delay > 0 {
			log.Printf("waiting %s before next Discord gateway connection", delay)
			timer := time.NewTimer(delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
		attempts.times = append(attempts.times, time.Now())
		openCtx, cancel := context.WithTimeout(ctx, gatewayAttemptTimeout)
		err := g.Open(openCtx)
		cancel()
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			log.Printf("Discord gateway connection failed: %v", err)
			// A non-reconnectable close code must not be retried.
			if !gatewayCanReconnect(err) {
				log.Printf("Discord gateway rejected the connection; waiting for shutdown")
				<-ctx.Done()
				return
			}
			continue
		}
		log.Println("connected to Discord gateway")
		select {
		case <-ctx.Done():
			return
		case event := <-closed:
			log.Printf("Discord gateway closed: %v (reconnect: %t)", event.err, event.reconnect)
			if !event.reconnect {
				log.Print("Discord gateway rejected reconnection; waiting for shutdown")
				<-ctx.Done()
				return
			}
		}
	}
}

func gatewayCanReconnect(err error) bool {
	var closeErr *websocket.CloseError
	if errors.As(err, &closeErr) {
		return gateway.CloseEventCodeByCode(closeErr.Code).Reconnect
	}
	return true
}
