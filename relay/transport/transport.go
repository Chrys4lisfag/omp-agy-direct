// Package transport builds the HTTP transport whose wire shape matches real
// agy.exe: HTTP/1.1 only, and a TLS ClientHello identical to agy's.
//
// The match covers what JA3 and JA4 read: cipher suites, extension order,
// groups, key shares, signature algorithms and ALPN. One extension still
// differs: signature_algorithms_cert (50) from agy also lists ML-DSA, which
// crypto/tls offers no way to add.
//
// It depends on three things, all verified against a ClientHello recorded from
// agy.exe 1.5.19 on 2026-11-28:
//
//   - the Go toolchain: agy is built with a Google go1.28 fork; public Go 1.27
//     produces the same cipher, group, key-share and signature-algorithm lists
//     (ML-KEM hybrids and ML-DSA included). Go 1.26 lacks the ML-DSA entries.
//   - the `go` line of the main module's go.mod, which selects GODEBUG
//     defaults: below 1.27 the hello silently changes.
//   - an ALPN extension offering only "http/1.1". A transport with a custom
//     DialContext and no NextProtos sends no ALPN extension at all.
//
// TestClientHelloMatchesAgy pins the matching fields, so a toolchain bump that
// changes them fails the build instead of the fingerprint.
package transport

import (
	"crypto/tls"
	"net"
	"net/http"
	"time"
)

// New returns a transport shaped like agy.exe's cloudcode-pa client. It uses
// no proxy; callers that want one set Proxy or DialContext themselves.
//
// Pool tuning: Go's default of two idle connections per host makes concurrent
// turns pay a fresh TCP+TLS handshake; 16 covers several parallel sessions.
// Idle connections live five minutes so a pause between agent turns keeps its
// warm socket.
func New() *http.Transport {
	return &http.Transport{
		ForceAttemptHTTP2:     false,
		TLSClientConfig:       &tls.Config{NextProtos: []string{"http/1.1"}},
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   16,
		IdleConnTimeout:       5 * time.Minute,
		ResponseHeaderTimeout: 60 * time.Second,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
	}
}

// NewClient wraps New in a client. A zero timeout suits streaming calls.
func NewClient(timeout time.Duration) *http.Client {
	return &http.Client{Transport: New(), Timeout: timeout}
}

// This file is duplicated in Chrys4lisfag/sub2api at
// backend/third_party/agymimic/transport/ (production gateway). Apply a Go
// toolchain bump or any edit to both copies, and keep TestClientHelloMatchesAgy
// identical in both. (Kept at the end of the file: lines added above code
// shift the binary's line table and change the pinned release hashes.)
