// Package logs copies zerolog events to one or more destinations without
// making the application wait for them.
package logs

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/rs/zerolog"
)

const queueSize = 2048

// Event is one log entry. Structured fields are not included, because zerolog
// does not expose them to hooks.
type Event struct {
	Time    time.Time
	Level   zerolog.Level
	Message string
}

// Destination sends events somewhere. Calls are never concurrent, and Close is
// called once, after the last Send.
type Destination interface {
	// Send delivers or takes responsibility for one event. An error means the
	// event was lost; it is counted and not retried. ctx ends when the
	// application stops waiting for delivery.
	Send(ctx context.Context, event Event) error
	// Close delivers what Send left pending and releases resources.
	Close(ctx context.Context) error
}

// Delivery controls the events of one logger. A nil Delivery does nothing.
type Delivery struct {
	minLevel zerolog.Level
	queues   []chan Event
	dropped  atomic.Uint64

	running  context.Context
	abort    context.CancelFunc
	stopOnce sync.Once
	stop     chan struct{}
	shutdown context.Context // set before stop is closed
	workers  sync.WaitGroup
	finished chan struct{}
	closeErr atomic.Pointer[error]
}

// Attach returns a logger that also sends events at or above minLevel to every
// destination. Each destination has its own queue, so a slow one does not delay
// the others. Nil destinations are ignored. Problems are written to the original
// logger only. Call Close before the program exits.
func Attach(logger zerolog.Logger, minLevel zerolog.Level, destinations ...Destination) (zerolog.Logger, *Delivery) {
	delivery := &Delivery{minLevel: minLevel, stop: make(chan struct{}), finished: make(chan struct{})}
	delivery.running, delivery.abort = context.WithCancel(context.Background())
	for _, destination := range destinations {
		if destination == nil {
			continue
		}
		queue := make(chan Event, queueSize)
		delivery.queues = append(delivery.queues, queue)
		delivery.workers.Go(func() { delivery.work(queue, destination, logger) })
	}
	if len(delivery.queues) == 0 {
		delivery.abort()
		return logger, nil
	}
	go func() {
		delivery.workers.Wait()
		close(delivery.finished)
	}()
	return logger.Hook(delivery), delivery
}

// Run implements zerolog.Hook. It never blocks: a full queue drops the event.
func (d *Delivery) Run(_ *zerolog.Event, level zerolog.Level, message string) {
	if level < d.minLevel {
		return
	}
	event := Event{Time: time.Now().UTC(), Level: level, Message: message}
	select {
	case <-d.stop:
		d.dropped.Add(uint64(len(d.queues)))
		return
	default:
	}
	for _, queue := range d.queues {
		select {
		case queue <- event:
		default:
			d.dropped.Add(1)
		}
	}
}

// Dropped returns how many events were lost, counted once per destination.
func (d *Delivery) Dropped() uint64 {
	if d == nil {
		return 0
	}
	return d.dropped.Load()
}

// Close stops accepting events and delivers the queued ones. It returns an
// error when a destination fails to close or the timeout passes first.
func (d *Delivery) Close(timeout time.Duration) error {
	if d == nil {
		return nil
	}
	d.stopOnce.Do(func() {
		var cancel context.CancelFunc
		d.shutdown, cancel = context.WithTimeout(context.Background(), timeout)
		context.AfterFunc(d.shutdown, d.abort)
		go func() {
			<-d.finished
			cancel()
		}()
		close(d.stop)
	})
	select {
	case <-d.finished:
		if err := d.closeErr.Load(); err != nil {
			return *err
		}
		return nil
	case <-time.After(timeout):
		return context.DeadlineExceeded
	}
}

func (d *Delivery) work(queue <-chan Event, destination Destination, logger zerolog.Logger) {
	failing := false
	send := func(ctx context.Context, event Event) {
		err := destination.Send(ctx, event)
		if err != nil {
			d.dropped.Add(1)
			if !failing {
				logger.Warn().Err(err).Msg("log delivery is failing")
			}
		}
		failing = err != nil
	}
	for {
		select {
		case event := <-queue:
			send(d.running, event)
			continue
		case <-d.stop:
		}
		for len(queue) > 0 {
			send(d.shutdown, <-queue)
		}
		if err := destination.Close(d.shutdown); err != nil {
			d.closeErr.Store(&err)
		}
		return
	}
}

// LevelFromEnv returns the level in MONITORING_LOG_MIN_LEVEL, or fallback when
// it is empty or invalid.
func LevelFromEnv(fallback zerolog.Level) zerolog.Level {
	level, err := zerolog.ParseLevel(strings.ToLower(strings.TrimSpace(os.Getenv("MONITORING_LOG_MIN_LEVEL"))))
	if err != nil || level == zerolog.NoLevel {
		return fallback
	}
	return level
}
