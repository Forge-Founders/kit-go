package logs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Forge-Founders/kit-go/logs"
	"github.com/rs/zerolog"
)

// memory is a destination written by a user of the package.
type memory struct {
	events  []logs.Event
	sendErr error
	closed  bool
	done    chan struct{} // optional, closed by Close
}

func (m *memory) Send(_ context.Context, event logs.Event) error {
	m.events = append(m.events, event)
	return m.sendErr
}

func (m *memory) Close(context.Context) error {
	m.closed = true
	if m.done != nil {
		close(m.done)
	}
	return nil
}

// stuck never finishes a Send before the application gives up.
type stuck struct{}

func (stuck) Send(ctx context.Context, _ logs.Event) error {
	<-ctx.Done()
	return ctx.Err()
}

func (stuck) Close(context.Context) error { return errors.New("closed late") }

func TestEveryDestinationReceivesQueuedEvents(t *testing.T) {
	first, second := &memory{}, &memory{}
	logger, delivery := logs.Attach(zerolog.New(io.Discard), zerolog.WarnLevel, first, nil, second)
	logger.Info().Msg("skipped")
	for range 100 {
		logger.Error().Msg("sent")
	}
	if err := delivery.Close(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	for _, got := range []*memory{first, second} {
		if len(got.events) != 100 || !got.closed {
			t.Fatalf("events = %d, closed = %t", len(got.events), got.closed)
		}
		if event := got.events[0]; event.Message != "sent" || event.Level != zerolog.ErrorLevel || event.Time.IsZero() {
			t.Fatalf("event = %+v", event)
		}
	}
	logger.Error().Msg("after close")
	if delivery.Dropped() != 2 {
		t.Fatalf("dropped = %d", delivery.Dropped())
	}
	if err := delivery.Close(time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestStuckDestinationDelaysNothingElse(t *testing.T) {
	healthy := &memory{done: make(chan struct{})}
	logger, delivery := logs.Attach(zerolog.New(io.Discard), zerolog.InfoLevel, stuck{}, healthy)
	start := time.Now()
	const events = 2000
	for range events {
		logger.Info().Msg("event")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("logging took %s", elapsed)
	}
	if err := delivery.Close(200 * time.Millisecond); err == nil {
		t.Fatal("Close hid the undelivered events")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("Close ignored the timeout: %s", elapsed)
	}
	<-healthy.done
	if len(healthy.events) != events {
		t.Fatalf("healthy destination received %d", len(healthy.events))
	}
}

func TestFullQueueDrops(t *testing.T) {
	logger, delivery := logs.Attach(zerolog.New(io.Discard), zerolog.InfoLevel, stuck{})
	for range 5000 {
		logger.Info().Msg("event")
	}
	if delivery.Dropped() == 0 {
		t.Fatal("the queue has no limit")
	}
	_ = delivery.Close(10 * time.Millisecond)
}

func TestFailureIsLoggedOnce(t *testing.T) {
	var output strings.Builder
	logger, delivery := logs.Attach(zerolog.New(zerolog.SyncWriter(&output)), zerolog.InfoLevel,
		&memory{sendErr: errors.New("disk full")})
	for range 3 {
		logger.Info().Msg("event")
	}
	if err := delivery.Close(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if strings.Count(output.String(), "disk full") != 1 || delivery.Dropped() != 3 {
		t.Fatalf("dropped = %d, output = %s", delivery.Dropped(), output.String())
	}
}

func TestWithoutDestinationsNothingHappens(t *testing.T) {
	logger, delivery := logs.Attach(zerolog.New(io.Discard), zerolog.InfoLevel, nil)
	logger.Info().Msg("local only")
	if delivery != nil || delivery.Dropped() != 0 || delivery.Close(time.Second) != nil {
		t.Fatal("a disabled delivery must do nothing")
	}
}

func TestLevelFromEnv(t *testing.T) {
	for value, want := range map[string]zerolog.Level{
		"": zerolog.WarnLevel, "loud": zerolog.WarnLevel, " ERROR ": zerolog.ErrorLevel, "trace": zerolog.TraceLevel,
	} {
		t.Setenv("MONITORING_LOG_MIN_LEVEL", value)
		if got := logs.LevelFromEnv(zerolog.WarnLevel); got != want {
			t.Errorf("%q = %s, want %s", value, got, want)
		}
	}
}

// stderr is a complete custom destination.
type stderr struct{}

func (stderr) Send(_ context.Context, event logs.Event) error {
	_, err := fmt.Fprintln(os.Stderr, event.Level, event.Message)
	return err
}

func (stderr) Close(context.Context) error { return nil }

func Example() {
	logger := zerolog.New(os.Stdout)
	logger, delivery := logs.Attach(logger, zerolog.WarnLevel, stderr{})
	defer func() { _ = delivery.Close(2 * time.Second) }()

	logger.Warn().Str("order", "42").Msg("payment retry")
	// Output: {"level":"warn","order":"42","message":"payment retry"}
}
