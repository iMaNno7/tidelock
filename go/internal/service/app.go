// Package service implements the HTTP contract and durable command boundary.
package service

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync"

	"github.com/iMaNno7/tidelock/go/internal/engine"
	"github.com/iMaNno7/tidelock/go/internal/journal"
)

type App struct {
	mu        sync.Mutex
	engine    *engine.Engine
	journal   *journal.Journal
	line      int64
	failed    bool
	onFailure func()
}

// Open loads and replays an existing journal, or durably seeds a new one with
// configLine. Existing journal configuration is authoritative.
func Open(path string, configLine []byte, onFailure func()) (*App, error) {
	if len(configLine) > journal.MaxRecordBytes {
		return nil, fmt.Errorf("configuration exceeds the journal record limit")
	}
	var cfg *engine.Config
	var e *engine.Engine
	var recordedConfig []byte
	j, count, err := journal.Open(path, func(ordinal int64, payload []byte) error {
		if ordinal == 1 {
			var err error
			cfg, err = engine.ParseConfig(payload)
			if err != nil {
				return fmt.Errorf("invalid journal configuration: %w", err)
			}
			recordedConfig = bytes.Clone(payload)
			e = engine.New(cfg, engine.Options{})
			return nil
		}
		if e == nil {
			return errors.New("journal does not start with a configuration")
		}
		if bytes.Contains(payload, []byte{'\n'}) || len(bytes.Trim(payload, " \t\r")) == 0 {
			return fmt.Errorf("record %d is not a non-blank command line", ordinal)
		}
		e.Process(ordinal, payload)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if count > 0 {
		if configLine != nil && !bytes.Equal(configLine, recordedConfig) {
			j.Close()
			return nil, errors.New("provided configuration differs from the journal")
		}
		return &App{engine: e, journal: j, line: count, onFailure: onFailure}, nil
	}
	if configLine == nil {
		j.Close()
		return nil, errors.New("a configuration is required for a new journal")
	}
	if bytes.Contains(configLine, []byte{'\n'}) || len(bytes.Trim(configLine, " \t\r")) == 0 {
		j.Close()
		return nil, errors.New("configuration must be one non-blank JSON line")
	}
	cfg, err = engine.ParseConfig(configLine)
	if err != nil {
		j.Close()
		return nil, err
	}
	if err := j.Append(configLine); err != nil {
		j.Close()
		return nil, err
	}
	return &App{engine: engine.New(cfg, engine.Options{}), journal: j, line: 1, onFailure: onFailure}, nil
}

func (a *App) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.journal.Close()
}

func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		a.getHealth(w)
	case r.Method == http.MethodPost && r.URL.Path == "/v1/commands":
		a.post(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/v1/digest":
		a.getDigest(w)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/payments/"):
		a.getPayment(w, strings.TrimPrefix(r.URL.Path, "/v1/payments/"))
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/accounts/"):
		parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/v1/accounts/"), "/")
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			http.NotFound(w, r)
			return
		}
		a.getAccount(w, parts[0], parts[1])
	default:
		http.NotFound(w, r)
	}
}

func (a *App) post(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, journal.MaxRecordBytes+1))
	if err != nil {
		writeError(w, http.StatusBadRequest, "could not read request body")
		return
	}
	if len(body) > journal.MaxRecordBytes {
		writeError(w, http.StatusRequestEntityTooLarge, "request body exceeds 65536 bytes")
		return
	}
	if len(body) > 0 && body[len(body)-1] == '\n' {
		body = body[:len(body)-1]
	}
	if bytes.Contains(body, []byte{'\n'}) || len(bytes.Trim(body, " \t\r")) == 0 {
		writeError(w, http.StatusBadRequest, "body must contain one non-blank command line")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		writeError(w, http.StatusServiceUnavailable, "service is stopping after a journal failure")
		return
	}
	if a.line == math.MaxInt64 {
		writeError(w, http.StatusServiceUnavailable, "command sequence is exhausted")
		return
	}
	if err := a.journal.Append(body); err != nil {
		a.failed = true
		writeError(w, http.StatusServiceUnavailable, "journal failure; service is stopping")
		if a.onFailure != nil {
			go a.onFailure()
		}
		return
	}
	a.line++
	events := a.engine.ProcessCapture(a.line, body)
	writeJSON(w, http.StatusOK, struct {
		Line   int64          `json:"line"`
		Events []engine.Event `json:"events"`
	}{a.line, events})
}

func (a *App) getPayment(w http.ResponseWriter, id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		writeError(w, http.StatusServiceUnavailable, "service is stopping after a journal failure")
		return
	}
	status, reason, ok := a.engine.PaymentStatus(id)
	if !ok {
		writeError(w, http.StatusNotFound, "payment not found")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		ID     string      `json:"id"`
		Status string      `json:"status"`
		Reason engine.Code `json:"reason"`
	}{id, status, reason})
}

func (a *App) getAccount(w http.ResponseWriter, currency, participant string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		writeError(w, http.StatusServiceUnavailable, "service is stopping after a journal failure")
		return
	}
	balance, ok := a.engine.Balance(currency, participant)
	if !ok {
		writeError(w, http.StatusNotFound, "account not found")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Balance int64 `json:"balance"`
	}{balance})
}

func (a *App) getDigest(w http.ResponseWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		writeError(w, http.StatusServiceUnavailable, "service is stopping after a journal failure")
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Digest string `json:"digest"`
		Lines  uint64 `json:"lines"`
	}{a.engine.Digest(), a.engine.Lines()})
}

func (a *App) getHealth(w http.ResponseWriter) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failed {
		writeError(w, http.StatusServiceUnavailable, "service is stopping after a journal failure")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}
