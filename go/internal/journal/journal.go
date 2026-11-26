// Package journal stores the input commands needed to reproduce engine state.
package journal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
)

const MaxRecordBytes = 65536
const fileHeaderBytes = 8
const recordHeaderBytes = 12

var fileHeader = []byte("TIDEJNL1")

var (
	castagnoli = crc32.MakeTable(crc32.Castagnoli)
	ErrCorrupt = errors.New("journal: corruption")
	ErrFailed  = errors.New("journal: fail-stop after a write or sync failure")
	ErrLocked  = errors.New("journal: another process already owns this file")
)

type file interface {
	io.ReaderAt
	io.Writer
	io.Seeker
	Stat() (os.FileInfo, error)
	Sync() error
	Truncate(int64) error
	Close() error
}

// Journal is append-only during normal service operation. Calls must be
// serialized with command processing by the owner.
type Journal struct {
	f      file
	failed bool
}

// Open validates the entire journal before applying an allowed tail repair.
// replay is called only after validation succeeds and truncation is durable.
func Open(path string, replay func(ordinal int64, payload []byte) error) (*Journal, int64, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, 0, err
	}
	if err := lockFile(f); err != nil {
		f.Close()
		return nil, 0, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return nil, 0, err
	}
	if err := prepareFile(f); err != nil {
		f.Close()
		return nil, 0, err
	}
	j := &Journal{f: f}
	count, validEnd, truncate, err := scan(f)
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	if truncate {
		if err := f.Truncate(validEnd); err != nil {
			f.Close()
			return nil, 0, fmt.Errorf("journal: truncate recovered tail: %w", err)
		}
		if err := f.Sync(); err != nil {
			f.Close()
			return nil, 0, fmt.Errorf("journal: sync recovered tail: %w", err)
		}
	}
	if replay != nil {
		if err := replayRecords(f, validEnd, count, replay); err != nil {
			f.Close()
			return nil, 0, err
		}
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, 0, err
	}
	return j, count, nil
}

// Append makes one command durable before returning. A failure permanently
// disables further writes on this handle so callers can fail-stop.
func (j *Journal) Append(payload []byte) error {
	if j.failed {
		return ErrFailed
	}
	if len(payload) < 1 || len(payload) > MaxRecordBytes {
		return fmt.Errorf("journal: record length %d outside [1,%d]", len(payload), MaxRecordBytes)
	}
	frame := make([]byte, recordHeaderBytes+len(payload))
	binary.LittleEndian.PutUint32(frame[:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(frame[4:8], crc32.Checksum(payload, castagnoli))
	binary.LittleEndian.PutUint32(frame[8:12], crc32.Checksum(frame[:8], castagnoli))
	copy(frame[recordHeaderBytes:], payload)
	if err := writeFull(j.f, frame); err != nil {
		j.failed = true
		return fmt.Errorf("journal: append: %w", err)
	}
	if err := j.f.Sync(); err != nil {
		j.failed = true
		return fmt.Errorf("journal: sync: %w", err)
	}
	return nil
}

func (j *Journal) Close() error { return j.f.Close() }

func prepareFile(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Size() == 0 {
		if err := writeFull(f, fileHeader); err != nil {
			return fmt.Errorf("journal: write file header: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("journal: sync file header: %w", err)
		}
		return nil
	}
	if info.Size() < fileHeaderBytes {
		partial := make([]byte, info.Size())
		if _, err := f.ReadAt(partial, 0); err != nil && !errors.Is(err, io.EOF) {
			return fmt.Errorf("journal: read file header: %w", err)
		}
		if !bytes.Equal(partial, fileHeader[:len(partial)]) {
			return fmt.Errorf("%w: invalid file header", ErrCorrupt)
		}
		if err := f.Truncate(0); err != nil {
			return fmt.Errorf("journal: truncate partial file header: %w", err)
		}
		if err := writeFull(f, fileHeader); err != nil {
			return fmt.Errorf("journal: rewrite file header: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("journal: sync file header: %w", err)
		}
		return nil
	}
	var header [fileHeaderBytes]byte
	if _, err := f.ReadAt(header[:], 0); err != nil {
		return fmt.Errorf("journal: read file header: %w", err)
	}
	if !bytes.Equal(header[:], fileHeader) {
		return fmt.Errorf("%w: invalid file header", ErrCorrupt)
	}
	return nil
}

func writeFull(w io.Writer, b []byte) error {
	for len(b) > 0 {
		n, err := w.Write(b)
		if err != nil {
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		b = b[n:]
	}
	return nil
}

func scan(f file) (count, validEnd int64, truncate bool, err error) {
	info, err := f.Stat()
	if err != nil {
		return 0, 0, false, err
	}
	end := info.Size()
	if end < fileHeaderBytes {
		return 0, 0, false, errors.New("journal: file header disappeared during scan")
	}
	for offset := int64(fileHeaderBytes); offset < end; {
		remaining := end - offset
		if remaining < recordHeaderBytes {
			return count, offset, true, nil
		}
		var header [recordHeaderBytes]byte
		if _, err := f.ReadAt(header[:], offset); err != nil {
			return 0, 0, false, fmt.Errorf("journal: read header: %w", err)
		}
		n := binary.LittleEndian.Uint32(header[:4])
		wantCRC := binary.LittleEndian.Uint32(header[4:8])
		wantHeaderCRC := binary.LittleEndian.Uint32(header[8:])
		if n == 0 && allZero(f, offset, end) {
			return count, offset, true, nil
		}
		if got := crc32.Checksum(header[:8], castagnoli); got != wantHeaderCRC {
			return 0, 0, false, fmt.Errorf("%w at byte %d: header checksum mismatch", ErrCorrupt, offset)
		}
		if n == 0 || n > MaxRecordBytes {
			return 0, 0, false, fmt.Errorf("%w at byte %d: invalid payload length %d", ErrCorrupt, offset, n)
		}
		frameBytes := int64(recordHeaderBytes) + int64(n)
		if remaining < frameBytes {
			return count, offset, true, nil
		}
		payload := make([]byte, int(n))
		if _, err := f.ReadAt(payload, offset+recordHeaderBytes); err != nil {
			return 0, 0, false, fmt.Errorf("journal: read payload: %w", err)
		}
		if got := crc32.Checksum(payload, castagnoli); got != wantCRC {
			if offset+frameBytes == end {
				return count, offset, true, nil
			}
			return 0, 0, false, fmt.Errorf("%w at byte %d: checksum mismatch", ErrCorrupt, offset)
		}
		offset += frameBytes
		count++
	}
	return count, end, false, nil
}

func allZero(f io.ReaderAt, start, end int64) bool {
	var chunk [4096]byte
	for offset := start; offset < end; {
		n := int(min(int64(len(chunk)), end-offset))
		read, err := f.ReadAt(chunk[:n], offset)
		if err != nil && !errors.Is(err, io.EOF) || read != n {
			return false
		}
		for _, b := range chunk[:n] {
			if b != 0 {
				return false
			}
		}
		offset += int64(n)
	}
	return true
}

func replayRecords(f io.ReaderAt, end, count int64, replay func(int64, []byte) error) error {
	offset := int64(fileHeaderBytes)
	for ordinal := int64(1); ordinal <= count; ordinal++ {
		var header [recordHeaderBytes]byte
		if _, err := f.ReadAt(header[:], offset); err != nil {
			return fmt.Errorf("journal: reread header: %w", err)
		}
		n := int64(binary.LittleEndian.Uint32(header[:4]))
		payload := make([]byte, int(n))
		if _, err := f.ReadAt(payload, offset+recordHeaderBytes); err != nil {
			return fmt.Errorf("journal: reread payload: %w", err)
		}
		if err := replay(ordinal, payload); err != nil {
			return fmt.Errorf("journal: replay record %d: %w", ordinal, err)
		}
		offset += int64(recordHeaderBytes) + n
	}
	if offset != end {
		return errors.New("journal: validated record boundary changed during replay")
	}
	return nil
}
