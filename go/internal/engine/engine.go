package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
)

// Options configures observation. Nothing here influences results.
type Options struct {
	// KeepDump retains the full canonical output in memory.
	KeepDump bool
	// Clock, if set, returns monotonic nanoseconds used to time offsetting cycles.
	Clock func() int64
}

// Engine bundles the sequencer and partitions. Process runs them synchronously;
// a pipeline may instead drive Sequencer and each Partition from their own
// goroutines, provided each keeps a single owner.
type Engine struct {
	Config     *Config
	Sequencer  *Sequencer
	Partitions []*Partition

	parser *Parser
	seqOut *stream
	mu     sync.Mutex
}

// New returns an engine for cfg.
func New(cfg *Config, opts Options) *Engine {
	e := &Engine{Config: cfg, parser: NewParser(cfg), seqOut: newStream("sequencer", opts.KeepDump)}
	e.Sequencer = newSequencer(cfg, e.seqOut)
	for i := range cfg.Currencies {
		out := newStream(cfg.Currencies[i].Code, opts.KeepDump)
		e.Partitions = append(e.Partitions, newPartition(cfg, i, out, opts.Clock))
	}
	return e
}

// Process runs one command line through every stage. It is not safe for
// concurrent use.
func (e *Engine) Process(line int64, data []byte) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.process(line, data)
}

func (e *Engine) process(line int64, data []byte) {
	c := e.parser.Parse(data)
	route := e.Sequencer.Admit(line, &c)
	switch route.Currency {
	case NoRoute:
	case AllCurrencies:
		for _, p := range e.Partitions {
			p.Apply(&route.Op)
		}
	default:
		e.Partitions[route.Currency].Apply(&route.Op)
	}
}

// ProcessCapture is Process, also returning the events the command caused.
func (e *Engine) ProcessCapture(line int64, data []byte) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	events := []Event{}
	e.setCapture(&events)
	defer e.setCapture(nil)
	e.process(line, data)
	return events
}

func (e *Engine) setCapture(target *[]Event) {
	e.seqOut.capture = target
	for _, p := range e.Partitions {
		p.out.capture = target
	}
}

// balances renders the final balances stream.
func (e *Engine) balances() []byte {
	s := newStream("balances", false)
	var b bytes.Buffer
	for _, p := range e.Partitions {
		for i := range p.accounts {
			s.begin(p.code).str(p.accounts[i].cfg.Participant).num(p.accounts[i].balance)
			b.Write(s.buf)
			b.WriteByte('\n')
			s.buf = s.buf[:0]
		}
	}
	return b.Bytes()
}

// Digest returns the canonical digest (REQ-50). All partition work must have
// completed. It may be called repeatedly while processing continues.
func (e *Engine) Digest() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	var summary strings.Builder
	add := func(name, sum string) { summary.WriteString("# " + name + "\n" + sum + "\n") }
	add("sequencer", e.seqOut.sum())
	for _, p := range e.Partitions {
		add(p.code, p.out.sum())
	}
	balances := sha256.Sum256(e.balances())
	add("balances", hex.EncodeToString(balances[:]))
	final := sha256.Sum256([]byte(summary.String()))
	return hex.EncodeToString(final[:])
}

// Dump returns the full canonical output. It requires Options.KeepDump.
func (e *Engine) Dump() []byte {
	e.mu.Lock()
	defer e.mu.Unlock()
	var b bytes.Buffer
	add := func(name string, body []byte) {
		b.WriteString("# " + name + "\n")
		b.Write(body)
	}
	add("sequencer", e.seqOut.dump.Bytes())
	for _, p := range e.Partitions {
		add(p.code, p.out.dump.Bytes())
	}
	add("balances", e.balances())
	return b.Bytes()
}

// Lines returns the number of events emitted so far.
func (e *Engine) Lines() uint64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := e.seqOut.lines
	for _, p := range e.Partitions {
		n += p.out.lines
	}
	return n
}

// Stats sums the partition counters.
func (e *Engine) Stats() Stats {
	e.mu.Lock()
	defer e.mu.Unlock()
	var t Stats
	for _, p := range e.Partitions {
		s := p.stats
		t.Gross += s.Gross
		t.Netted += s.Netted
		t.GrossValue, t.ValueOverflow = addStatValue(t.GrossValue, s.GrossValue, t.ValueOverflow || s.ValueOverflow)
		t.NettedValue, t.ValueOverflow = addStatValue(t.NettedValue, s.NettedValue, t.ValueOverflow || s.ValueOverflow)
		t.Cycles += s.Cycles
		t.Productive += s.Productive
		t.Removed += s.Removed
		t.CycleNanos += s.CycleNanos
		t.PeakPending += s.PeakPending
	}
	return t
}

// Balance returns one account balance.
func (e *Engine) Balance(currency, participantID string) (int64, bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ci, ok := e.Config.currencyIndex[currency]
	if !ok {
		return 0, false
	}
	entry, ok := e.Config.participants[participantID]
	if !ok || entry.accounts[ci] < 0 {
		return 0, false
	}
	return e.Partitions[ci].accounts[entry.accounts[ci]].balance, true
}

// PaymentStatus reports the state of an identifier that passed stage 2.
func (e *Engine) PaymentStatus(id string) (status string, reason Code, ok bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	r, ok := e.Sequencer.seen[id]
	if !ok {
		return "", codeNone, false
	}
	if r.code != codeNone {
		return Rejected.String(), r.code, true
	}
	x := e.Partitions[r.currency].routed[id]
	return x.status.String(), x.reason, true
}
