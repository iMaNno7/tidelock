// Package pipeline runs a command file through the engine in parallel.
//
// Parsing is stateless and fans out to workers; their results are consumed in
// input order by the single sequencer; each currency partition then settles on
// its own goroutine. Order is preserved wherever it is observable, so the digest
// does not depend on the degree of parallelism (REQ-51).
package pipeline

import (
	"bufio"
	"context"
	"errors"
	"io"
	"sync"

	"github.com/iMaNno7/tidelock/go/internal/engine"
)

const (
	chunkLines = 512
	opBatch    = 256
)

type chunk struct {
	first    int64
	lines    [][]byte
	commands []engine.Command
	done     chan struct{}
}

// LineReader yields the non-blank lines of a command file (SPEC 2).
type LineReader struct{ r *bufio.Reader }

// NewLineReader wraps r.
func NewLineReader(r io.Reader) *LineReader {
	return &LineReader{r: bufio.NewReaderSize(r, 1<<20)}
}

// Config returns the first non-blank physical line. Configuration and command
// records share the 65,536-byte limit so every accepted run is journalable.
func (l *LineReader) Config() ([]byte, error) { return l.Next() }

// Next returns the next non-blank line without its newline, or io.EOF. A line
// longer than the command limit is truncated just past the limit, which stage 1
// rejects, so that hostile input cannot exhaust memory.
func (l *LineReader) Next() ([]byte, error) {
	for {
		var line []byte
		nonBlank := false
		for {
			part, err := l.r.ReadSlice('\n')
			complete := err == nil
			if complete {
				part = part[:len(part)-1]
			}
			for _, b := range part {
				if b != ' ' && b != '\t' && b != '\r' {
					nonBlank = true
					break
				}
			}
			if room := engine.MaxLineBytes + 1 - len(line); room > 0 {
				line = append(line, part[:min(room, len(part))]...)
			}
			if errors.Is(err, bufio.ErrBufferFull) {
				continue
			}
			if err != nil && !(errors.Is(err, io.EOF) && len(line) > 0) {
				return nil, err
			}
			break
		}
		if nonBlank {
			return line, nil
		}
	}
}

// Run feeds every command from lines into e using the given number of parser
// goroutines. The configuration line must already have been consumed. It returns
// the number of commands processed. e must not be used until Run returns.
func Run(ctx context.Context, e *engine.Engine, lines *LineReader, workers int) (int64, error) {
	workers = max(workers, 1)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	jobs := make(chan *chunk, workers)
	ordered := make(chan *chunk, 2*workers)
	var wg sync.WaitGroup

	var readErr error
	wg.Go(func() {
		defer close(jobs)
		defer close(ordered)
		next := int64(2) // line 1 is the configuration
		for ctx.Err() == nil {
			c := &chunk{first: next, lines: make([][]byte, 0, chunkLines), done: make(chan struct{})}
			for len(c.lines) < chunkLines {
				line, err := lines.Next()
				if err != nil {
					if !errors.Is(err, io.EOF) {
						readErr = err
					}
					break
				}
				c.lines = append(c.lines, line)
			}
			if len(c.lines) == 0 {
				return
			}
			next += int64(len(c.lines))
			// ordered is filled first, so its capacity bounds the work in flight.
			select {
			case ordered <- c:
			case <-ctx.Done():
				return
			}
			jobs <- c // workers drain jobs until it is closed
		}
	})

	for range workers {
		wg.Go(func() {
			parser := engine.NewParser(e.Config)
			for c := range jobs {
				c.commands = make([]engine.Command, len(c.lines))
				for i, line := range c.lines {
					c.commands[i] = parser.Parse(line)
				}
				close(c.done)
			}
		})
	}

	inboxes := make([]chan []engine.Op, len(e.Partitions))
	batches := make([][]engine.Op, len(e.Partitions))
	var settlers sync.WaitGroup
	for i, p := range e.Partitions {
		inboxes[i] = make(chan []engine.Op, 4)
		settlers.Go(func() {
			for batch := range inboxes[i] {
				for j := range batch {
					p.Apply(&batch[j])
				}
			}
		})
	}
	dispatch := func(i int, op engine.Op) {
		batches[i] = append(batches[i], op)
		if len(batches[i]) == opBatch {
			inboxes[i] <- batches[i]
			batches[i] = make([]engine.Op, 0, opBatch)
		}
	}

	var processed int64
	for c := range ordered {
		<-c.done
		for i := range c.commands {
			route := e.Sequencer.Admit(c.first+int64(i), &c.commands[i])
			switch route.Currency {
			case engine.NoRoute:
			case engine.AllCurrencies:
				for p := range inboxes {
					dispatch(p, route.Op)
				}
			default:
				dispatch(route.Currency, route.Op)
			}
		}
		processed += int64(len(c.commands))
	}
	for i, batch := range batches {
		if len(batch) > 0 {
			inboxes[i] <- batch
		}
		close(inboxes[i])
	}
	settlers.Wait()
	wg.Wait()
	return processed, errors.Join(readErr, context.Cause(ctx))
}
