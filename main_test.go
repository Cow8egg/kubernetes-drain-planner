package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Cow8egg/kubernetes-drain-planner/planner"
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

func TestAmbiguousApproval(t *testing.T) {
	for _, body := range []string{
		`{"nodes":[{"consent":false,"consent":true}]}`,
		`{"nodes":[{"consent":false,"Consent":true}]}`,
		`{"nodes":[{"consent":false,"con\u0073ent":true}]}`,
		`{"minimumReady":{"api":1,"api":0}}`,
	} {
		name := filepath.Join(t.TempDir(), "observed.json")
		if err := os.WriteFile(name, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		var input planner.Snapshot
		if err := read(name, &input); err == nil {
			t.Fatal("ambiguous safety constraints accepted")
		}
	}
}
