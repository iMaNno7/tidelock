package engine

import (
	"fmt"
	"math"
	"math/rand/v2"
	"strings"
	"sync"
	"testing"
)

func testConfig(t *testing.T, policy string, cycleEvery int) *Config {
	t.Helper()
	line := fmt.Sprintf(`{"type":"config","queuePolicy":%q,"cycleEvery":%d,"maxAmount":1000000000000,"maxPending":1000000,"currencies":["EUR"],"participants":[{"id":"A","active":true,"accounts":[{"currency":"EUR","balance":100,"creditLine":50,"urgentReserve":5,"maxPayment":0,"dailyCap":0}]},{"id":"B","active":true,"accounts":[{"currency":"EUR","balance":100,"creditLine":50,"urgentReserve":5,"maxPayment":0,"dailyCap":0}]},{"id":"C","active":true,"accounts":[{"currency":"EUR","balance":100,"creditLine":50,"urgentReserve":5,"maxPayment":0,"dailyCap":0}]},{"id":"D","active":true,"accounts":[{"currency":"EUR","balance":100,"creditLine":50,"urgentReserve":5,"maxPayment":0,"dailyCap":0}]},{"id":"E","active":true,"accounts":[{"currency":"EUR","balance":100,"creditLine":50,"urgentReserve":5,"maxPayment":0,"dailyCap":0}]}]}`, policy, cycleEvery)
	cfg, err := ParseConfig([]byte(line))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestDayDoesNotWrapAtInt64Boundary(t *testing.T) {
	e := New(testConfig(t, "fifo", 0), Options{KeepDump: true})
	e.Sequencer.day = math.MaxInt64
	e.Process(2, []byte(`{"type":"eod","day":9223372036854775807}`))
	e.Process(3, []byte(`{"type":"pay","id":"late","day":9223372036854775807,"currency":"EUR","from":"A","to":"B","amount":1,"priority":"normal"}`))
	if got := string(e.Dump()); !contains(got, "eod,9223372036854775807\n") {
		t.Fatalf("maximum day EOD was not applied:\n%s", got)
	}
	if status, reason, ok := e.PaymentStatus("late"); !ok || status != "rejected" || reason != CodeCutoffPassed {
		t.Fatalf("payment after maximum day = %q, %q, %v", status, reason, ok)
	}
}

func TestStatValueSaturatesAndReportsOverflow(t *testing.T) {
	got, overflow := addStatValue(math.MaxInt64-1, 2, false)
	if got != math.MaxInt64 || !overflow {
		t.Fatalf("addStatValue() = %d, %v", got, overflow)
	}
}

func TestAccountQueuePolicyInheritanceAndValidation(t *testing.T) {
	config := func(field string) []byte {
		return []byte(fmt.Sprintf(`{"type":"config","queuePolicy":"bypass","cycleEvery":0,"maxAmount":1,"maxPending":1,"currencies":["EUR"],"participants":[{"id":"A","active":true,"accounts":[{"currency":"EUR",%s"balance":0,"creditLine":0,"urgentReserve":0,"maxPayment":0,"dailyCap":0}]}]}`, field))
	}
	for _, test := range []struct {
		name, field string
		want        QueuePolicy
	}{
		{name: "inherits global", want: Bypass},
		{name: "overrides global", field: `"queuePolicy":"fifo",`, want: FIFO},
	} {
		t.Run(test.name, func(t *testing.T) {
			parsed, err := ParseConfig(config(test.field))
			if err != nil {
				t.Fatal(err)
			}
			if got := parsed.Currencies[0].Accounts[0].Policy; got != test.want {
				t.Fatalf("account policy = %v, want %v", got, test.want)
			}
		})
	}
	for _, field := range []string{`"queuePolicy":null,`, `"queuePolicy":17,`, `"queuePolicy":"other",`} {
		if _, err := ParseConfig(config(field)); err == nil {
			t.Fatalf("invalid account policy %s was accepted", field)
		}
	}
}

func TestReprioritizeCommandSchema(t *testing.T) {
	p := NewParser(testConfig(t, "fifo", 0))
	valid := p.Parse([]byte(`{"type":"reprioritize","target":"p-1","priority":"urgent"}`))
	if valid.Kind != Reprioritize || valid.ID != "p-1" || !valid.Urgent {
		t.Fatalf("valid reprioritize parsed as %+v", valid)
	}
	for _, line := range []string{
		`{"type":"reprioritize","target":"p-1"}`,
		`{"type":"reprioritize","priority":"urgent"}`,
		`{"type":"reprioritize","target":"p-1","priority":null}`,
		`{"type":"reprioritize","target":"p-1","priority":"high"}`,
		`{"type":"reprioritize","target":"p-1","priority":"urgent","id":"x"}`,
		`{"type":"reprioritize","target":"p-1","target":"p-2","priority":"urgent"}`,
	} {
		if got := p.Parse([]byte(line)); got.Kind != Invalid {
			t.Errorf("invalid command parsed as %+v: %s", got, line)
		}
	}
}

func TestAfterAllValidationAndCanonicalIdempotencyPayload(t *testing.T) {
	p := NewParser(testConfig(t, "fifo", 0))
	prefix := `{"type":"pay","id":"p","day":1,"currency":"EUR","from":"A","to":"B","amount":1,"priority":"normal"`
	first := p.Parse([]byte(prefix + `,"afterAll":["p2","p1"]}`))
	second := p.Parse([]byte(prefix + `,"afterAll":["p1","p2"]}`))
	if first.Kind != Pay || second.Kind != Pay || first.Payload != second.Payload ||
		first.Payload.AfterAll != "p1,p2" || first.AfterAll[0] != "p1" || first.AfterAll[1] != "p2" {
		t.Fatalf("afterAll was not canonicalized: first=%+v second=%+v", first, second)
	}
	sixteen := make([]string, 16)
	for i := range sixteen {
		sixteen[i] = fmt.Sprintf(`"p%d"`, i)
	}
	if got := p.Parse([]byte(prefix + `,"afterAll":[` + strings.Join(sixteen, ",") + `]}`)); got.Kind != Pay || len(got.AfterAll) != 16 {
		t.Fatalf("16 prerequisites parsed as %+v", got)
	}
	invalid := []string{
		prefix + `,"afterAll":[]}`,
		prefix + `,"afterAll":["p1","p1"]}`,
		prefix + `,"afterAll":[null]}`,
		prefix + `,"afterAll":["bad id"]}`,
		prefix + `,"after":"p0","afterAll":["p1"]}`,
	}
	tooMany := make([]string, 17)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf(`"p%d"`, i)
	}
	invalid = append(invalid, prefix+`,"afterAll":[`+strings.Join(tooMany, ",")+`]}`)
	for _, line := range invalid {
		if got := p.Parse([]byte(line)); got.Kind != Invalid {
			t.Errorf("invalid afterAll parsed as %+v: %s", got, line)
		}
	}
}

func TestReprioritizeReindexesWithoutChangingArrivalOrder(t *testing.T) {
	e := New(testConfig(t, "fifo", 0), Options{})
	e.Process(2, []byte(`{"type":"pay","id":"p","day":1,"currency":"EUR","from":"A","to":"B","amount":151,"priority":"normal"}`))
	p := e.Partitions[0]
	x := p.routed["p"]
	from := &p.accounts[x.from]
	if from.pendingNormal != 1 || from.queue.first() != x || x.seq != 1 {
		t.Fatal("initial pending indexes are inconsistent")
	}
	e.Process(3, []byte(`{"type":"reprioritize","target":"p","priority":"urgent"}`))
	if from.pendingNormal != 0 || from.queue.first() != x || x.key() != x.seq {
		t.Fatal("urgent reprioritization did not update indexes while preserving arrival sequence")
	}
	e.Process(4, []byte(`{"type":"reprioritize","target":"p","priority":"normal"}`))
	if from.pendingNormal != 1 || from.queue.first() != x || x.key() != normalBit|x.seq {
		t.Fatal("normal reprioritization did not restore indexes while preserving arrival sequence")
	}
}

func TestReprioritizeDoesNotTriggerCycle(t *testing.T) {
	e := New(testConfig(t, "fifo", 1), Options{})
	e.Process(2, []byte(`{"type":"pay","id":"p","day":1,"currency":"EUR","from":"A","to":"B","amount":151,"priority":"normal"}`))
	if got := e.Stats().Cycles; got != 1 {
		t.Fatalf("cycles after accepted payment = %d, want 1", got)
	}
	e.Process(3, []byte(`{"type":"reprioritize","target":"p","priority":"urgent"}`))
	if got := e.Stats().Cycles; got != 1 {
		t.Fatalf("reprioritization triggered another cycle, got %d", got)
	}
}

func TestConcurrentEngineAccess(t *testing.T) {
	e := New(testConfig(t, "fifo", 0), Options{})
	var wg sync.WaitGroup
	for reader := 0; reader < 4; reader++ {
		wg.Go(func() {
			for range 250 {
				e.Digest()
				e.Lines()
				e.Stats()
				e.Balance("EUR", "A")
				e.PaymentStatus("p-7")
			}
		})
	}
	wg.Go(func() {
		for i := range 500 {
			line := []byte(fmt.Sprintf(`{"type":"pay","id":"p-%d","day":1,"currency":"EUR","from":"A","to":"B","amount":1,"priority":"normal"}`, i))
			e.Process(int64(i+2), line)
		}
	})
	wg.Wait()
	if got, _ := e.Balance("EUR", "A"); got != -45 {
		t.Fatalf("sender balance = %d, want -45 (reserve floor)", got)
	}
	if got, _ := e.Balance("EUR", "B"); got != 245 {
		t.Fatalf("receiver balance = %d, want 245", got)
	}
}

func TestRandomizedSettlementInvariants(t *testing.T) {
	for seed := uint64(1); seed <= 24; seed++ {
		policy := "fifo"
		if seed%2 == 0 {
			policy = "bypass"
		}
		cfg := testConfig(t, policy, int(seed%5))
		first := runRandomScenario(t, cfg, seed)
		second := runRandomScenario(t, cfg, seed)
		if string(first) != string(second) {
			t.Fatalf("seed %d produced different canonical dumps", seed)
		}
	}
}

func runRandomScenario(t *testing.T, cfg *Config, seed uint64) []byte {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	e := New(cfg, Options{KeepDump: true})
	participants := []string{"A", "B", "C", "D", "E"}
	prior := make([]string, 0, 250)
	day := int64(1)
	check := func() {
		t.Helper()
		var sum int64
		waiting := make(map[*payment]int)
		for _, predecessor := range e.Partitions[0].routed {
			for _, dependent := range predecessor.waiting {
				if dependent.status == Held {
					waiting[dependent]++
				}
			}
		}
		for i := range e.Partitions[0].accounts {
			a := &e.Partitions[0].accounts[i]
			sum += a.balance
			if a.balance < a.floor() {
				t.Fatalf("seed %d: %s balance %d is below floor %d", seed, a.cfg.Participant, a.balance, a.floor())
			}
			if e.Config.Policy == FIFO {
				if head := a.queue.first(); head != nil && head.amount <= a.available(head.urgent) {
					t.Fatalf("seed %d: affordable FIFO head %s remained queued", seed, head.id)
				}
			} else {
				a.queue.each(func(x *payment) bool {
					if x.amount <= a.available(x.urgent) {
						t.Fatalf("seed %d: affordable bypass payment %s remained queued", seed, x.id)
					}
					return true
				})
			}
		}
		if sum != 500 {
			t.Fatalf("seed %d: balance sum = %d, want 500", seed, sum)
		}
		if countPending(e.Partitions[0]) != e.Partitions[0].pendingCount {
			t.Fatalf("seed %d: pending linked list and count differ", seed)
		}
		for _, x := range e.Partitions[0].routed {
			switch x.status {
			case Held:
				if x.remainingPrerequisites == 0 || waiting[x] != x.remainingPrerequisites {
					t.Fatalf("seed %d: %s has %d remaining prerequisites and %d wait links", seed, x.id, x.remainingPrerequisites, waiting[x])
				}
			case Queued:
				if x.remainingPrerequisites != 0 || waiting[x] != 0 {
					t.Fatalf("seed %d: queued %s still has prerequisite links", seed, x.id)
				}
			}
		}
	}
	for i := range 250 {
		if i > 0 && i%70 == 0 {
			e.Process(int64(i+2), []byte(fmt.Sprintf(`{"type":"eod","day":%d}`, day)))
			day++
			check()
		}
		from := rng.IntN(len(participants))
		to := (from + 1 + rng.IntN(len(participants)-1)) % len(participants)
		id := fmt.Sprintf("r-%d", i)
		line := fmt.Sprintf(`{"type":"pay","id":%q,"day":%d,"currency":"EUR","from":%q,"to":%q,"amount":%d,"priority":%q`, id, day, participants[from], participants[to], 1+rng.IntN(200), []string{"normal", "urgent"}[rng.IntN(2)])
		if len(prior) > 0 && rng.IntN(4) == 0 {
			line += fmt.Sprintf(`,"after":%q`, prior[rng.IntN(len(prior))])
		} else if len(prior) > 1 && rng.IntN(4) == 0 {
			first := rng.IntN(len(prior))
			second := rng.IntN(len(prior) - 1)
			if second >= first {
				second++
			}
			line += fmt.Sprintf(`,"afterAll":[%q,%q]`, prior[first], prior[second])
		}
		line += `}`
		e.Process(int64(i+2), []byte(line))
		prior = append(prior, id)
		if rng.IntN(6) == 0 {
			target := prior[rng.IntN(len(prior))]
			priority := []string{"normal", "urgent"}[rng.IntN(2)]
			e.Process(int64(i+3000), []byte(fmt.Sprintf(`{"type":"reprioritize","target":%q,"priority":%q}`, target, priority)))
		}
		if len(prior) > 0 && rng.IntN(8) == 0 {
			target := prior[rng.IntN(len(prior))]
			e.Process(int64(i+1000), []byte(fmt.Sprintf(`{"type":"cancel","target":%q}`, target)))
		}
		check()
	}
	e.Process(2000, []byte(fmt.Sprintf(`{"type":"eod","day":%d}`, day)))
	check()
	for _, x := range e.Partitions[0].routed {
		if x.status.pending() {
			t.Fatalf("seed %d: %s remained pending after EOD", seed, x.id)
		}
	}
	return e.Dump()
}

func countPending(p *Partition) int {
	n := 0
	for x := p.pendingHead; x != nil; x = x.pendingNext {
		n++
	}
	return n
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }
