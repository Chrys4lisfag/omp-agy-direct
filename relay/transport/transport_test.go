package transport

import (
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"reflect"
	"testing"
	"time"
)

type clientHello struct {
	ciphers    []uint16
	extensions []uint16
	groups     []uint16
	keyShares  []uint16
	sigAlgs    []uint16
	versions   []uint16
	alpn       []string
}

// recordClientHello runs the client half of a handshake against a pipe and
// returns the first TLS record it writes.
func recordClientHello(t *testing.T, cfg *tls.Config) []byte {
	t.Helper()
	client, server := net.Pipe()
	defer server.Close()
	go func() {
		conn := tls.Client(client, cfg)
		_ = conn.Handshake()
		_ = client.Close()
	}()
	_ = server.SetReadDeadline(time.Now().Add(5 * time.Second))
	header := make([]byte, 5)
	if _, err := io.ReadFull(server, header); err != nil {
		t.Fatalf("read record header: %v", err)
	}
	body := make([]byte, binary.BigEndian.Uint16(header[3:]))
	if _, err := io.ReadFull(server, body); err != nil {
		t.Fatalf("read record body: %v", err)
	}
	return body
}

func u16list(b []byte) []uint16 {
	out := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		out = append(out, binary.BigEndian.Uint16(b[i:]))
	}
	return out
}

func parseClientHello(t *testing.T, hs []byte) clientHello {
	t.Helper()
	if hs[0] != 1 {
		t.Fatalf("not a ClientHello: type %d", hs[0])
	}
	p := 4 + 2 + 32
	p += 1 + int(hs[p]) // session id
	n := int(binary.BigEndian.Uint16(hs[p:]))
	hello := clientHello{ciphers: u16list(hs[p+2 : p+2+n])}
	p += 2 + n
	p += 1 + int(hs[p]) // compression methods
	end := p + 2 + int(binary.BigEndian.Uint16(hs[p:]))
	p += 2
	for p < end {
		kind := binary.BigEndian.Uint16(hs[p:])
		size := int(binary.BigEndian.Uint16(hs[p+2:]))
		data := hs[p+4 : p+4+size]
		p += 4 + size
		hello.extensions = append(hello.extensions, kind)
		switch kind {
		case 10:
			hello.groups = u16list(data[2:])
		case 13:
			hello.sigAlgs = u16list(data[2:])
		case 16:
			for i := 2; i < len(data); i += 1 + int(data[i]) {
				hello.alpn = append(hello.alpn, string(data[i+1:i+1+int(data[i])]))
			}
		case 43:
			hello.versions = u16list(data[1:])
		case 51:
			for i := 2; i < len(data); i += 4 + int(binary.BigEndian.Uint16(data[i+2:])) {
				hello.keyShares = append(hello.keyShares, binary.BigEndian.Uint16(data[i:]))
			}
		}
	}
	return hello
}

// TestClientHelloMatchesAgy compares the transport's ClientHello with the one
// recorded from agy.exe 1.5.19 (sha256 32cae15a…dfd5e) connecting to
// daily-cloudcode-pa.googleapis.com through a pass-through CONNECT proxy, and
// re-recorded from agy.exe 1.5.25 (sha256 c6b97f2e…e954, 2026-12-06): every
// compared field is unchanged, and 1.5.25 sends the same hello to
// www.googleapis.com, aicode.googleapis.com and lh3.googleusercontent.com. The
// content of signature_algorithms_cert (extension 50) is not compared: agy
// lists ML-DSA there (0x0904-0x0906 first, 15 entries) and crypto/tls cannot.
func TestClientHelloMatchesAgy(t *testing.T) {
	want := clientHello{
		ciphers: []uint16{
			0xc02b, 0xc02f, 0xc02c, 0xc030, 0xcca9, 0xcca8, 0xc009, 0xc013, 0xc00a, 0xc014,
			0x1301, 0x1302, 0x1303,
		},
		extensions: []uint16{0, 11, 65281, 23, 18, 5, 10, 13, 50, 16, 43, 51},
		groups:     []uint16{4588, 4587, 4589, 29, 23, 24, 25},
		keyShares:  []uint16{4588, 29},
		sigAlgs: []uint16{
			0x0904, 0x0905, 0x0906, 0x0804, 0x0403, 0x0807, 0x0805, 0x0806,
			0x0401, 0x0501, 0x0601, 0x0503, 0x0603,
		},
		versions: []uint16{0x0304, 0x0303},
		alpn:     []string{"http/1.1"},
	}

	cfg := New().TLSClientConfig.Clone()
	cfg.ServerName = "daily-cloudcode-pa.googleapis.com"
	got := parseClientHello(t, recordClientHello(t, cfg))

	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ClientHello drifted from agy.exe\n got: %+v\nwant: %+v", got, want)
	}
}
