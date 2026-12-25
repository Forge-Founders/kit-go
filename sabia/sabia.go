// Package sabia sends messages and push notifications through a Sabiá server.
package sabia

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	requestTimeout = 10 * time.Second
	maxResponse    = 16 << 10
	firstDelay     = 500 * time.Millisecond
	maxDelay       = 30 * time.Second
)

// Config describes the server and its credentials.
type Config struct {
	BaseURL    string       // HTTPS, or HTTP on the local machine
	APIKey     string       // needed by Send
	TopicToken string       // needed by Publish
	Attempts   int          // tries per call, default 1; leave it when an outbox already retries
	HTTPClient *http.Client // default has a 10 second timeout
}

// Client is safe for concurrent use.
type Client struct {
	config Config
}

// Message is sent with a published template. Data must have exactly the
// variables that the template declares.
type Message struct {
	Channel  string         `json:"channel"`      // email, sms, discord or telegram
	To       string         `json:"to,omitempty"` // email address or E.164 phone; empty for discord and telegram
	Template string         `json:"template"`
	Locale   string         `json:"locale,omitempty"`
	Type     string         `json:"message_type,omitempty"` // transactional or marketing
	From     string         `json:"from,omitempty"`
	FromName string         `json:"from_name,omitempty"`
	Data     map[string]any `json:"data"`
}

// Push goes to everyone subscribed to a topic, so it should not have personal
// data.
type Push struct {
	Topic    string
	Title    string
	Text     string
	Priority string // min, low, default, high or max
	Tags     []string
	Click    string // HTTPS URL opened by the notification
}

// Error is a refusal by the server or a network failure.
type Error struct {
	Status     int    // 0 for a network failure
	Code       string // error_code of the response
	RetryAfter time.Duration
	Err        error
}

func (e *Error) Error() string {
	if e.Status == 0 {
		return fmt.Sprintf("sabia: %v", e.Err)
	}
	return fmt.Sprintf("sabia: status %d %s", e.Status, e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

// Retryable reports whether the same call, with the same key, can work later.
// Other errors are mistakes in the message or in the configuration.
func (e *Error) Retryable() bool {
	return e.Status == 0 || e.Status == http.StatusTooManyRequests || e.Status >= 500 || e.Status < 300
}

// New checks the configuration. It does not call the server.
func New(config Config) (*Client, error) {
	base, err := url.Parse(config.BaseURL)
	if err != nil || base.Host == "" || base.User != nil || base.RawQuery != "" || base.Fragment != "" {
		return nil, errors.New("sabia: the base URL is not valid")
	}
	host := base.Hostname()
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if base.Scheme != "https" && (base.Scheme != "http" || !local) {
		return nil, errors.New("sabia: the base URL must use HTTPS")
	}
	if config.APIKey == "" && config.TopicToken == "" {
		return nil, errors.New("sabia: an API key or a topic token is required")
	}
	config.BaseURL = strings.TrimRight(config.BaseURL, "/")
	config.Attempts = max(config.Attempts, 1)
	if config.HTTPClient == nil {
		config.HTTPClient = &http.Client{Timeout: requestTimeout}
	}
	return &Client{config: config}, nil
}

// Send queues a message and returns its delivery ID. The message is accepted,
// not yet delivered. key identifies the business event, such as
// "order-42-confirmation": repeating a call with the same key and message does
// not send it twice.
func (c *Client) Send(ctx context.Context, key string, message Message) (string, error) {
	if c.config.APIKey == "" {
		return "", errors.New("sabia: Send needs an API key")
	}
	if message.Data == nil {
		message.Data = map[string]any{}
	}
	body, err := json.Marshal(message)
	if err != nil {
		return "", fmt.Errorf("sabia: %w", err)
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+c.config.APIKey)
	header.Set("Content-Type", "application/json")
	return c.post(ctx, "/v1/messages", key, header, body)
}

// Publish sends a push to a topic and returns the message ID. key works as in
// Send.
func (c *Client) Publish(ctx context.Context, key string, push Push) (string, error) {
	if c.config.TopicToken == "" {
		return "", errors.New("sabia: Publish needs a topic token")
	}
	if push.Topic == "" || push.Text == "" {
		return "", errors.New("sabia: Publish needs a topic and a text")
	}
	header := http.Header{}
	header.Set("Authorization", "Bearer "+c.config.TopicToken)
	header.Set("Content-Type", "text/plain; charset=utf-8")
	for name, value := range map[string]string{
		"Title": push.Title, "Priority": push.Priority, "Tags": strings.Join(push.Tags, ","), "Click": push.Click,
	} {
		if value != "" {
			// Encoding keeps accents and prevents header injection.
			header.Set(name, mime.BEncoding.Encode("utf-8", value))
		}
	}
	return c.post(ctx, "/t/"+url.PathEscape(push.Topic), key, header, []byte(push.Text))
}

func (c *Client) post(ctx context.Context, path, key string, header http.Header, body []byte) (string, error) {
	if key == "" || len(key) > 255 || strings.ContainsFunc(key, func(r rune) bool { return r < ' ' || r > '~' }) {
		return "", errors.New("sabia: the key must have 1 to 255 printable ASCII characters")
	}
	header.Set("Idempotency-Key", key)
	delay := firstDelay
	for attempt := 1; ; attempt++ {
		id, failure := c.try(ctx, path, header, body)
		if failure == nil {
			return id, nil
		}
		wait := max(failure.RetryAfter, delay/2+rand.N(delay/2))
		if attempt == c.config.Attempts || !failure.Retryable() || wait > maxDelay {
			return "", failure
		}
		select {
		case <-ctx.Done():
			return "", failure
		case <-time.After(wait):
		}
		delay = min(delay*2, maxDelay)
	}
}

func (c *Client) try(ctx context.Context, path string, header http.Header, body []byte) (string, *Error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.config.BaseURL+path, bytes.NewReader(body))
	if err != nil {
		return "", &Error{Err: err}
	}
	request.Header = header
	response, err := c.config.HTTPClient.Do(request)
	if err != nil {
		return "", &Error{Err: err}
	}
	defer func() { _ = response.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse))
	if err != nil {
		return "", &Error{Err: err}
	}
	var answer struct {
		DeliveryID string `json:"delivery_id"`
		ID         string `json:"id"`
		Code       string `json:"error_code"`
	}
	_ = json.Unmarshal(raw, &answer)
	if response.StatusCode >= 200 && response.StatusCode < 300 {
		if id := answer.DeliveryID + answer.ID; id != "" {
			return id, nil
		}
		answer.Code = "UNEXPECTED_RESPONSE"
	}
	seconds, _ := strconv.Atoi(response.Header.Get("Retry-After"))
	return "", &Error{
		Status:     response.StatusCode,
		Code:       answer.Code,
		RetryAfter: time.Duration(max(seconds, 0)) * time.Second,
	}
}
