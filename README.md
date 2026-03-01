# dd-http-tracer

`dd-http-tracer` is a small Go library that instruments `net/http` clients with
Datadog spans for explicit HTTP timing phases (`dns`, `connect`, `tls`, `send`, `first_byte`).

It also includes a small CLI under `cmd/datadoghttptracer` for local debugging with:
- `json`
- `tree`
- `bars` (ANSI terminal view)

## Install

```bash
go get github.com/phumberdroz/dd-http-tracer
```

## Important: intended use and trade-offs

This package is intentionally designed for local debugging and learning, not for production workloads.

The goal is to make timing internals (especially DNS lookup, connect, TLS handshake, send, and first-byte latency) easy to inspect as explicit subspans and visualize quickly in the Datadog UI.

Use this only if you understand and accept the trade-offs compared with the official Datadog HTTP tracer:

- Limited scope: this tracer only instruments outbound client timing phases and a request span.
- Fewer defaults and integrations than the official SDK (for example: reduced policy surface, fewer redaction/sampling heuristics, and less production hardening).
- Higher risk of missing edge cases in real-world services (load balancing, retries, complex transport customizations, and operational safeguards).
- More suitable for experiments, local reproduction, and one-off diagnostics.

If you need production-grade behavior, correlation, and maintenance guarantees, use the official Datadog tracer package:

`github.com/DataDog/dd-trace-go/contrib/net/http/v2`

This project is AI-generated and should be treated as a debugging prototype.

## Use as a library

```go
package main

import (
	"fmt"
	"io"
	"net/http"

	"github.com/phumberdroz/dd-http-tracer/timedhttp"
)

func main() {
	client := timedhttp.NewClient(
		timedhttp.WithService("checkout-service"),
		timedhttp.WithRequestSpanName("http.client.request"),
	)

	req, _ := http.NewRequest(http.MethodGet, "https://api.ipify.org?format=json", nil)
	resp, err := client.Do(req)
	if err != nil {
		panic(err)
	}
	defer resp.Body.Close()

	b, _ := io.ReadAll(resp.Body)
	fmt.Println(string(b))
}
```

## CLI demo

From the repo root:

```bash
go run ./cmd/datadoghttptracer --url https://api.ipify.org?format=json --viz=bars
```

Use no-op tracer mode (default):

```bash
go run ./cmd/datadoghttptracer --viz=tree
```

Use a running Datadog agent (real export):

```bash
go run ./cmd/datadoghttptracer --real
```

## Notes

- The library exports `timedhttp` and can be used directly in any Go service.
- This package was generated with the ChatGPT/`codex` AI workflow.
