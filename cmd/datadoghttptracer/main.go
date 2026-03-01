package main

import (
	"encoding/json"
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/DataDog/dd-trace-go/v2/ddtrace/ext"
	"github.com/DataDog/dd-trace-go/v2/ddtrace/mocktracer"
	"github.com/DataDog/dd-trace-go/v2/ddtrace/tracer"
	"github.com/phumberdroz/dd-http-tracer/timedhttp"
)

func runRequest(service, url string) (string, error) {
	client := timedhttp.NewClient(timedhttp.WithService(service))

	root := tracer.StartSpan("whatsmyip.workflow", tracer.Tag(ext.ServiceName, service))
	defer root.Finish()

	req, err := http.NewRequestWithContext(tracer.ContextWithSpan(context.Background(), root), http.MethodGet, url, nil)
	if err != nil {
		root.SetTag(ext.Error, true)
		root.SetTag("error.msg", err.Error())
		return "", err
	}

	resp, err := client.Do(req)
	if err != nil {
		root.SetTag(ext.Error, true)
		root.SetTag("error.msg", err.Error())
		return "", err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		root.SetTag(ext.Error, true)
		root.SetTag("error.msg", err.Error())
		return "", err
	}

	trimmed := strings.TrimSpace(string(body))
	root.SetTag("ip.response", trimmed)
	root.SetTag("http.status_code", resp.StatusCode)
	return trimmed, nil
}

func printSpanAsJSON(spans []*mocktracer.Span) {
	for i, s := range spans {
		payload := map[string]interface{}{
			"index":         i,
			"name":          s.OperationName(),
			"service":       s.Tag(ext.ServiceName),
			"trace_id":      s.TraceID(),
			"span_id":       s.SpanID(),
			"parent_id":     s.ParentID(),
			"resource_name": s.Tag(ext.ResourceName),
			"start_time":    s.StartTime(),
			"finish_time":   s.FinishTime(),
			"duration_ms":   float64(s.Duration().Milliseconds()),
			"tags":          s.Tags(),
		}

		output, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			log.Printf("failed to marshal span: %v", err)
			continue
		}
		fmt.Println(string(output))
	}
}

func printDNSSummary(spans []*mocktracer.Span) {
	found := false
	for _, s := range spans {
		dnsValue := s.Tag("http.dns.duration_ms")
		if dnsValue == nil {
			continue
		}
		if !found {
			found = true
			fmt.Println("\nDNS timing summary:")
		}
		httpURL := s.Tag(ext.HTTPURL)
		if httpURL == nil {
			httpURL = "unknown"
		}
		fmt.Printf("- span=%d op=%s url=%s dns_ms=%v\n", s.SpanID(), s.OperationName(), httpURL, dnsValue)
	}
	if !found {
		fmt.Println("\nDNS timing summary: no http.dns.duration_ms tags captured")
	}
}

func printSpanTree(spans []*mocktracer.Span) {
	if len(spans) == 0 {
		return
	}

	byID := make(map[uint64]*mocktracer.Span, len(spans))
	children := make(map[uint64][]*mocktracer.Span, len(spans))
	rootsByTrace := make(map[uint64][]uint64)

	for _, sp := range spans {
		byID[sp.SpanID()] = sp
		if sp.ParentID() == 0 {
			rootsByTrace[sp.TraceID()] = append(rootsByTrace[sp.TraceID()], sp.SpanID())
			continue
		}
		children[sp.ParentID()] = append(children[sp.ParentID()], sp)
	}

	for _, childrenList := range children {
		sort.Slice(childrenList, func(i, j int) bool {
			return childrenList[i].StartTime().Before(childrenList[j].StartTime())
		})
	}

	var traces []uint64
	for traceID := range rootsByTrace {
		traces = append(traces, traceID)
	}
	sort.Slice(traces, func(i, j int) bool { return traces[i] < traces[j] })

	for _, traceID := range traces {
		fmt.Printf("Trace %d\n", traceID)
		roots := rootsByTrace[traceID]
		sort.Slice(roots, func(i, j int) bool {
			return byID[roots[i]].StartTime().Before(byID[roots[j]].StartTime())
		})
		for _, rootID := range roots {
			printSpanTreeNode(byID[rootID], 0, children)
		}
		fmt.Println()
	}
}

func printSpanTreeNode(span *mocktracer.Span, depth int, children map[uint64][]*mocktracer.Span) {
	if span == nil {
		return
	}
	indent := strings.Repeat("  ", depth)
	name := span.OperationName()
	service := span.Tag(ext.ServiceName)
	if service == nil {
		service = ""
	}
	fmt.Printf("%s- %s service=%v duration=%s\n", indent, name, service, span.Duration())
	for _, child := range children[span.SpanID()] {
		printSpanTreeNode(child, depth+1, children)
	}
}

func printSpanBars(spans []*mocktracer.Span) {
	if len(spans) == 0 {
		return
	}

	colorEnabled := isColorSupported()

	type timelineEntry struct {
		span      *mocktracer.Span
		startMSec int64
		duration  int64
		depth     int
	}

	entries := make([]timelineEntry, 0, len(spans))
	byID := make(map[uint64]*mocktracer.Span, len(spans))
	depthByID := make(map[uint64]int)
	startMin := spans[0].StartTime()
	endMax := spans[0].FinishTime()
	for _, s := range spans {
		byID[s.SpanID()] = s
		if s.StartTime().Before(startMin) {
			startMin = s.StartTime()
		}
		if s.FinishTime().After(endMax) {
			endMax = s.FinishTime()
		}
	}

	depthByID[0] = 0
	var resolveDepth func(id uint64, seen map[uint64]bool) int
	resolveDepth = func(id uint64, seen map[uint64]bool) int {
		if d, ok := depthByID[id]; ok {
			return d
		}
		if id == 0 {
			return 0
		}
		if seen[id] {
			return 0
		}
		seen[id] = true
		parentID := uint64(0)
		if sp, ok := byID[id]; ok && sp != nil {
			parentID = sp.ParentID()
		}
		d := 0
		if parentID != 0 {
			d = resolveDepth(parentID, seen) + 1
		}
		depthByID[id] = d
		return d
	}

	for _, s := range spans {
		startMSec := s.StartTime().Sub(startMin).Milliseconds()
		duration := s.Duration().Milliseconds()
		if duration <= 0 {
			duration = 1
		}
		entries = append(entries, timelineEntry{
			span:      s,
			startMSec: startMSec,
			duration:  duration,
			depth:     resolveDepth(s.SpanID(), make(map[uint64]bool)),
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].startMSec == entries[j].startMSec {
			return entries[i].depth < entries[j].depth
		}
		return entries[i].startMSec < entries[j].startMSec
	})

	totalDuration := endMax.Sub(startMin).Milliseconds()
	if totalDuration <= 0 {
		totalDuration = 1
	}

	const maxBarWidth = 80
	scale := float64(maxBarWidth) / float64(totalDuration)

	fmt.Printf("\nSpan bars (duration in ms, relative timeline)\n")
	if colorEnabled {
		fmt.Printf("Colors: %srequest%s %sdns%s %sconnect%s %stls%s %ssend%s %sfirst_byte%s %serror%s\n",
			colorForSpanOp("http.client.request", false),
			colorReset(),
			colorForSpanOp("http.client.dns", false),
			colorReset(),
			colorForSpanOp("http.client.connect", false),
			colorReset(),
			colorForSpanOp("http.client.tls", false),
			colorReset(),
			colorForSpanOp("http.client.send", false),
			colorReset(),
			colorForSpanOp("http.client.first_byte", false),
			colorReset(),
			colorForSpanOp("error", true),
			colorReset(),
		)
	}

	for _, entry := range entries {
		left := int(float64(entry.startMSec) * scale)
		width := int(float64(entry.duration) * scale)
		if width < 1 {
			width = 1
		}
		if left >= maxBarWidth {
			left = maxBarWidth - 1
			width = 1
		}
		if left < 0 {
			left = 0
		}
		if left+width > maxBarWidth {
			width = maxBarWidth - left
		}
		if width < 1 {
			width = 1
		}

		op := entry.span.OperationName()
		label := fmt.Sprintf("%s (%dms)", op, entry.duration)
		if service := entry.span.Tag(ext.ServiceName); service != nil {
			label = fmt.Sprintf("%s service=%v (%dms)", op, service, entry.duration)
		}
		pad := 42
		if entry.depth > 0 {
			connector := "└─ "
			if entry.depth == 1 {
				label = "  " + connector + label
			} else {
				label = strings.Repeat("  ", entry.depth-1) + "└─ " + label
			}
		}

		barColor := colorForSpan(entry.span)
		if !colorEnabled {
			barColor = ""
		}
		fmt.Printf("%s ", padLabel(label, pad))
		fmt.Printf("|%s%s%s| ", strings.Repeat(" ", left), barColor+strings.Repeat("█", width), colorReset())
		fmt.Printf("start=%dms span=%d parent=%d\n", entry.startMSec, entry.span.SpanID(), entry.span.ParentID())
	}
}

func printChromeTrace(spans []*mocktracer.Span) {
	if len(spans) == 0 {
		return
	}

	type chromeEvent struct {
		Name          string                 `json:"name"`
		Cat           string                 `json:"cat"`
		Phase         string                 `json:"ph"`
		TimestampUSec int64                  `json:"ts"`
		DurationUSec  int64                  `json:"dur,omitempty"`
		ProcessID     int                    `json:"pid"`
		ThreadID      string                 `json:"tid"`
		Args          map[string]interface{} `json:"args"`
	}

	type chromeDocument struct {
		TraceEvents []chromeEvent `json:"traceEvents"`
	}

	sort.Slice(spans, func(i, j int) bool {
		return spans[i].StartTime().Before(spans[j].StartTime())
	})

	events := make([]chromeEvent, 0, len(spans))
	seenThreads := make(map[uint64]bool)
	for _, s := range spans {
		if !seenThreads[s.TraceID()] {
			events = append(events, chromeEvent{
				Name:         "thread_name",
				Cat:          "metadata",
				Phase:        "M",
				ProcessID:    1,
				ThreadID:     fmt.Sprintf("trace-%d", s.TraceID()),
				Args:         map[string]interface{}{"name": fmt.Sprintf("trace-%d", s.TraceID())},
			})
			seenThreads[s.TraceID()] = true
		}

		durationUSec := s.Duration().Nanoseconds() / 1000
		if durationUSec <= 0 {
			durationUSec = 1
		}

		args := map[string]interface{}{
			"operation": s.OperationName(),
			"span_id":   s.SpanID(),
			"parent_id": s.ParentID(),
			"trace_id":  s.TraceID(),
			"service":   s.Tag(ext.ServiceName),
			"resource":  s.Tag(ext.ResourceName),
			"tags":      s.Tags(),
		}
		if code := s.Tag(ext.HTTPCode); code != nil {
			args["http.status_code"] = code
		}

		events = append(events, chromeEvent{
			Name:          s.OperationName(),
			Cat:           "datadog.span",
			Phase:         "X",
			TimestampUSec: s.StartTime().UnixNano() / int64(time.Microsecond),
			DurationUSec:  durationUSec,
			ProcessID:     1,
			ThreadID:      fmt.Sprintf("trace-%d", s.TraceID()),
			Args:          args,
		})
	}

	payload, err := json.MarshalIndent(chromeDocument{TraceEvents: events}, "", "  ")
	if err != nil {
		log.Printf("failed to build Chrome trace payload: %v", err)
		return
	}

	tmp, err := os.CreateTemp("", "datadog-chrome-trace-*.json")
	if err != nil {
		log.Printf("failed to create temporary trace file: %v", err)
		return
	}
	defer tmp.Close()

	if _, err := tmp.Write(payload); err != nil {
		log.Printf("failed to write trace file: %v", err)
		return
	}
	fmt.Printf("Chrome trace written to: %s\n", tmp.Name())
	fmt.Println("Open chrome://tracing in Chrome and click 'Load', then choose this file.")
}

func padLabel(label string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(label)
	if len(runes) < max {
		return label + strings.Repeat(" ", max-len(runes))
	}
	return string(runes[:max])
}

func isColorSupported() bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	if os.Getenv("NO_COLOR") != "" {
		return false
	}
	return true
}

func colorForSpan(span *mocktracer.Span) string {
	if span.Tag(ext.Error) == true {
		return colorForSpanOp("error", true)
	}
	return colorForSpanOp(span.OperationName(), false)
}

func colorForSpanOp(op string, forceError bool) string {
	if forceError {
		return "\x1b[38;5;196m"
	}
	switch {
	case strings.HasPrefix(op, "http.client.request"):
		return "\x1b[38;5;39m"
	case strings.HasPrefix(op, "http.client.dns"):
		return "\x1b[38;5;69m"
	case strings.HasPrefix(op, "http.client.get_conn"):
		return "\x1b[38;5;75m"
	case strings.HasPrefix(op, "http.client.connect"):
		return "\x1b[38;5;214m"
	case strings.HasPrefix(op, "http.client.tls"):
		return "\x1b[38;5;201m"
	case strings.HasPrefix(op, "http.client.send"):
		return "\x1b[38;5;43m"
	case strings.HasPrefix(op, "http.client.first_byte"):
		return "\x1b[38;5;208m"
	default:
		return "\x1b[38;5;250m"
	}
}

func colorReset() string {
	return "\x1b[0m"
}

func dumpSpans(spans []*mocktracer.Span, mode string) {
	if len(spans) == 0 {
		fmt.Println("No spans captured")
		os.Exit(0)
	}

	sort.Slice(spans, func(i, j int) bool {
		return spans[i].StartTime().Before(spans[j].StartTime())
	})
	printDNSSummary(spans)

	switch strings.ToLower(mode) {
	case "tree":
		printSpanTree(spans)
	case "bars":
		printSpanBars(spans)
	case "chrome":
		printChromeTrace(spans)
	case "json":
		fallthrough
	default:
		printSpanAsJSON(spans)
	}
}

func main() {
	real := flag.Bool("real", false, "Use a running Datadog agent + reporter instead of mock tracer")
	url := flag.String("url", "https://api.ipify.org?format=json", "URL to call")
	service := flag.String("service", "whatsmyip-demo", "Datadog service name")
	viz := flag.String("viz", "json", "Output mode for mock spans: json, tree, bars, chrome")
	flag.Parse()

	if *real {
		if err := tracer.Start(tracer.WithService(*service)); err != nil {
			log.Fatalf("failed to start tracer: %v", err)
		}
		defer tracer.Stop()

		body, err := runRequest(*service, *url)
		if err != nil {
			log.Fatalf("request failed: %v", err)
		}
		fmt.Printf("Response: %s\n", body)
		fmt.Println("Real tracer mode enabled: inspect this trace in Datadog APM under service=\"" + *service + "\".")
		fmt.Println("Ensure DD_AGENT_HOST / DD_AGENT_PORT are set and a Datadog agent is reachable.")
		return
	}

	mt := mocktracer.Start()
	defer mt.Stop()

	body, err := runRequest(*service, *url)
	if err != nil {
		log.Fatalf("request failed: %v", err)
	}
	fmt.Printf("Response: %s\n", body)

	spans := mt.FinishedSpans()
	dumpSpans(spans, *viz)
}
