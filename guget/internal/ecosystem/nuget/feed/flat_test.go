package feed

import (
	"archive/zip"
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"testing"
	"time"
)

func testZip(t *testing.T, names ...string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range names {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store, Modified: time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)})
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte("content of " + name))
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func sha(data []byte) string {
	sum := sha512.Sum512(data)
	return base64.StdEncoding.EncodeToString(sum[:])
}

// A signed package's content hash is the hash of the package without its
// signature entry, wherever the entry is; an unsigned one hashes whole.
func TestContentHashLeavesOutTheSignature(t *testing.T) {
	unsigned := testZip(t, "A.nuspec", "lib/netstandard2.0/A.dll")
	if got, err := ContentHash(unsigned); err != nil || got != sha(unsigned) {
		t.Fatalf("unsigned: %q, %v; want the file's hash", got, err)
	}
	for _, names := range [][]string{
		{"A.nuspec", "lib/netstandard2.0/A.dll", ".signature.p7s"},
		{".signature.p7s", "A.nuspec", "lib/netstandard2.0/A.dll"},
		{"A.nuspec", ".signature.p7s", "lib/netstandard2.0/A.dll"},
	} {
		got, err := ContentHash(testZip(t, names...))
		if err != nil || got != sha(unsigned) {
			t.Errorf("%v: %q, %v; want the unsigned package's hash", names, got, err)
		}
	}
	// Only an entry at the root is the signature.
	nested := testZip(t, "A.nuspec", "lib/.signature.p7s")
	if got, _ := ContentHash(nested); got != sha(nested) {
		t.Errorf("a nested .signature.p7s was left out")
	}
}
