package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync/atomic"
	"time"

	"github.com/iMaNno7/tidelock/go/internal/engine"
	"github.com/iMaNno7/tidelock/go/internal/pipeline"
	"github.com/iMaNno7/tidelock/go/internal/service"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "tidelock:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return errors.New("usage: tidelock <run|serve> [flags]")
	}
	switch args[0] {
	case "run":
		return runBatch(args[1:])
	case "bench":
		return runBenchmark(args[1:])
	case "serve":
		return runServer(args[1:])
	default:
		return fmt.Errorf("unknown command %q; expected run, bench, or serve", args[0])
	}
}

type benchmarkSample struct {
	ElapsedNS int64  `json:"elapsed_ns"`
	CPUNS     int64  `json:"cpu_ns"`
	Commands  int64  `json:"commands"`
	Events    uint64 `json:"events"`
	Digest    string `json:"digest"`
	Allocated uint64 `json:"allocated_bytes"`
	HeapLive  uint64 `json:"heap_live_bytes"`
	Gross     uint64 `json:"gross"`
	Netted    uint64 `json:"netted"`
	Cycles    uint64 `json:"cycles"`
	CycleNS   int64  `json:"cycle_ns"`
}

func runBenchmark(args []string) error {
	flags := flag.NewFlagSet("bench", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	inputPath := flags.String("in", "", "input JSONL workload file")
	workers := flags.Int("workers", 1, "parallel parser workers")
	iterations := flags.Int("iterations", 10, "measured repetitions after warmup")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *inputPath == "" || flags.NArg() != 0 || *workers < 1 || *iterations < 1 {
		return errors.New("usage: tidelock bench -in file [-workers n] [-iterations n]")
	}
	data, err := os.ReadFile(*inputPath)
	if err != nil {
		return err
	}
	run := func() (benchmarkSample, error) {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		origin := time.Now()
		cpuBefore := cpuTimeNS()
		started := time.Now()
		input := pipeline.NewLineReader(bytes.NewReader(data))
		configLine, err := input.Config()
		if err != nil {
			return benchmarkSample{}, err
		}
		cfg, err := engine.ParseConfig(configLine)
		if err != nil {
			return benchmarkSample{}, err
		}
		e := engine.New(cfg, engine.Options{Clock: func() int64 { return time.Since(origin).Nanoseconds() }})
		commands, err := pipeline.Run(context.Background(), e, input, *workers)
		if err != nil {
			return benchmarkSample{}, err
		}
		elapsed := time.Since(started).Nanoseconds()
		cpuNS := cpuTimeNS() - cpuBefore
		runtime.ReadMemStats(&after)
		stats := e.Stats()
		return benchmarkSample{
			ElapsedNS: elapsed, CPUNS: cpuNS, Commands: commands, Events: e.Lines(), Digest: e.Digest(),
			Allocated: after.TotalAlloc - before.TotalAlloc, HeapLive: after.HeapAlloc,
			Gross: stats.Gross, Netted: stats.Netted, Cycles: stats.Cycles, CycleNS: stats.CycleNanos,
		}, nil
	}
	if _, err := run(); err != nil {
		return err
	}
	debug.FreeOSMemory()
	samples := make([]benchmarkSample, 0, *iterations)
	for i := 0; i < *iterations; i++ {
		sample, err := run()
		if err != nil {
			return err
		}
		samples = append(samples, sample)
	}
	return json.NewEncoder(os.Stdout).Encode(struct {
		Implementation string            `json:"implementation"`
		GoVersion      string            `json:"runtime_version"`
		Workers        int               `json:"workers"`
		WarmupRuns     int               `json:"warmup_runs"`
		Samples        []benchmarkSample `json:"samples"`
	}{"go", runtime.Version(), *workers, 1, samples})
}

func runBatch(args []string) error {
	flags := flag.NewFlagSet("run", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	inputPath := flags.String("in", "-", "input JSONL file, or - for stdin")
	workers := flags.Int("workers", runtime.GOMAXPROCS(0), "parallel parser workers")
	digest := flags.Bool("digest", false, "write only the canonical digest")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *workers < 1 {
		return errors.New("usage: tidelock run [-in file] [-workers n]")
	}
	var input io.ReadCloser = os.Stdin
	if *inputPath != "-" {
		f, err := os.Open(*inputPath)
		if err != nil {
			return err
		}
		input = f
		defer input.Close()
	}
	lines := pipeline.NewLineReader(input)
	configLine, err := lines.Config()
	if err != nil {
		return fmt.Errorf("read configuration: %w", err)
	}
	cfg, err := engine.ParseConfig(configLine)
	if err != nil {
		return err
	}
	e := engine.New(cfg, engine.Options{KeepDump: !*digest})
	if _, err := pipeline.Run(context.Background(), e, lines, *workers); err != nil {
		return err
	}
	if *digest {
		_, err = fmt.Fprintln(os.Stdout, e.Digest())
		return err
	}
	_, err = os.Stdout.Write(e.Dump())
	return err
}

func runServer(args []string) error {
	flags := flag.NewFlagSet("serve", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	configPath := flags.String("config", "", "initial configuration JSONL file (required for a new journal)")
	journalPath := flags.String("journal", "", "durable command journal path")
	addr := flags.String("addr", "127.0.0.1:8080", "HTTP listen address")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *journalPath == "" {
		return errors.New("usage: tidelock serve -journal path [-config file] [-addr host:port]")
	}
	var configLine []byte
	if *configPath != "" {
		b, err := os.ReadFile(*configPath)
		if err != nil {
			return err
		}
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		if strings.ContainsRune(string(b), '\n') {
			return errors.New("configuration file must contain one JSON line")
		}
		configLine = b
	}
	var server *http.Server
	var journalFailed atomic.Bool
	app, err := service.Open(*journalPath, configLine, func() {
		journalFailed.Store(true)
		if server != nil {
			_ = server.Close()
		}
	})
	if err != nil {
		return err
	}
	defer app.Close()
	server = &http.Server{
		Addr:              *addr,
		Handler:           app,
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	if journalFailed.Load() {
		return errors.New("stopped after a journal failure")
	}
	return nil
}
