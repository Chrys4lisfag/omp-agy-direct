package fingerprint

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func writeBinary(t *testing.T, content []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agy.bin")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestExtractBuildCL(t *testing.T) {
	stamp := []byte("googlefile:/google_src/files/1030252320/depot/google3")

	t.Run("finds the stamp", func(t *testing.T) {
		got, err := extractBuildCL(writeBinary(t, append(bytes.Repeat([]byte{0}, 1024), stamp...)))
		if err != nil || got != "1030252320" {
			t.Fatalf("got %q, %v", got, err)
		}
	})

	// The scanner reads 4 MiB chunks; a stamp split across two reads must
	// still be found, in every alignment.
	t.Run("finds a stamp straddling the chunk boundary", func(t *testing.T) {
		const chunk = 4 << 20
		for _, offset := range []int{chunk - len(stamp) + 1, chunk - 20, chunk - 1, chunk} {
			content := bytes.Repeat([]byte{0xAA}, offset)
			content = append(content, stamp...)
			content = append(content, bytes.Repeat([]byte{0xBB}, 4096)...)
			got, err := extractBuildCL(writeBinary(t, content))
			if err != nil || got != "1030252320" {
				t.Fatalf("offset %d: got %q, %v", offset, got, err)
			}
		}
	})

	t.Run("returns empty for a binary without a stamp", func(t *testing.T) {
		got, err := extractBuildCL(writeBinary(t, bytes.Repeat([]byte("google_src/files/x/depot/"), 400_000)))
		if err != nil || got != "" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
}

func TestPruneSupersededBinariesKeepsOnlyCurrentPlatformBuild(t *testing.T) {
	dir := t.TempDir()
	touch := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	current := touch("agy-windows_amd64-1.5.18.bin")
	touch("agy-windows_amd64-1.5.17.bin")
	touch("agy-windows_amd64-1.2.7.bin")
	otherPlatform := touch("agy-linux_amd64-1.5.17.bin")
	unrelated := touch("notes.txt")

	r := New(Options{Platform: "windows_amd64", CacheDir: dir})
	r.pruneSupersededBinaries(current)

	left, _ := filepath.Glob(filepath.Join(dir, "*"))
	want := map[string]bool{current: true, otherPlatform: true, unrelated: true}
	if len(left) != len(want) {
		t.Fatalf("left %v", left)
	}
	for _, path := range left {
		if !want[path] {
			t.Fatalf("unexpected survivor %s", path)
		}
	}
}
