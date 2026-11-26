package engine

import (
	"math"
	"strconv"
)

// Status is the lifecycle state of a routed payment.
type Status uint8

// Payment states (REQ-20, REQ-21).
const (
	Queued Status = iota
	Held
	Settled
	Rejected
	Cancelled
)

func (s Status) String() string {
	return [...]string{"queued", "held", "settled", "rejected", "cancelled"}[s]
}

func (s Status) pending() bool { return s == Queued || s == Held }

// normalBit orders every normal payment after every urgent one (REQ-22).
const normalBit = uint64(1) << 62

type payment struct {
	id                     string
	seq                    uint64 // arrival position within the partition, from 1
	amount                 int64
	from, to               int32
	urgent                 bool
	status                 Status
	reason                 Code
	remainingPrerequisites int
	// removed holds the number of the last cycle that excluded this payment.
	removed uint64
	// waiting lists the held payments that depend directly on this one, in arrival order.
	waiting                  []*payment
	pendingPrev, pendingNext *payment
}

func (p *payment) key() uint64 {
	if p.urgent {
		return p.seq
	}
	return normalBit | p.seq
}

type account struct {
	cfg       *Account
	balance   int64
	sentToday int64

	queue   ordset // queued payments sent by this account
	pending ordset // queued and held payments sent by this account

	// Totals over pending payments, maintained incrementally (SPEC 5.3).
	pendingOut, pendingIn int64
	pendingNormal         int

	dirty bool
}

func (a *account) floor() int64 { return -a.cfg.CreditLine }

// available is the largest amount a queued payment of the given priority may
// settle for (REQ-23).
func (a *account) available(urgent bool) int64 {
	v := a.balance - a.floor()
	if !urgent {
		v -= a.cfg.UrgentReserve
	}
	return v
}

// Stats counts partition activity. Counters are not part of the canonical output.
type Stats struct {
	Gross, Netted      uint64
	GrossValue         int64
	NettedValue        int64
	ValueOverflow      bool
	Cycles, Productive uint64
	Removed            uint64
	CycleNanos         int64
	PeakPending        int
}

// Partition settles one currency. It has a single owner at any time, which is
// what makes the result deterministic without locks (REQ-4).
type Partition struct {
	cfg                      *Config
	code                     string
	out                      *stream
	accounts                 []account
	routed                   map[string]*payment
	pendingHead, pendingTail *payment // all pending payments, in arrival order

	seq          uint64
	pendingCount int
	sinceCycle   int64

	dirty     []int32
	dirtyHead int

	cycle cycleState
	stats Stats
	clock func() int64
}

func newPartition(cfg *Config, index int, out *stream, clock func() int64) *Partition {
	cur := &cfg.Currencies[index]
	p := &Partition{
		cfg: cfg, code: cur.Code, out: out, clock: clock,
		accounts: make([]account, len(cur.Accounts)),
		routed:   make(map[string]*payment),
	}
	for i := range p.accounts {
		p.accounts[i] = account{cfg: &cur.Accounts[i], balance: cur.Accounts[i].Balance}
	}
	p.cycle.init(len(p.accounts))
	return p
}

// Apply executes one operation produced by the sequencer.
func (p *Partition) Apply(op *Op) {
	switch op.Kind {
	case Pay:
		p.submit(op)
	case Cancel:
		p.cancel(op.ID)
	case Reprioritize:
		p.reprioritize(op.ID, op.Urgent)
	case EndOfDay:
		p.endOfDay(op.Day)
	}
}

func (p *Partition) reprioritize(id string, urgent bool) {
	x := p.routed[id]
	if x == nil || !x.status.pending() || x.urgent == urgent {
		p.out.begin("noop").str(id).end()
		return
	}
	from := &p.accounts[x.from]
	if x.status == Queued {
		from.queue.remove(x.key())
	}
	from.pending.remove(x.key())
	if !x.urgent {
		from.pendingNormal--
	}
	x.urgent = urgent
	if !x.urgent {
		from.pendingNormal++
	}
	from.pending.insert(x)
	if x.status == Queued {
		from.queue.insert(x)
	}
	priority := "normal"
	if urgent {
		priority = "urgent"
	}
	p.out.begin("reprioritize").str(id).str(priority).end()
	if x.status == Queued {
		p.markDirty(x.from)
		p.drain()
	}
}

// admit is stage 5 (REQ-14).
func (p *Partition) admit(op *Op, from *account, predecessors []*payment) Code {
	switch {
	case p.pendingCount >= p.cfg.MaxPending:
		return CodePartitionFull
	case from.cfg.MaxPayment > 0 && op.Amount > from.cfg.MaxPayment:
		return CodeLimitPayment
	case from.cfg.DailyCap > 0 && op.Amount > from.cfg.DailyCap-from.sentToday:
		return CodeLimitDaily
	}
	for _, predecessor := range predecessors {
		if predecessor == nil {
			return CodeUnknownDependency
		}
	}
	for _, predecessor := range predecessors {
		if predecessor.status == Rejected || predecessor.status == Cancelled {
			return CodeDependencyFailed
		}
	}
	return codeNone
}

func (p *Partition) submit(op *Op) {
	from := &p.accounts[op.From]
	var predecessors []*payment
	if op.After != "" {
		predecessors = append(predecessors, p.routed[op.After])
	}
	for _, id := range op.AfterAll {
		predecessors = append(predecessors, p.routed[id])
	}
	p.seq++
	x := &payment{id: op.ID, seq: p.seq, amount: op.Amount, from: op.From, to: op.To, urgent: op.Urgent}
	code := p.admit(op, from, predecessors)
	p.routed[x.id] = x
	if code != codeNone {
		p.reject(x, code)
		return
	}
	if from.cfg.DailyCap > 0 {
		from.sentToday += x.amount
	}
	p.track(x)
	for _, predecessor := range predecessors {
		if !predecessor.status.pending() {
			continue
		}
		x.remainingPrerequisites++
		predecessor.waiting = append(predecessor.waiting, x)
	}
	if x.remainingPrerequisites > 0 {
		x.status = Held
		p.out.begin("hold").str(x.id).end()
	} else {
		from.queue.insert(x)
		eligible := from.cfg.Policy == Bypass || from.queue.first() == x
		if eligible && x.amount <= from.available(x.urgent) {
			p.settleGross(x)
			p.drain()
		} else {
			p.out.begin("queue").str(x.id).end()
		}
	}

	p.sinceCycle++
	if p.cfg.CycleEvery > 0 && p.sinceCycle == p.cfg.CycleEvery {
		p.sinceCycle = 0
		p.runCycle()
	}
}

func (p *Partition) track(x *payment) {
	from, to := &p.accounts[x.from], &p.accounts[x.to]
	from.pending.insert(x)
	from.pendingOut += x.amount
	to.pendingIn += x.amount
	if !x.urgent {
		from.pendingNormal++
	}
	x.pendingPrev = p.pendingTail
	if p.pendingTail == nil {
		p.pendingHead = x
	} else {
		p.pendingTail.pendingNext = x
	}
	p.pendingTail = x
	p.pendingCount++
	p.stats.PeakPending = max(p.stats.PeakPending, p.pendingCount)
}

// retire moves a pending payment to a terminal state and removes it from every index.
func (p *Partition) retire(x *payment, status Status) {
	from, to := &p.accounts[x.from], &p.accounts[x.to]
	if x.status == Queued {
		from.queue.remove(x.key())
	}
	from.pending.remove(x.key())
	from.pendingOut -= x.amount
	to.pendingIn -= x.amount
	if !x.urgent {
		from.pendingNormal--
	}
	if x.pendingPrev == nil {
		p.pendingHead = x.pendingNext
	} else {
		x.pendingPrev.pendingNext = x.pendingNext
	}
	if x.pendingNext == nil {
		p.pendingTail = x.pendingPrev
	} else {
		x.pendingNext.pendingPrev = x.pendingPrev
	}
	x.pendingPrev, x.pendingNext = nil, nil
	p.pendingCount--
	x.status = status
}

func (p *Partition) reject(x *payment, code Code) {
	x.status, x.reason = Rejected, code
	p.out.begin("reject").str(x.id).str(string(code)).end()
}

func (p *Partition) markDirty(i int32) {
	if !p.accounts[i].dirty {
		p.accounts[i].dirty = true
		p.dirty = append(p.dirty, i)
	}
}

// release moves the held dependents of a settled payment into their queues.
func (p *Partition) release(settled *payment) {
	for _, d := range settled.waiting {
		if d.status != Held {
			continue
		}
		d.remainingPrerequisites--
		if d.remainingPrerequisites > 0 {
			continue
		}
		d.status = Queued
		p.accounts[d.from].queue.insert(d)
		p.out.begin("release").str(d.id).end()
		p.markDirty(d.from)
	}
	settled.waiting = nil
}

func (p *Partition) settleGross(x *payment) {
	p.retire(x, Settled)
	p.accounts[x.from].balance -= x.amount
	p.accounts[x.to].balance += x.amount
	p.stats.Gross++
	p.stats.GrossValue, p.stats.ValueOverflow = addStatValue(p.stats.GrossValue, x.amount, p.stats.ValueOverflow)
	p.out.begin("settle").str(x.id).str("gross").end()
	p.markDirty(x.to)
	p.release(x)
}

// drain is REQ-24.
func (p *Partition) drain() {
	for p.dirtyHead < len(p.dirty) {
		i := p.dirty[p.dirtyHead]
		p.dirtyHead++
		a := &p.accounts[i]
		a.dirty = false
		if a.cfg.Policy == FIFO {
			for x := a.queue.first(); x != nil && x.amount <= a.available(x.urgent); x = a.queue.first() {
				p.settleGross(x)
			}
		} else {
			p.drainBypass(a)
		}
		// Compact once the consumed prefix dominates the work list.
		if p.dirtyHead > 64 && p.dirtyHead*2 > len(p.dirty) {
			p.dirty = p.dirty[:copy(p.dirty, p.dirty[p.dirtyHead:])]
			p.dirtyHead = 0
		}
	}
	p.dirty, p.dirtyHead = p.dirty[:0], 0
}

// drainBypass makes one in-order pass. The balance of the account only falls
// during its own pass, so skipping unaffordable payments is exact.
func (p *Partition) drainBypass(a *account) {
	cursor := uint64(0)
	for {
		var x *payment
		if cursor < normalBit {
			if u := a.queue.firstFit(cursor, a.available(true)); u != nil && u.urgent {
				x = u
			}
		}
		if x == nil {
			x = a.queue.firstFit(max(cursor, normalBit-1), a.available(false))
		}
		if x == nil {
			return
		}
		cursor = x.key()
		p.settleGross(x)
	}
}

// cancel is REQ-25.
func (p *Partition) cancel(id string) {
	x := p.routed[id]
	if x == nil || !x.status.pending() {
		p.out.begin("noop").str(id).end()
		return
	}
	p.retire(x, Cancelled)
	p.out.begin("cancel").str(id).end()
	p.failDependents(x)
	p.markDirty(x.from)
	p.drain()
}

func (p *Partition) failDependents(root *payment) {
	var failed []*payment
	stack := []*payment{root}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, d := range x.waiting {
			if d.status == Held {
				d.status = Rejected
				failed = append(failed, d)
				stack = append(stack, d)
			}
		}
		x.waiting = nil
	}
	sortByArrival(failed)
	for _, d := range failed {
		p.retire(d, Rejected)
		p.reject(d, CodeDependencyFailed)
	}
}

// endOfDay is REQ-40.
func (p *Partition) endOfDay(day int64) {
	p.runCycle()
	var rest []*payment
	for x := p.pendingHead; x != nil; x = x.pendingNext {
		rest = append(rest, x)
	}
	for i := range p.accounts {
		p.accounts[i].sentToday = 0
	}
	for _, x := range rest {
		x.waiting = nil
		p.retire(x, Rejected)
		p.reject(x, CodeEODUnsettled)
	}
	p.sinceCycle = 0
	p.out.begin("eod").num(day).end()
}

func appendInt(b []byte, v int64) []byte { return strconv.AppendInt(b, v, 10) }

func addStatValue(total, amount int64, overflow bool) (int64, bool) {
	if amount > 0 && total > math.MaxInt64-amount {
		return math.MaxInt64, true
	}
	return total + amount, overflow
}
