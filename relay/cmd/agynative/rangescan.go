package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// buildCLPattern matches the google3 source path stamped into every agy build,
// e.g. "google_src/files/1036773067/depot/google3". The number is the
// changelist agy reports as "cl=<n>" in its User-Agent.
var buildCLPattern = regexp.MustCompile(`google_src/files/([0-9]{6,12})/depot/`)

// rangeScanner reads a release's changelist from its artifact with HTTP Range
// requests instead of downloading it. In agy 1.5.25 (281153824 bytes) the
// stamp first occurs at 34.9% of the file and again at 85.9%, so the scan
// starts at startPercent and widens outward, alternating below and above.
// Each window also re-reads the overlap bytes before it, so a stamp
// straddling two windows is found. After budget bytes the scan gives up.
type rangeScanner struct {
	httpc        *http.Client
	window       int64
	overlap      int64
	budget       int64
	startPercent int64
	timeout      time.Duration // per request
}

func defaultScanner(httpc *http.Client) rangeScanner {
	return rangeScanner{httpc: httpc, window: 4 << 20, overlap: 64, budget: 96 << 20, startPercent: 34, timeout: 60 * time.Second}
}

var errRangeIgnored = errors.New("server ignored the Range header")

// changelist returns the build changelist stamped into the object at url.
func (rs rangeScanner) changelist(ctx context.Context, url string) (string, error) {
	_, size, err := rs.fetch(ctx, url, 0, 1)
	if err != nil {
		return "", err
	}
	spent := int64(1)
	start := size * rs.startPercent / 100
	next := [2]int64{0, -1} // next window index above / below start
	exhausted := [2]bool{}
	for side := 0; !exhausted[0] || !exhausted[1]; side ^= 1 {
		if exhausted[side] {
			continue
		}
		index := next[side]
		if side == 0 {
			next[side]++
		} else {
			next[side]--
		}
		from := start + index*rs.window
		to := min(from+rs.window, size)
		from = max(from-rs.overlap, 0)
		if from >= to {
			exhausted[side] = true
			continue
		}
		if side == 1 && from == 0 {
			exhausted[side] = true // this window reaches the first byte
		}
		if side == 0 && to == size {
			exhausted[side] = true
		}
		if spent+(to-from) > rs.budget {
			return "", fmt.Errorf("no changelist stamp within %d scanned bytes of %d", spent, size)
		}
		chunk, _, err := rs.fetch(ctx, url, from, to)
		if err != nil {
			return "", err
		}
		spent += to - from
		if m := buildCLPattern.FindSubmatch(chunk); m != nil {
			return string(m[1]), nil
		}
	}
	return "", fmt.Errorf("no changelist stamp in %d bytes", size)
}

// fetch reads bytes [from, to) and returns them with the object's total size.
// Anything but a 206 for exactly that range is refused unread, so a server
// ignoring Range never streams the whole object.
func (rs rangeScanner) fetch(ctx context.Context, url string, from, to int64) ([]byte, int64, error) {
	ctx, cancel := context.WithTimeout(ctx, rs.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", from, to-1))
	resp, err := rs.httpc.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusPartialContent {
		return nil, 0, fmt.Errorf("%w (status %s)", errRangeIgnored, resp.Status)
	}
	size, ok := contentRangeSize(resp.Header.Get("Content-Range"), from, to)
	if !ok {
		return nil, 0, fmt.Errorf("unexpected Content-Range %q for bytes %d-%d", resp.Header.Get("Content-Range"), from, to-1)
	}
	buf := make([]byte, to-from)
	if _, err := io.ReadFull(io.LimitReader(resp.Body, to-from), buf); err != nil {
		return nil, 0, fmt.Errorf("range %d-%d: %w", from, to-1, err)
	}
	return buf, size, nil
}

// contentRangeSize checks "bytes <from>-<to-1>/<size>" and returns size.
func contentRangeSize(header string, from, to int64) (int64, bool) {
	spec, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return 0, false
	}
	span, total, ok := strings.Cut(spec, "/")
	if !ok || span != fmt.Sprintf("%d-%d", from, to-1) {
		return 0, false
	}
	size, err := strconv.ParseInt(total, 10, 64)
	if err != nil || size < to {
		return 0, false
	}
	return size, true
}
