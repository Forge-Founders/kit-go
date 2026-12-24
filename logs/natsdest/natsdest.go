// Package natsdest sends log events to a NATS subject.
package natsdest

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Forge-Founders/kit-go/logs"
	"github.com/nats-io/nats.go"
	"github.com/rs/zerolog"
)

const (
	connectTimeout = 2 * time.Second
	reconnectWait  = 5 * time.Second
)

var errConfiguration = errors.New("invalid NATS configuration, check the server URLs")

// Config describes the server and the subject "<prefix>.<project>.<environment>".
type Config struct {
	Servers       []string
	Project       string
	Environment   string
	SubjectPrefix string // default "logs"
}

type destination struct {
	servers     string
	project     string
	environment string
	subject     string
	logger      zerolog.Logger
	conn        *nats.Conn
}

type payload struct {
	Message     string    `json:"message"`
	Level       string    `json:"level"`
	Date        time.Time `json:"date"`
	Platform    string    `json:"platform"`
	ProjectID   string    `json:"project_id"`
	Environment string    `json:"environment"`
}

// New returns a destination that connects on the first event and keeps
// reconnecting. Events sent during an outage are buffered in memory. logger
// receives one warning per outage; pass the logger given to logs.Attach, not
// the one it returns.
func New(cfg Config, logger zerolog.Logger) logs.Destination {
	prefix := cfg.SubjectPrefix
	if strings.TrimSpace(prefix) == "" {
		prefix = "logs"
	}
	project := token(cfg.Project)
	environment := token(cfg.Environment)
	return &destination{
		servers:     strings.Join(cfg.Servers, ","),
		project:     project,
		environment: environment,
		subject:     token(prefix) + "." + project + "." + environment,
		logger:      logger,
	}
}

// FromEnv builds the destination from the environment. It returns nil, which
// logs.Attach ignores, when delivery is off or no server is set.
//
//	MONITORING_LOG_PIPELINE_ENABLED  "true" turns delivery on; default off
//	MONITORING_NATS_URLS             NATS URLs separated by comma, semicolon or space
//	MONITORING_NATS_URL              added to the list above
//	MONITORING_PROJECT_ID            project name; default is service
//	MONITORING_ENVIRONMENT           falls back to APP_ENV, then ENVIRONMENT
//	MONITORING_LOG_SUBJECT_PREFIX    default "logs"
//
// NATS_URL is ignored on purpose, so logs never reach a messaging cluster that
// was configured for something else.
func FromEnv(service string, logger zerolog.Logger) logs.Destination {
	servers := append(serverList("MONITORING_NATS_URLS"), serverList("MONITORING_NATS_URL")...)
	enabled := strings.EqualFold(strings.TrimSpace(os.Getenv("MONITORING_LOG_PIPELINE_ENABLED")), "true")
	if !enabled || len(servers) == 0 {
		return nil
	}
	return New(Config{
		Servers:       servers,
		Project:       firstSet(os.Getenv("MONITORING_PROJECT_ID"), service),
		Environment:   firstSet(os.Getenv("MONITORING_ENVIRONMENT"), os.Getenv("APP_ENV"), os.Getenv("ENVIRONMENT")),
		SubjectPrefix: os.Getenv("MONITORING_LOG_SUBJECT_PREFIX"),
	}, logger)
}

func (d *destination) Send(_ context.Context, event logs.Event) error {
	if d.conn == nil {
		if err := d.connect(); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(payload{
		Message:     event.Message,
		Level:       event.Level.String(),
		Date:        event.Time,
		Platform:    "backend",
		ProjectID:   d.project,
		Environment: d.environment,
	})
	if err != nil {
		return err
	}
	return d.conn.Publish(d.subject, raw)
}

func (d *destination) Close(ctx context.Context) error {
	if d.conn == nil {
		return nil
	}
	defer d.conn.Close()
	return d.conn.FlushWithContext(ctx)
}

func (d *destination) connect() error {
	var failing atomic.Bool
	report := func(err error) {
		if err != nil && failing.CompareAndSwap(false, true) {
			d.logger.Warn().Err(err).Msg("log delivery to NATS is failing")
		}
	}
	recovered := func(*nats.Conn) { failing.Store(false) }
	conn, err := nats.Connect(d.servers,
		nats.Timeout(connectTimeout),
		nats.RetryOnFailedConnect(true),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(reconnectWait),
		nats.IgnoreAuthErrorAbort(),
		nats.ConnectHandler(recovered),
		nats.ReconnectHandler(recovered),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) { report(err) }),
		nats.ReconnectErrHandler(func(_ *nats.Conn, err error) { report(err) }),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) { report(err) }),
	)
	if err != nil {
		// The original error can contain the URL, and the URL can contain a password.
		return errConfiguration
	}
	d.conn = conn
	return nil
}

func serverList(key string) []string {
	return strings.FieldsFunc(os.Getenv(key), func(r rune) bool {
		return strings.ContainsRune(",; \n\t\r", r)
	})
}

func firstSet(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return value
		}
	}
	return ""
}

// token keeps a value inside one NATS subject token.
func token(value string) string {
	if value == "" {
		return "unknown"
	}
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, strings.ToLower(value))
}
