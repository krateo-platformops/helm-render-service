package render

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The trusted dev mode is used here because the bounds hold in every mode.

func TestOCIPullStopsAtTheByteLimit(t *testing.T) {
	chart := bytes.Repeat([]byte("x"), 64<<20)
	sent := make(chan int, 10)
	reg := newStandIn(t, true, ociRegistry{chart: chart, serveChart: func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(chart)))
		total := 0
		for total < len(chart) {
			n, err := w.Write(chart[total : total+64<<10])
			total += n
			if err != nil {
				break
			}
		}
		sent <- total
	}})
	l := &Loader{AllowHTTP: true, MaxChartBytes: 1024}
	err := load(t, l, ChartSpec{URL: "oci://" + reg.at("127.0.0.1") + "/demo/chart:0.1.0"})
	if err == nil || !strings.Contains(err.Error(), "1024 byte limit") {
		t.Errorf("Load = %v, want an error stating the 1024 byte limit", err)
	}
	select {
	case n := <-sent:
		if n >= len(chart) {
			t.Errorf("the registry sent all %d bytes, want the pull to stop early", n)
		}
	case <-time.After(5 * time.Second):
		t.Error("the registry is still sending after the pull ended")
	}
}

// A chart slightly above the limit fits the pull's budget and is still refused.
func TestOCIChartJustAboveTheLimitRefused(t *testing.T) {
	chart := demoArchive(t)
	reg := newStandIn(t, true, ociRegistry{chart: chart})
	spec := ChartSpec{URL: "oci://" + reg.at("127.0.0.1") + "/demo/chart:0.1.0"}
	if err := load(t, &Loader{AllowHTTP: true, MaxChartBytes: int64(len(chart))}, spec); err != nil {
		t.Errorf("at the limit: Load = %v, want the chart", err)
	}
	if err := load(t, &Loader{AllowHTTP: true, MaxChartBytes: int64(len(chart)) - 1}, spec); err == nil || !strings.Contains(err.Error(), "byte limit") {
		t.Errorf("above the limit: Load = %v, want an error stating the limit", err)
	}
}

func TestOCIPullEndsWithTheDeadline(t *testing.T) {
	release := make(chan struct{})
	ended := make(chan struct{}, 10)
	reg := newStandIn(t, true, ociRegistry{chart: demoArchive(t), serveChart: func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
			ended <- struct{}{}
		case <-release:
		}
	}})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_, _, err := (&Loader{AllowHTTP: true}).Load(ctx, ChartSpec{URL: "oci://" + reg.at("127.0.0.1") + "/demo/chart:0.1.0"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Load = %v, want the deadline error", err)
	}
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Error("the request is still open 5s after the deadline")
	}
}
