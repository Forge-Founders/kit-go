# kit-go

The parts every Go service needs and nobody should write twice: log delivery, JSON
input and errors, an HTTP server that stops safely, sign-in, encryption of stored
secrets and notifications. Import only the packages you use.

```go
ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
defer stop()

logger := zerolog.New(os.Stdout)
logger, delivery := logs.Attach(logger, zerolog.WarnLevel, natsdest.FromEnv("orders-api", logger))
defer func() { _ = delivery.Close(2 * time.Second) }()

mux := http.NewServeMux()
mux.HandleFunc("GET /orders/{id}", func(w http.ResponseWriter, r *http.Request) {
	httpjson.WriteError(w, httpjson.Error{Status: 404, Code: "ORDER_NOT_FOUND", Message: "Order not found"})
})
mux.HandleFunc("/", httpjson.NotFound)

if err := httpserver.Run(ctx, httpserver.New(":8080", mux), 15*time.Second); err != nil {
	logger.Error().Err(err).Msg("server stopped")
}
```

```console
$ curl -i localhost:8080/orders/42
HTTP/1.1 404 Not Found
Content-Type: application/json

{"message":"Order not found","error_code":"ORDER_NOT_FOUND"}
```

## Packages

| Package | Use it to |
| --- | --- |
| [`logs`](logs) | Copy [zerolog](https://github.com/rs/zerolog) events to one or more destinations without blocking. |
| [`logs/natsdest`](logs/natsdest) | Send those events to [NATS](https://nats.io). |
| [`httpjson`](httpjson) | Read JSON with a size limit, and write responses and errors with one fixed shape. |
| [`httpserver`](httpserver) | Set server timeouts and finish requests in progress on shutdown. |
| [`oidclogin`](oidclogin) | Sign people in with any OpenID Connect provider. |
| [`seal`](seal) | Encrypt cookies and stored tokens with AES-256-GCM. |
| [`sabia`](sabia) | Send email, SMS, chat messages and push through a Sabiá server. |

Packages do not depend on each other, with two exceptions: destinations implement
`logs.Destination`, and `oidclogin` uses `seal` for its cookie. A program that does not import `natsdest` does not compile the NATS client.

## What it is for

- Starting a service without copying these parts from the previous one.
- Fixing a problem once and updating a version, instead of editing every service.

## What it solves

- **Logs never block the application.** Each destination has a bounded queue. When it is full,
  events are dropped and counted in `Dropped()`. `Close` delivers what is queued before exit.
- **Clients never see internal errors.** An error that is not an `httpjson.Error` becomes a
  generic 500.
- **Deploys do not cut requests.** `Run` waits for them, up to the time you choose.

- **Sign-in checks are not optional.** `oidclogin` always verifies state, nonce, PKCE and the
  ID token, and never redirects outside your application.

## Reading input

```go
input, err := httpjson.Read[CreateOrder](w, r, 64<<10)
if err != nil {
	httpjson.WriteError(w, err) // 400, 413 or 422, with the field when there is one
	return
}
if input.Email == "" {
	httpjson.WriteError(w, httpjson.Invalid("Some fields are not valid.",
		httpjson.FieldError{Field: "email", Message: "Enter an email."}))
	return
}
```

```json
{
  "message": "Some fields are not valid.",
  "error_code": "INVALID_PARAMS",
  "extra": {"validation_errors": [{"field": "email", "message": "Enter an email."}]}
}
```

The messages the package writes by itself are in `httpjson.Text`. To translate them, change the
fields once, before the server starts.

## Signing in

```go
key, err := seal.ParseKey(os.Getenv("COOKIE_KEY")) // openssl rand -base64 32
if err != nil {
	return err
}
login, err := oidclogin.New(ctx, oidclogin.Config{
	Issuer:       "https://id.example.com",
	ClientID:     os.Getenv("OIDC_CLIENT_ID"),
	ClientSecret: os.Getenv("OIDC_CLIENT_SECRET"),
	RedirectURL:  "https://app.example.com/auth/callback",
	CookieKey:    key,
})
if err != nil {
	return err
}

mux.HandleFunc("GET /auth/start", func(w http.ResponseWriter, r *http.Request) {
	if err := login.Start(w, r, oidclogin.Request{ReturnTo: r.FormValue("return_to")}); err != nil {
		httpjson.WriteError(w, err)
	}
})
mux.HandleFunc("GET /auth/callback", func(w http.ResponseWriter, r *http.Request) {
	person, err := login.Finish(w, r)
	if err != nil {
		httpjson.WriteError(w, httpjson.Error{Status: 401, Code: "LOGIN_FAILED", Message: "Try again", Err: err})
		return
	}
	// Create your own session for person.Identity.Subject here.
	http.Redirect(w, r, person.ReturnTo, http.StatusFound)
})
```

## Sending a notification

```go
client, err := sabia.New(sabia.Config{BaseURL: "https://sabia.example.com", APIKey: os.Getenv("SABIA_API_KEY")})
if err != nil {
	return err
}
_, err = client.Send(ctx, "order-42-confirmation", sabia.Message{
	Channel: "email", To: "ana@example.com", Template: "orders.confirmed",
	Data: map[string]any{"order_code": "42"},
})
```

The key names the business event. Sending again with the same key does not send twice.

## Why this name

A kit is a small set of parts used to build something else. The suffix is the language.

## Your own log destination

Implement two methods:

```go
type Destination interface {
	Send(ctx context.Context, event Event) error
	Close(ctx context.Context) error
}
```

Calls are never concurrent. An error from `Send` means the event was lost: it is counted, not
retried. See the complete example in [`logs/logs_test.go`](logs/logs_test.go).

## Limits

- Only the time, level and message of a log are delivered. Fields such as `Str("order", "42")`
  stay in the original output, because zerolog does not expose them to hooks.
- `logger.Fatal()` exits at once, so its event is usually not delivered.
- `httpserver.Run` does not wait for WebSockets.
- `oidclogin` does not store sessions, and does not support providers that answer with a form
  post, such as Apple when it is asked for the name or email.
- `seal` has no key rotation: changing the master key makes old values unreadable.
- `sabia` retries only when `Attempts` is above 1. Use an outbox when a message cannot be lost.
- Before 1.0, a minor version can change the API.

## Adding a package

A package belongs here when at least three programs already repeat the same behaviour. Business
rules do not.

## Development

```sh
mise install
go test -race ./...
go vet ./...
```

Requires Go 1.27 or newer.

## License

[MIT](LICENSE)
