# Go SDK

The SDK gets a chamber when it starts. It keeps a local copy of the chamber and
reads flags from that copy, so a flag read sends no network request. To read
the chambers of many tenants or locations with one client, refer to
[Serve many tenants and locations](flags.md#serve-many-tenants-and-locations).

## Read flags

```go
package main

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"os"

	"github.com/steviebps/realm/client"
	realm "github.com/steviebps/realm/pkg"
)

func main() {
	c, err := client.NewHttpClient(&client.HttpClientConfig{
		Address: "http://localhost:8080",
		Token:   os.Getenv("REALM_TOKEN"), // only if the server has auth enabled
	})
	if err != nil {
		log.Fatal(err)
	}

	rlm, err := realm.NewRealm(
		realm.WithHttpClient(c),
		realm.WithPath("/prod/checkout/"),
		realm.WithVersion("v1.0.0"),
	)
	if err != nil {
		log.Fatal(err)
	}
	// If realm is unreachable, Start returns the error but keeps retrying in
	// the background; until it succeeds, reads return your fallbacks. Don't
	// exit: a service that cannot start without realm turns a realm outage
	// into its own. Calling Start again reports the current state (nil once
	// flags have loaded, else the latest failure) without loading again;
	// after Stop, Start starts realm again.
	if err := rlm.Start(); err != nil {
		log.Printf("serving fallback values until realm is reachable: %v", err)
	}
	defer rlm.Stop()

	// Outside a request, make a context that holds the current snapshot.
	ctx := rlm.NewContext(context.Background())
	port, _ := rlm.Float64(ctx, "port", 3000)

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		msg, _ := rlm.String(r.Context(), "message", "Hello, world!")
		// plain text: a flag value is data, never markup
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write([]byte(msg))
	})

	// Pin one snapshot to each request, so every flag read in it agrees.
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mux.ServeHTTP(w, r.WithContext(rlm.NewContext(r.Context())))
	})
	log.Fatal(http.ListenAndServe(fmt.Sprintf(":%d", int(port)), handler))
}
```

The read methods are `Bool`, `String`, `Float64`, and `CustomValue` (decodes
JSON into a value that you supply). If a flag is missing or has a different
type, `Bool`, `String`, and `Float64` return your fallback, their last
argument, and an error. For a full example with graceful shutdown, refer to
[examples/go/main.go](../../examples/go/main.go).

## Set attributes for targeting

Attributes come from two sources. If the two sources set the same attribute,
the request value replaces the process value.

- **Process attributes** describe the deployment. Set them one time on the SDK.
- **Request attributes** describe the subject of a request. Attach them to the
  request context.

```go
rlm, _ := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPath("/prod/checkout/"),
	realm.WithVersion("v2.3.0"), // sets the "version" attribute
	realm.WithAttributes(map[string]string{
		"environment": "prod",
		"service":     "checkout",
		"buildSha":    sha,
	}),
)

ctx := rlm.NewContextWithEvaluation(r.Context(), realm.EvaluationContext{
	Key:        userID, // the "key" attribute
	Attributes: map[string]string{"tenantId": tenantID, "locationId": locationID},
})
enabled, _ := rlm.Bool(ctx, "new-checkout", false)
```

## Get updates

By default, the SDK gets changes in real time, as the TypeScript SDK does: the
server sends them over server-sent events. If the stream keeps failing (three
attempts in a row, or a minute without a delivery), for example because the
server is at its stream limit or a proxy buffers the stream, the SDK also polls
at the polling interval until the stream recovers. If the server does not
support streaming, the SDK polls, and tries the stream again every few
minutes. To only poll, use `WithStreaming(false)`; the SDK then polls every 15
minutes. To change the interval, use `WithPollingInterval` (at least 1
second):

```go
rlm, err := realm.NewRealm(
	realm.WithHttpClient(c),
	realm.WithPath("/prod/checkout/"),
	realm.WithStreaming(false),
	realm.WithPollingInterval(5*time.Minute),
)
```

To watch a chamber without the SDK, use curl:

```bash
curl -N 'http://localhost:8080/v1/chambers/prod/checkout/?watch=true'
```

The SDK never stops your service: when realm is unreachable it keeps serving
the last flags it loaded (or your fallbacks), and retries with jittered backoff,
honoring `Retry-After`. A refused key (401, 403) or a missing chamber (404) is
retried after minutes rather than seconds. It logs at `info` and above (set
your own logger with `WithLogger`), with a `component=realm` field: the first
failure and the recovery, and repeated failures at most every 5 minutes.

To record which configuration a request ran under (on its spans or logs, for
example), call `Revision` with the request's context. It returns the server's
revision of the snapshot pinned to the context (see `X-Realm-Revision` under
[HTTP API](api.md#http-api)), or `0` before a chamber loads or when the server's
storage does not track revisions.

```go
ctx = rlm.NewContext(ctx)
span.SetAttributes(attribute.String("realm.revision", strconv.FormatUint(rlm.Revision(ctx), 10)))
```

If you cache what you build from flags, such as a page or a response, pin the
chamber, then call `ValidUntil`, then read the flags. `ValidUntil` returns
the next time a schedule in the chamber starts or ends, or the zero time when
none will. Drop what you built then, or at your usual maximum age if that is
sooner:

```go
ctx = rlm.NewContext(ctx) // or NewContextWithEvaluation
expires := time.Now().Add(time.Hour)
if t := rlm.ValidUntil(ctx); !t.IsZero() && t.Before(expires) {
	expires = t
}
banner, _ := rlm.String(ctx, "banner", "")
```

Before the first load, when flags return your fallbacks, it returns the
current time, so that you don't keep them. It cannot know that someone will
change a flag sooner. For that, use a [webhook](cached-pages.md).

The SDK reads flags written by newer realm servers: a targeting rule that uses
an operator it does not know never applies, and a flag of a type it does not
know returns your fallback with an error. The server refuses both in writes it
does not support.

## Measure who got what

During a percentage rollout you will want to compare the contexts that got a
feature with the rest. The SDK counts every value a getter serves (not your
fallback, when a flag is missing or of another type) as the OpenTelemetry
counter `realm.flag.evaluations`, with two attributes:

- `flag`: the flag's key;
- `rule`: the targeting rule that served the value, by its `id`; by its
  position (`#2`) when it has none; or `default`.

It carries no chamber path, so a `WithPathTemplate` over thousands of tenants
adds no series. Chambers that define a flag differently count together: a
rollout's `default` includes the contexts of chambers that override the flag.
Record `ChamberPath(ctx)` yourself where you need it.

Recording the rule rather than the value keeps the number of series bounded,
for string and `custom` flags too; join `rule` to your own metrics by the rule
id. Give rules ids (the UI gives new ones an id such as `r-k3x9q2`): a rule's
position changes when rules are reordered. The ids `default` and those starting
with `#` are reserved.

The SDK uses the global meter provider (`otel.SetMeterProvider`), like its
traces. Counting adds an atomic increment to a flag read (and, on a flag's
first read after the chamber changes, finds its counters), never an allocation
after that; the counts are read when your exporter collects them.

To split a request's outcome (its errors, its latency, a conversion it
records) by what it was served, the SDK also sets each value a getter serves
on the span in the getter's context, when that span records:

- `realm.rule.<flag>`: the rule that served it, named as `rule` above;
- `realm.flag.<flag>`: the value, for boolean and number flags only (string
  and `custom` values can be large or sensitive; the rule names them).

`<flag>` is the flag's key with every character outside `A-Z a-z 0-9 _`
replaced by `_`, so `new-checkout` sets `realm.flag.new_checkout`. Group or
filter your spans by these in any tracing tool. Nothing from the evaluation
context is set; add what you need yourself. A span that does not record
(sampled out) gets nothing, and a read that does not record allocates nothing.
To keep them off a span, read with a context whose span does not record:

```go
quiet := trace.ContextWithSpanContext(ctx, trace.SpanContextFromContext(ctx))
enabled, _ := rlm.Bool(quiet, "new-checkout", false)
```

See [docs/design/monitoring.md](../design/monitoring.md) for why these.
