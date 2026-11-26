package journal

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCRC32CCheckValue(t *testing.T) {
	if got := crc32.Checksum([]byte("123456789"), castagnoli); got != 0xE3069283 {
		t.Fatalf("CRC-32C = %08X, want E3069283", got)
	}
}

func TestAppendAndReplay(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	j, count, err := Open(path, nil)
	if err != nil || count != 0 {
		t.Fatalf("Open new journal = %v, %d", err, count)
	}
	for _, payload := range [][]byte{[]byte(`{"type":"config"}`), []byte(`{"type":"eod","day":1}`)} {
		if err := j.Append(payload); err != nil {
			t.Fatal(err)
		}
	}
	if err := j.Close(); err != nil {
		t.Fatal(err)
	}
	var got [][]byte
	j, count, err = Open(path, func(_ int64, b []byte) error {
		got = append(got, bytes.Clone(b))
		return nil
	})
	if j != nil {
		defer j.Close()
	}
	if err != nil || count != 2 {
		t.Fatalf("Open existing journal = %v, %d", err, count)
	}
	if !bytes.Equal(got[0], []byte(`{"type":"config"}`)) || !bytes.Equal(got[1], []byte(`{"type":"eod","day":1}`)) {
		t.Fatalf("replayed payloads = %q", got)
	}
}

func TestRecoveryTruncatesAllowedTails(t *testing.T) {
	good := frame([]byte("config"))
	tests := map[string][]byte{
		"partial header":       {1, 2, 3},
		"partial payload":      frame([]byte("abc"))[:recordHeaderBytes+1],
		"final bad checksum":   badPayloadFrame([]byte("x")),
		"zero tail":            make([]byte, recordHeaderBytes),
		"nonzero short header": {7, 0, 0},
	}
	for name, tail := range tests {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.journal")
			before := append(journalFile(good), tail...)
			if err := os.WriteFile(path, before, 0o600); err != nil {
				t.Fatal(err)
			}
			j, count, err := Open(path, nil)
			if err != nil || count != 1 {
				t.Fatalf("Open = %v, %d", err, count)
			}
			j.Close()
			after, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(after, journalFile(good)) {
				t.Fatalf("recovered bytes = %v, want valid prefix", after)
			}
		})
	}
}

func TestMiddleCorruptionDoesNotModifyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	data := journalFile(frame([]byte("first")), frame([]byte("second")))
	data[fileHeaderBytes+4] ^= 0xff
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open error = %v, want corruption", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, data) {
		t.Fatal("corrupt journal changed during failed recovery")
	}
}

func TestBadChecksumWithFollowingDataIsCorruption(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	bad := badPayloadFrame([]byte("bad"))
	data := journalFile(frame([]byte("first")), bad)
	data = append(data, 0)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open error = %v, want corruption", err)
	}
	after, _ := os.ReadFile(path)
	if !bytes.Equal(after, data) {
		t.Fatal("corrupt journal changed during failed recovery")
	}
}

func TestLengthHeaderCorruptionDoesNotTruncateFollowingCommands(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	data := journalFile(frame([]byte("config")), frame([]byte("command one")), frame([]byte("command two")))
	firstCommand := fileHeaderBytes + len(frame([]byte("config")))
	binary.LittleEndian.PutUint32(data[firstCommand:firstCommand+4], MaxRecordBytes-1)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Open(path, nil); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Open error = %v, want corruption", err)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, data) {
		t.Fatal("corrupt length header caused acknowledged records to be truncated")
	}
}

func TestSecondOpenRejectsAnAlreadyOwnedJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	first, _, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if _, _, err := Open(path, nil); !errors.Is(err, ErrLocked) {
		t.Fatalf("second Open error = %v, want ErrLocked", err)
	}
}

func TestAppendFailureIsFailStop(t *testing.T) {
	for _, failSync := range []bool{false, true} {
		t.Run(map[bool]string{false: "write", true: "sync"}[failSync], func(t *testing.T) {
			f, err := os.CreateTemp(t.TempDir(), "journal")
			if err != nil {
				t.Fatal(err)
			}
			wrapped := &faultFile{File: f, failWrite: !failSync, failSync: failSync}
			j := &Journal{f: wrapped}
			if err := j.Append([]byte("command")); err == nil {
				t.Fatal("first append unexpectedly succeeded")
			}
			if err := j.Append([]byte("retry")); !errors.Is(err, ErrFailed) {
				t.Fatalf("second append = %v, want fail-stop", err)
			}
			j.Close()
		})
	}
}

func TestRecordBounds(t *testing.T) {
	j := &Journal{f: &faultFile{File: mustTemp(t)}}
	for _, payload := range [][]byte{nil, make([]byte, MaxRecordBytes+1)} {
		if err := j.Append(payload); err == nil {
			t.Fatalf("Append length %d unexpectedly succeeded", len(payload))
		}
	}
	j.Close()
}

func frame(payload []byte) []byte {
	b := make([]byte, recordHeaderBytes+len(payload))
	binary.LittleEndian.PutUint32(b[:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(b[4:8], crc32.Checksum(payload, castagnoli))
	binary.LittleEndian.PutUint32(b[8:12], crc32.Checksum(b[:8], castagnoli))
	copy(b[recordHeaderBytes:], payload)
	return b
}

func badPayloadFrame(payload []byte) []byte {
	b := frame(payload)
	b[len(b)-1] ^= 1
	return b
}

func journalFile(records ...[]byte) []byte {
	data := bytes.Clone(fileHeader)
	for _, record := range records {
		data = append(data, record...)
	}
	return data
}

type faultFile struct {
	*os.File
	failWrite bool
	failSync  bool
}

func (f *faultFile) Write(p []byte) (int, error) {
	if f.failWrite {
		return 0, io.ErrClosedPipe
	}
	return f.File.Write(p)
}

func (f *faultFile) Sync() error {
	if f.failSync {
		return io.ErrClosedPipe
	}
	return f.File.Sync()
}

func mustTemp(t *testing.T) *os.File {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "journal")
	if err != nil {
		t.Fatal(err)
	}
	return f
}
