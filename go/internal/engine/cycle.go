package engine

import (
	"cmp"
	"math"
	"slices"
)

// cycleState holds the scratch buffers of the offsetting cycle, reused across runs.
type cycleState struct {
	number uint64
	net    []int64
	normal []int    // selected normal payments per account
	cursor []uint64 // payments with keys at or above the cursor have been examined
	heap   indexHeap
	stack  []*payment
	chosen []*payment
}

func (c *cycleState) init(n int) {
	c.net = make([]int64, n)
	c.normal = make([]int, n)
	c.cursor = make([]uint64, n)
	c.heap.member = make([]bool, n)
}

// indexHeap is a min-heap of account numbers without duplicates. Account numbers
// follow ordinal participant order, so the minimum is the smallest identifier.
type indexHeap struct {
	items  []int32
	member []bool
}

func (h *indexHeap) push(v int32) {
	if h.member[v] {
		return
	}
	h.member[v] = true
	h.items = append(h.items, v)
	for i := len(h.items) - 1; i > 0; {
		parent := (i - 1) / 2
		if h.items[parent] <= h.items[i] {
			break
		}
		h.items[parent], h.items[i] = h.items[i], h.items[parent]
		i = parent
	}
}

func (h *indexHeap) pop() int32 {
	top := h.items[0]
	last := len(h.items) - 1
	h.items[0] = h.items[last]
	h.items = h.items[:last]
	for i := 0; ; {
		child := 2*i + 1
		if child >= last {
			break
		}
		if child+1 < last && h.items[child+1] < h.items[child] {
			child++
		}
		if h.items[i] <= h.items[child] {
			break
		}
		h.items[i], h.items[child] = h.items[child], h.items[i]
		i = child
	}
	h.member[top] = false
	return top
}

func (p *Partition) feasible(i int32) bool {
	c, a := &p.cycle, &p.accounts[i]
	required := a.floor()
	if c.normal[i] > 0 && c.net[i] < a.balance {
		required += a.cfg.UrgentReserve
	}
	return c.net[i] >= required
}

// selectOffsetting is the greedy removal heuristic of REQ-31. It starts from
// every pending payment and peels queue tails off infeasible accounts. Its cost
// depends on the number of accounts and removals, not on how much is pending.
func (p *Partition) selectOffsetting() {
	c := &p.cycle
	for i := range p.accounts {
		a := &p.accounts[i]
		c.net[i] = a.balance + a.pendingIn - a.pendingOut
		c.normal[i] = a.pendingNormal
		c.cursor[i] = math.MaxUint64
		if !p.feasible(int32(i)) {
			c.heap.push(int32(i))
		}
	}
	for len(c.heap.items) > 0 {
		i := c.heap.pop()
		if p.feasible(i) {
			continue
		}
		// An infeasible account always has a selected outgoing payment.
		var tail *payment
		for {
			tail = p.accounts[i].pending.below(c.cursor[i])
			c.cursor[i] = tail.key()
			if tail.removed != c.number {
				break
			}
		}
		p.exclude(tail)
		if !p.feasible(i) {
			c.heap.push(i)
		}
	}
}

// exclude removes a payment and, transitively, everything depending on it.
func (p *Partition) exclude(root *payment) {
	c := &p.cycle
	c.stack = append(c.stack[:0], root)
	for len(c.stack) > 0 {
		x := c.stack[len(c.stack)-1]
		c.stack = c.stack[:len(c.stack)-1]
		if x.removed == c.number {
			continue
		}
		x.removed = c.number
		p.stats.Removed++
		c.net[x.from] += x.amount
		c.net[x.to] -= x.amount
		if !x.urgent {
			c.normal[x.from]--
		}
		if !p.feasible(x.to) {
			c.heap.push(x.to)
		}
		for _, d := range x.waiting {
			if d.status == Held {
				c.stack = append(c.stack, d)
			}
		}
	}
}

// collect gathers the surviving selection in arrival order. Every survivor sits
// below its sender's cursor: payments at or above it were all removed.
func (p *Partition) collect() []*payment {
	// Pending payments are already linked in partition arrival order.
	c := &p.cycle
	c.chosen = c.chosen[:0]
	for x := p.pendingHead; x != nil; x = x.pendingNext {
		if x.removed != c.number {
			c.chosen = append(c.chosen, x)
		}
	}
	return c.chosen
}

// runCycle selects and atomically applies one offsetting batch (REQ-30..32).
func (p *Partition) runCycle() {
	var started int64
	if p.clock != nil {
		started = p.clock()
		defer func() { p.stats.CycleNanos += p.clock() - started }()
	}
	c := &p.cycle
	c.number++
	p.stats.Cycles++
	if p.pendingCount == 0 {
		return
	}
	p.selectOffsetting()
	chosen := p.collect()
	if len(chosen) == 0 {
		return
	}
	var total int64
	for _, x := range chosen {
		total += x.amount
	}
	p.stats.Productive++
	p.stats.Netted += uint64(len(chosen))
	p.stats.NettedValue, p.stats.ValueOverflow = addStatValue(p.stats.NettedValue, total, p.stats.ValueOverflow)
	p.out.begin("cycle").num(int64(c.number)).num(int64(len(chosen))).num(total).end()

	// The cursor slice is free now; reuse the heap to order touched accounts.
	for _, x := range chosen {
		p.retire(x, Settled)
		p.out.begin("settle").str(x.id).str("cycle").num(int64(c.number)).end()
		p.accounts[x.from].balance -= x.amount
		p.accounts[x.to].balance += x.amount
		c.heap.push(x.from)
		c.heap.push(x.to)
	}
	for len(c.heap.items) > 0 {
		p.markDirty(c.heap.pop())
	}
	for _, x := range chosen {
		p.release(x)
	}
	p.drain()
}

func sortByArrival(list []*payment) {
	slices.SortFunc(list, func(a, b *payment) int { return cmp.Compare(a.seq, b.seq) })
}
