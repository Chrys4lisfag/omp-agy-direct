// agynative is a loopback relay that speaks the Antigravity CLI (agy) wire
// protocol to Google on behalf of a local client.
//
// The client sends Gemini API requests to this process; it sends them on as
// agy would: same TLS ClientHello, headers, request envelope and JSON bytes.
// It holds no credentials. Each request carries its own Google access token.
//
//	agynative serve [--listen 127.0.0.1:0] [--cache-dir DIR]
//
// The shared secret is read from AGYNATIVE_SECRET. Once listening, one JSON
// line is written to stdout: {"listen":"127.0.0.1:PORT","version":"…"}.
// The process exits when stdin closes, so it never outlives its parent.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/Chrys4lisfag/omp-agy-direct/relay/fingerprint"
	"github.com/Chrys4lisfag/omp-agy-direct/relay/transport"
)

// version is stamped by the release build (-ldflags "-X main.version=…").
var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version, goVersion())
		return
	}
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "serve" {
		args = args[1:]
	}
	if err := serve(args); err != nil {
		fmt.Fprintln(os.Stderr, "agynative:", err)
		os.Exit(1)
	}
}

func goVersion() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		return info.GoVersion
	}
	return ""
}

func serve(args []string) error {
	useBuiltinIdentity()
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := flags.String("listen", "127.0.0.1:0", "loopback address to listen on")
	cacheDir := flags.String("cache-dir", "", "directory caching the agy build used to read the advertised identity")
	keepAlive := flags.Bool("ignore-stdin", false, "keep running after stdin closes")
	if err := flags.Parse(args); err != nil {
		return err
	}
	secret := os.Getenv("AGYNATIVE_SECRET")
	if len(secret) < 16 {
		return errors.New("AGYNATIVE_SECRET must be set to at least 16 characters")
	}

	listener, err := net.Listen("tcp", *listen)
	if err != nil {
		return err
	}
	if addr, ok := listener.Addr().(*net.TCPAddr); !ok || !addr.IP.IsLoopback() {
		_ = listener.Close()
		return fmt.Errorf("refusing to listen on non-loopback address %s", listener.Addr())
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	// Like agy, honor HTTPS_PROXY and friends from the environment.
	upstream := transport.New()
	upstream.Proxy = http.ProxyFromEnvironment

	// The advertised agy identity is the built-in one, or a newer one saved by
	// an earlier run. A cheap manifest check then looks for a newer release;
	// only then, after installDelay, is the release downloaded to read its
	// changelist, and the new identity is advertised once read. Without a
	// cache directory nothing is checked or downloaded.
	if *cacheDir != "" {
		saved := filepath.Join(*cacheDir, "identity.json")
		loadIdentity(saved)
		logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, format+"\n", a...) }
		check := versionCheck{
			path: saved,
			manifestVersion: func(ctx context.Context) (string, error) {
				return fetchManifestVersion(ctx, &http.Client{Transport: upstream}, manifestURL())
			},
			after: afterDelay,
			install: func(ctx context.Context) {
				fingerprint.Install(ctx, fingerprint.Options{
					CacheDir:   *cacheDir,
					HTTPClient: &http.Client{Transport: upstream, Timeout: 10 * time.Minute},
					OnUpdate: func(s *fingerprint.Snapshot) {
						saveIdentity(saved, savedIdentity{Version: s.Version, GoVersion: s.GoVersion, BuildCL: s.BuildCL})
					},
					Logger: logf,
				})
			},
			logf: logf,
		}
		go check.run(ctx)
	}

	srv := &http.Server{
		Handler:           newServer(&http.Client{Transport: upstream}, secret).handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ready, _ := json.Marshal(map[string]string{"listen": listener.Addr().String(), "version": version})
	fmt.Println(string(ready))

	if !*keepAlive {
		go func() {
			_, _ = io.Copy(io.Discard, os.Stdin)
			stop()
		}()
	}
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
