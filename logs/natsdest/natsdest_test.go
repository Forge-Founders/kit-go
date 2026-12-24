package natsdest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Forge-Founders/kit-go/logs"
	"github.com/rs/zerolog"
)

type message struct {
	subject string
	payload []byte
}

// serve speaks the part of the NATS protocol a publisher needs.
func serve(listener net.Listener) <-chan message {
	received := make(chan message, 2048)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go handle(conn, received)
		}
	}()
	return received
}

func handle(conn net.Conn, received chan<- message) {
	defer func() { _ = conn.Close() }()
	_, _ = fmt.Fprint(conn, "INFO {\"server_id\":\"test\",\"version\":\"2.12.0\",\"max_payload\":1048576}\r\n")
	reader := bufio.NewReader(conn)
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		switch {
		case len(fields) > 0 && fields[0] == "PING":
			_, _ = fmt.Fprint(conn, "PONG\r\n")
		case len(fields) > 2 && fields[0] == "PUB":
			size, err := strconv.Atoi(fields[len(fields)-1])
			if err != nil {
				return
			}
			payload := make([]byte, size+2)
			if _, err := io.ReadFull(reader, payload); err != nil {
				return
			}
			received <- message{fields[1], payload[:size]}
		}
	}
}

func listen(t *testing.T, address string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

func unusedAddress(t *testing.T) string {
	t.Helper()
	listener := listen(t, "127.0.0.1:0")
	_ = listener.Close()
	return listener.Addr().String()
}

func TestPayloadAndSubject(t *testing.T) {
	listener := listen(t, "127.0.0.1:0")
	received := serve(listener)
	base := zerolog.New(io.Discard)
	logger, delivery := logs.Attach(base, zerolog.InfoLevel, New(Config{
		Servers: []string{"nats://" + listener.Addr().String()}, Project: "Orders API", Environment: "test",
	}, base))
	for range 100 {
		logger.Info().Msg("order accepted")
	}
	if err := delivery.Close(5 * time.Second); err != nil {
		t.Fatal(err)
	}
	if len(received) != 100 || delivery.Dropped() != 0 {
		t.Fatalf("received %d, dropped %d", len(received), delivery.Dropped())
	}
	first := <-received
	if first.subject != "logs.orders_api.test" {
		t.Fatalf("subject = %q", first.subject)
	}
	var fields map[string]any
	if err := json.Unmarshal(first.payload, &fields); err != nil {
		t.Fatal(err)
	}
	if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(fields["date"])); err != nil {
		t.Fatal(err)
	}
	delete(fields, "date")
	want := map[string]any{
		"message": "order accepted", "level": "info", "platform": "backend",
		"project_id": "orders_api", "environment": "test",
	}
	if fmt.Sprint(fields) != fmt.Sprint(want) {
		t.Fatalf("payload = %v, want %v", fields, want)
	}
}

func TestEventsDuringOutageArriveLater(t *testing.T) {
	address := unusedAddress(t)
	var output strings.Builder
	base := zerolog.New(zerolog.SyncWriter(&output))
	logger, delivery := logs.Attach(base, zerolog.InfoLevel, New(Config{Servers: []string{"nats://" + address}}, base))
	logger.Error().Msg("server is down")
	// Let the first connection attempt fail before the server starts.
	time.Sleep(200 * time.Millisecond)
	received := serve(listen(t, address))
	select {
	case got := <-received:
		if !strings.Contains(string(got.payload), "server is down") {
			t.Fatalf("payload = %s", got.payload)
		}
	case <-time.After(3 * reconnectWait):
		t.Fatal("the event was lost")
	}
	if err := delivery.Close(5 * time.Second); err != nil {
		t.Fatal(err)
	}
}

func TestCloseReportsUndelivered(t *testing.T) {
	base := zerolog.New(io.Discard)
	logger, delivery := logs.Attach(base, zerolog.InfoLevel, New(Config{Servers: []string{"nats://" + unusedAddress(t)}}, base))
	logger.Info().Msg("undeliverable")
	if err := delivery.Close(200 * time.Millisecond); err == nil {
		t.Fatal("Close hid the undelivered event")
	}
}

func TestInvalidURLDoesNotExposePassword(t *testing.T) {
	d := New(Config{Servers: []string{"nats://user:example-password@host:not-a-port"}}, zerolog.New(io.Discard))
	err := d.Send(context.Background(), logs.Event{})
	if err == nil || strings.Contains(err.Error(), "example-password") {
		t.Fatalf("Send = %v", err)
	}
	if err := d.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestFromEnv(t *testing.T) {
	for _, key := range []string{
		"MONITORING_PROJECT_ID", "MONITORING_ENVIRONMENT", "ENVIRONMENT",
		"MONITORING_LOG_SUBJECT_PREFIX", "MONITORING_LOG_PIPELINE_ENABLED", "MONITORING_NATS_URLS", "MONITORING_NATS_URL",
	} {
		t.Setenv(key, "")
	}
	t.Setenv("APP_ENV", "staging")
	t.Setenv("NATS_URL", "nats://business:4222")
	base := zerolog.New(io.Discard)
	t.Setenv("MONITORING_LOG_PIPELINE_ENABLED", " TRUE ")
	if FromEnv("orders", base) != nil {
		t.Fatal("logs would go to NATS_URL")
	}
	t.Setenv("MONITORING_NATS_URLS", "nats://a:4222, nats://b:4222;nats://c:4222")
	t.Setenv("MONITORING_NATS_URL", "nats://d:4222")
	got, ok := FromEnv("orders", base).(*destination)
	if !ok || got.servers != "nats://a:4222,nats://b:4222,nats://c:4222,nats://d:4222" || got.subject != "logs.orders.staging" {
		t.Fatalf("destination = %+v", got)
	}
	t.Setenv("MONITORING_LOG_PIPELINE_ENABLED", "")
	if FromEnv("orders", base) != nil {
		t.Fatal("delivery is on by default")
	}
}
