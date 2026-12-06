package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const testStamp = "googlefile:/google_src/files/1040000123/depot/google3"

// fakeArtifact serves size bytes of filler, holding testStamp at an offset
// (none when negative), and honors single Range requests unless ignoreRange.
type fakeArtifact struct {
	size        int64
	at          atomic.Int64
	ignoreRange bool
	requests    atomic.Int32
	served      atomic.Int64
}

func newArtifact(size, at int64) *fakeArtifact {
	a := &fakeArtifact{size: size}
	a.at.Store(at)
	return a
}

func (a *fakeArtifact) place(at int64) { a.at.Store(at) }

func (a *fakeArtifact) byteAt(i int64) byte {
	if at := a.at.Load(); at >= 0 && i >= at && i < at+int64(len(testStamp)) {
		return testStamp[i-at]
	}
	return 'x'
}

func (a *fakeArtifact) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.requests.Add(1)
	if a.ignoreRange {
		w.WriteHeader(http.StatusOK)
		chunk := []byte(strings.Repeat("x", 32<<10))
		for {
			n, err := w.Write(chunk)
			a.served.Add(int64(n))
			if err != nil || r.Context().Err() != nil {
				return
			}
		}
	}
	spec, _ := strings.CutPrefix(r.Header.Get("Range"), "bytes=")
	lo, hi, _ := strings.Cut(spec, "-")
	from, err1 := strconv.ParseInt(lo, 10, 64)
	to, err2 := strconv.ParseInt(hi, 10, 64)
	if err1 != nil || err2 != nil || from > to || from >= a.size {
		w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
		return
	}
	to = min(to, a.size-1)
	body := make([]byte, to-from+1)
	for i := range body {
		body[i] = a.byteAt(from + int64(i))
	}
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", from, to, a.size))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusPartialContent)
	n, _ := w.Write(body)
	a.served.Add(int64(n))
}

// testScanner scales the production scan down: 4 KiB windows, 64 KiB budget.
func testScanner(httpc *http.Client) rangeScanner {
	return rangeScanner{httpc: httpc, window: 4096, overlap: 64, budget: 64 << 10, startPercent: 34, timeout: 5 * time.Second}
}

func scanArtifact(t *testing.T, a *fakeArtifact) (string, error) {
	t.Helper()
	srv := httptest.NewServer(a)
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return testScanner(srv.Client()).changelist(ctx, srv.URL)
}

func TestRangeScanFindsChangelist(t *testing.T) {
	// The scan of a 100000-byte object starts at 34000: windows run
	// [33936,38096), [29840,34000), [38032,42192), ... plus the size probe.
	cases := []struct {
		name     string
		at       int64
		requests int32
	}{
		{"in the first window", 35_000, 2},
		{"below, after widening", 31_000, 3},
		{"above, after widening further", 40_000, 4},
		{"straddling the first window's end", 38_096 - 10, 4},
		{"straddling the start of the first window", 34_000 - 10, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := newArtifact(100_000, tc.at)
			cl, err := scanArtifact(t, a)
			if err != nil || cl != "1040000123" {
				t.Fatalf("changelist = %q, %v", cl, err)
			}
			if got := a.requests.Load(); got != tc.requests {
				t.Fatalf("%d requests, want %d", got, tc.requests)
			}
		})
	}
}

func TestRangeScanWithoutStampStopsAtBudget(t *testing.T) {
	a := newArtifact(10_000_000, -1)
	if _, err := scanArtifact(t, a); err == nil {
		t.Fatal("found a changelist in an object without one")
	}
	if served := a.served.Load(); served > 64<<10 {
		t.Fatalf("scanned %d bytes, budget is %d", served, 64<<10)
	}
}

func TestRangeScanWithoutStampCoversSmallObject(t *testing.T) {
	a := newArtifact(20_000, -1)
	if _, err := scanArtifact(t, a); err == nil {
		t.Fatal("found a changelist in an object without one")
	}
	if served := a.served.Load(); served < 20_000 {
		t.Fatalf("scanned %d bytes of a 20000-byte object", served)
	}
}

func TestRangeScanAbortsWhenRangeIsIgnored(t *testing.T) {
	a := newArtifact(100_000, 35_000)
	a.ignoreRange = true
	start := time.Now()
	_, err := scanArtifact(t, a)
	if !errors.Is(err, errRangeIgnored) {
		t.Fatalf("err = %v, want errRangeIgnored", err)
	}
	if a.requests.Load() != 1 {
		t.Fatalf("%d requests after a 200, want 1", a.requests.Load())
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("abort took %s: the body was read", elapsed)
	}
}
