package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"hash"
	"strconv"
)

const flushThreshold = 32 << 10

// Event is one output line attributed to its stream.
type Event struct {
	Stream string `json:"stream"`
	Text   string `json:"event"`
}

// stream accumulates one canonical event stream (REQ-50). It has a single
// owner, so it needs no synchronisation.
type stream struct {
	name  string
	hash  hash.Hash
	buf   []byte
	lines uint64
	start int // offset in buf of the line being built

	dump    *bytes.Buffer // nil unless the full output is retained
	capture *[]Event      // nil unless a caller is collecting events
}

func newStream(name string, keepDump bool) *stream {
	s := &stream{name: name, hash: sha256.New(), buf: make([]byte, 0, flushThreshold+256)}
	if keepDump {
		s.dump = new(bytes.Buffer)
	}
	return s
}

// The builder methods compose a line in place to avoid per-event allocations.
func (s *stream) begin(first string) *stream {
	s.start = len(s.buf)
	s.buf = append(s.buf, first...)
	return s
}

func (s *stream) str(v string) *stream {
	s.buf = append(append(s.buf, ','), v...)
	return s
}

func (s *stream) num(v int64) *stream {
	s.buf = strconv.AppendInt(append(s.buf, ','), v, 10)
	return s
}

func (s *stream) end() {
	if s.capture != nil {
		*s.capture = append(*s.capture, Event{Stream: s.name, Text: string(s.buf[s.start:])})
	}
	s.buf = append(s.buf, '\n')
	if s.dump != nil {
		s.dump.Write(s.buf[s.start:])
	}
	s.lines++
	if len(s.buf) >= flushThreshold {
		s.flush()
	}
}

func (s *stream) flush() {
	s.hash.Write(s.buf) // hash.Hash.Write never returns an error
	s.buf = s.buf[:0]
}

// sum returns the stream hash without disturbing later writes.
func (s *stream) sum() string {
	s.flush()
	return hex.EncodeToString(s.hash.Sum(nil))
}
