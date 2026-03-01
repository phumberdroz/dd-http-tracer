# dd-http-tracer

`dd-http-tracer` is a small Go library that instruments `net/http` clients with
Datadog spans for explicit HTTP timing phases (`dns`, `connect`, `tls`, `send`, `first_byte`).

It also includes a small CLI under `cmd/datadoghttptracer` for local debugging with:
- `json`
- `tree`
- `bars` (ANSI terminal view)
- `chrome` (Chrome trace export)

## Install

```bash
go get github.com/phumberdroz/dd-http-tracer
```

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

- The CLI no longer depends on Mermaid / JS renderers.
- The library exports `timedhttp` and can be used directly in any Go service.
