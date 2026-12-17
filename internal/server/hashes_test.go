package server

import (
	"errors"
	"strings"
	"testing"
	"testing/iotest"
)

func TestHashReader(t *testing.T) {
	hashes, err := hashReader(iotest.HalfReader(iotest.OneByteReader(strings.NewReader("abc"))))
	if err != nil {
		t.Fatal(err)
	}
	if hashes.MD5 != "900150983cd24fb0d6963f7d28e17f72" {
		t.Fatalf("MD5 = %q", hashes.MD5)
	}
	if hashes.SHA256 != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("SHA-256 = %q", hashes.SHA256)
	}
}

func TestHashReaderReportsReadFailure(t *testing.T) {
	readErr := errors.New("read failed")
	if _, err := hashReader(iotest.ErrReader(readErr)); !errors.Is(err, readErr) {
		t.Fatalf("hashReader error = %v, want wrapped %v", err, readErr)
	}
}
