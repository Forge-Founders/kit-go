# kit-go

The parts every Go service needs and nobody should write twice: log delivery, JSON
responses and errors, and an HTTP server that starts and stops safely. Import only
the packages you use.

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
| [`httpjson`](httpjson) | Write JSON responses and errors with one fixed shape. |
| [`httpserver`](httpserver) | Set server timeouts and finish requests in progress on shutdown. |

Packages do not depend on each other, except that destinations implement `logs.Destination`.
A program that does not import `natsdest` does not compile the NATS client.

## What it is for

- Starting a service without copying these parts from the previous one.
- Fixing a problem once and updating a version, instead of editing every service.

## What it solves

- **Logs never block the application.** Each destination has a bounded queue. When it is full,
  events are dropped and counted in `Dropped()`. `Close` delivers what is queued before exit.
- **Clients never see internal errors.** An error that is not an `httpjson.Error` becomes a
  generic 500.
- **Deploys do not cut requests.** `Run` waits for them, up to the time you choose.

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

Requires Go 1.25 or newer.

## License

[MIT](LICENSE)
