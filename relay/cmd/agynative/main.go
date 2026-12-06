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
	cacheDir := flags.String("cache-dir", "", "directory keeping identity.json, the agy release last advertised")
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
	// an earlier run. The updater then follows agy's release manifest; a new
	// release is advertised once its changelist is read with Range requests.
	logf := func(format string, a ...any) { fmt.Fprintf(os.Stderr, "agynative: "+format+"\n", a...) }
	saved := ""
	if *cacheDir != "" {
		saved = filepath.Join(*cacheDir, "identity.json")
		loadIdentity(saved)
	}
	updater := newIdentityUpdater(saved, &http.Client{Transport: upstream}, logf)
	go updater.run(ctx)

	relay := newServer(&http.Client{Transport: upstream}, secret)
	relay.versionRejected = updater.versionRejected
	relay.logf = logf
	srv := &http.Server{
		Handler:           relay.handler(),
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
