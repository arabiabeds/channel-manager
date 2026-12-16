package main_test

import (
	"strings"
	"testing"
)

func TestBinaryImportHotelsWithoutDB(t *testing.T) {
	bin := buildBinary(t)

	t.Run("unknown subcommand mentions import-hotels", func(t *testing.T) {
		r := run(t, bin, nil, "frobnicate")
		if r.code == 0 {
			t.Fatalf("exit 0 for unknown subcommand; output:\n%s", r.output)
		}
		if !strings.Contains(r.output, "import-hotels") {
			t.Errorf("unknown-command output does not mention import-hotels:\n%s", r.output)
		}
	})

	t.Run("import-hotels without a file", func(t *testing.T) {
		r := run(t, bin, []string{"DATABASE_URL=postgres://u:p@127.0.0.1:1/db?sslmode=disable"}, "import-hotels")
		if r.code == 0 {
			t.Fatalf("exit 0 without a file; output:\n%s", r.output)
		}
		if !strings.Contains(r.output, "usage: channel-manager import-hotels <file.csv>") {
			t.Errorf("output does not show the usage:\n%s", r.output)
		}
	})
}
