package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStrictInput(t *testing.T) {
	for _, body := range []string{"{} {}", "{", `{"surplus":0}`, strings.Repeat("x", 2<<20+1)} {
		name := filepath.Join(t.TempDir(), "input")
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := read(name, &struct{}{}); err == nil {
			t.Fatal("accepted malformed input")
		}
	}
}
