package pipeline

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/iMaNno7/tidelock/go/internal/engine"
)

func TestSharedConformance(t *testing.T) {
	cases, err := filepath.Glob("../../../conformance/cases/*")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(cases)
	if len(cases) != 15 {
		t.Fatalf("found %d shared cases, want 15", len(cases))
	}
	for _, dir := range cases {
		t.Run(filepath.Base(dir), func(t *testing.T) {
			input, err := os.Open(filepath.Join(dir, "input.jsonl"))
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			lines := NewLineReader(input)
			configLine, err := lines.Config()
			if err != nil {
				t.Fatal(err)
			}
			config, err := engine.ParseConfig(configLine)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join(dir, "expected.txt"))
			if err != nil {
				t.Fatal(err)
			}
			var baseline []byte
			for _, workers := range []int{1, 4} {
				engine := engine.New(config, engine.Options{KeepDump: true})
				if _, err := Run(context.Background(), engine, lines, workers); err != nil {
					t.Fatal(err)
				}
				got := engine.Dump()
				if !bytes.Equal(got, want) {
					t.Fatalf("workers=%d: output differs from independent expected dump\n--- got ---\n%s\n--- want ---\n%s", workers, got, want)
				}
				if baseline == nil {
					baseline = got
				} else if !bytes.Equal(got, baseline) {
					t.Fatalf("workers=%d changed the canonical output", workers)
				}
				// Run consumes its LineReader, so reopen it for the next worker count.
				if workers == 1 {
					input.Close()
					input, err = os.Open(filepath.Join(dir, "input.jsonl"))
					if err != nil {
						t.Fatal(err)
					}
					lines = NewLineReader(input)
					_, err = lines.Config()
					if err != nil {
						t.Fatal(err)
					}
				}
			}
		})
	}
}

func TestLineReaderIgnoresOversizedBlankLines(t *testing.T) {
	input := append(bytes.Repeat([]byte(" \t\r"), engine.MaxLineBytes), []byte("\n{}\n")...)
	reader := NewLineReader(bytes.NewReader(input))
	got, err := reader.Next()
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "{}" {
		t.Fatalf("Next() = %q, want next non-blank line", got)
	}
	if _, err := reader.Next(); err != io.EOF {
		t.Fatalf("second Next() error = %v, want EOF", err)
	}
}

func TestConfigReaderAppliesJournalRecordLimit(t *testing.T) {
	line := append([]byte(`{"type":"config"}`), bytes.Repeat([]byte{' '}, engine.MaxLineBytes+1)...)
	reader := NewLineReader(bytes.NewReader(append(line, '\n')))
	got, err := reader.Config()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != engine.MaxLineBytes+1 {
		t.Fatalf("configuration read %d bytes, want bounded oversize marker", len(got))
	}
	if _, err := engine.ParseConfig(got); err == nil {
		t.Fatal("oversized configuration unexpectedly parsed")
	}
}
