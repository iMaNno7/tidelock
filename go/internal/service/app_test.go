package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
)

func configLine(balance int) []byte {
	return []byte(fmt.Sprintf(`{"type":"config","queuePolicy":"fifo","cycleEvery":0,"maxAmount":1000000000000,"maxPending":1000000,"currencies":["EUR"],"participants":[{"id":"A","active":true,"accounts":[{"currency":"EUR","balance":%d,"creditLine":0,"urgentReserve":0,"maxPayment":0,"dailyCap":0}]},{"id":"B","active":true,"accounts":[{"currency":"EUR","balance":0,"creditLine":0,"urgentReserve":0,"maxPayment":0,"dailyCap":0}]}]}`, balance))
}

func TestHTTPContractDurabilityAndRecovery(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	app, err := Open(path, configLine(100), nil)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(app)
	client := server.Client()
	defer server.Close()
	defer app.Close()

	assertJSONStatus(t, client, http.MethodGet, server.URL+"/healthz", nil, http.StatusOK)
	payload := []byte(`{"type":"pay","id":"p1","day":1,"currency":"EUR","from":"A","to":"B","amount":20,"priority":"normal"}`)
	response := request(t, client, http.MethodPost, server.URL+"/v1/commands", payload)
	if response.StatusCode != http.StatusOK {
		t.Fatalf("POST status = %d, body %s", response.StatusCode, readBody(t, response))
	}
	var command struct {
		Line   int `json:"line"`
		Events []struct {
			Stream string `json:"stream"`
			Event  string `json:"event"`
		} `json:"events"`
	}
	decodeResponse(t, response, &command)
	if command.Line != 2 || len(command.Events) != 1 || command.Events[0].Stream != "EUR" || command.Events[0].Event != "settle,p1,gross" {
		t.Fatalf("command response = %+v", command)
	}

	var payment struct {
		ID     string `json:"id"`
		Status string `json:"status"`
		Reason string `json:"reason"`
	}
	response = request(t, client, http.MethodGet, server.URL+"/v1/payments/p1", nil)
	decodeResponse(t, response, &payment)
	if response.StatusCode != http.StatusOK || payment.ID != "p1" || payment.Status != "settled" || payment.Reason != "" {
		t.Fatalf("payment response = %d %+v", response.StatusCode, payment)
	}
	var account struct {
		Balance int64 `json:"balance"`
	}
	response = request(t, client, http.MethodGet, server.URL+"/v1/accounts/EUR/A", nil)
	decodeResponse(t, response, &account)
	if response.StatusCode != http.StatusOK || account.Balance != 80 {
		t.Fatalf("account response = %d %+v", response.StatusCode, account)
	}
	var digest struct {
		Digest string `json:"digest"`
		Lines  uint64 `json:"lines"`
	}
	response = request(t, client, http.MethodGet, server.URL+"/v1/digest", nil)
	decodeResponse(t, response, &digest)
	if response.StatusCode != http.StatusOK || digest.Digest == "" || digest.Lines != 1 {
		t.Fatalf("digest response = %d %+v", response.StatusCode, digest)
	}
	beforeRestart := digest.Digest

	for _, body := range [][]byte{nil, []byte("{}\n{}"), []byte("{}\n\n"), bytes.Repeat([]byte{' '}, 65537)} {
		response := request(t, client, http.MethodPost, server.URL+"/v1/commands", body)
		want := http.StatusBadRequest
		if len(body) > 65536 {
			want = http.StatusRequestEntityTooLarge
		}
		response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("invalid body length %d status = %d, want %d", len(body), response.StatusCode, want)
		}
	}
	if app.line != 2 {
		t.Fatalf("invalid requests changed journal line count to %d", app.line)
	}

	server.Close()
	app.Close()
	app, err = Open(path, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	server = httptest.NewServer(app)
	defer server.Close()
	defer app.Close()
	response = request(t, server.Client(), http.MethodGet, server.URL+"/v1/digest", nil)
	decodeResponse(t, response, &digest)
	if response.StatusCode != http.StatusOK || digest.Digest != beforeRestart || digest.Lines != 1 {
		t.Fatalf("recovered digest = %d %+v, want %s", response.StatusCode, digest, beforeRestart)
	}
}

func TestConcurrentCommandsAreSerializedAndDurable(t *testing.T) {
	app, err := Open(filepath.Join(t.TempDir(), "state.journal"), configLine(1000), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	server := httptest.NewServer(app)
	defer server.Close()
	client := server.Client()
	var wg sync.WaitGroup
	statuses := make(chan int, 64)
	for i := range 64 {
		wg.Go(func() {
			body := []byte(fmt.Sprintf(`{"type":"pay","id":"p-%d","day":1,"currency":"EUR","from":"A","to":"B","amount":1,"priority":"normal"}`, i))
			resp, err := client.Post(server.URL+"/v1/commands", "application/json", bytes.NewReader(body))
			if err != nil {
				statuses <- 0
				return
			}
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			statuses <- resp.StatusCode
		})
	}
	wg.Wait()
	close(statuses)
	for status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("concurrent POST status = %d", status)
		}
	}
	balance, ok := app.engine.Balance("EUR", "A")
	if !ok || balance != 936 {
		t.Fatalf("sender balance = %d, %v, want 936", balance, ok)
	}
	balance, ok = app.engine.Balance("EUR", "B")
	if !ok || balance != 64 {
		t.Fatalf("receiver balance = %d, %v, want 64", balance, ok)
	}
	if app.line != 65 || app.engine.Lines() != 64 {
		t.Fatalf("line=%d event lines=%d, want 65 and 64", app.line, app.engine.Lines())
	}
}

func TestExistingJournalConfigurationMustMatchWhenProvided(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.journal")
	app, err := Open(path, configLine(100), nil)
	if err != nil {
		t.Fatal(err)
	}
	app.Close()
	if _, err := Open(path, configLine(101), nil); err == nil {
		t.Fatal("mismatched configuration unexpectedly opened")
	}
}

func TestSchemaFailureIsJournaledAndReturnsEvents(t *testing.T) {
	app, err := Open(filepath.Join(t.TempDir(), "state.journal"), configLine(100), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	server := httptest.NewServer(app)
	defer server.Close()
	response := request(t, server.Client(), http.MethodPost, server.URL+"/v1/commands", []byte(`{"type":"pay","unknown":1}`))
	if response.StatusCode != http.StatusOK {
		t.Fatalf("schema command status = %d, want 200", response.StatusCode)
	}
	var got struct {
		Line   int `json:"line"`
		Events []struct {
			Event string `json:"event"`
		} `json:"events"`
	}
	decodeResponse(t, response, &got)
	if got.Line != 2 || len(got.Events) != 1 || got.Events[0].Event != "2,-,SCHEMA" {
		t.Fatalf("schema response = %+v", got)
	}
}

func assertJSONStatus(t *testing.T, client *http.Client, method, url string, body []byte, want int) {
	t.Helper()
	response := request(t, client, method, url, body)
	response.Body.Close()
	if response.StatusCode != want {
		t.Fatalf("%s %s status = %d, want %d", method, url, response.StatusCode, want)
	}
}

func request(t *testing.T, client *http.Client, method, url string, body []byte) *http.Response {
	t.Helper()
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	response, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func decodeResponse(t *testing.T, r *http.Response, into any) {
	t.Helper()
	defer r.Body.Close()
	if err := json.NewDecoder(r.Body).Decode(into); err != nil {
		t.Fatal(err)
	}
}

func readBody(t *testing.T, r *http.Response) string {
	t.Helper()
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
