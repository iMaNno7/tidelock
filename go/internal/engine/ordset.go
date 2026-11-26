package engine

// ordset is a treap of payments ordered by queue key and augmented with the
// smallest amount in each subtree. The augmentation lets a bypass drain jump to
// the next affordable payment in expected O(log n) instead of scanning the queue.
// The standard library has no ordered container, hence this small one.
type ordset struct{ root *node }

type node struct {
	pay         *payment
	key         uint64
	priority    uint64
	minAmount   int64
	left, right *node
}

// heapPriority derives a well-mixed, deterministic heap priority (splitmix64).
func heapPriority(key uint64) uint64 {
	z := key + 0x9e3779b97f4a7c15
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func (n *node) update() {
	m := n.pay.amount
	if n.left != nil {
		m = min(m, n.left.minAmount)
	}
	if n.right != nil {
		m = min(m, n.right.minAmount)
	}
	n.minAmount = m
}

func (s *ordset) insert(p *payment) {
	k := p.key()
	left, right := split(s.root, k)
	n := &node{pay: p, key: k, priority: heapPriority(k), minAmount: p.amount}
	s.root = merge(merge(left, n), right)
}

func (s *ordset) remove(key uint64) { s.root = remove(s.root, key) }

// split returns the nodes with keys below key and those at or above it.
func split(n *node, key uint64) (*node, *node) {
	if n == nil {
		return nil, nil
	}
	if n.key < key {
		l, r := split(n.right, key)
		n.right = l
		n.update()
		return n, r
	}
	l, r := split(n.left, key)
	n.left = r
	n.update()
	return l, n
}

// merge joins two treaps where every key in a precedes every key in b.
func merge(a, b *node) *node {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	case a.priority > b.priority:
		a.right = merge(a.right, b)
		a.update()
		return a
	}
	b.left = merge(a, b.left)
	b.update()
	return b
}

func remove(n *node, key uint64) *node {
	if n == nil {
		return nil
	}
	switch {
	case key < n.key:
		n.left = remove(n.left, key)
	case key > n.key:
		n.right = remove(n.right, key)
	default:
		return merge(n.left, n.right)
	}
	n.update()
	return n
}

func (s *ordset) first() *payment {
	n := s.root
	if n == nil {
		return nil
	}
	for n.left != nil {
		n = n.left
	}
	return n.pay
}

// below returns the payment with the largest key strictly below key.
func (s *ordset) below(key uint64) *payment {
	var best *payment
	for n := s.root; n != nil; {
		if n.key < key {
			best, n = n.pay, n.right
		} else {
			n = n.left
		}
	}
	return best
}

// firstFit returns the first payment with a key strictly above after and an
// amount no larger than limit.
func (s *ordset) firstFit(after uint64, limit int64) *payment {
	return firstFit(s.root, after, limit)
}

func firstFit(n *node, after uint64, limit int64) *payment {
	if n == nil || n.minAmount > limit {
		return nil
	}
	if n.key > after {
		if p := firstFit(n.left, after, limit); p != nil {
			return p
		}
		if n.pay.amount <= limit {
			return n.pay
		}
	}
	return firstFit(n.right, after, limit)
}

// each visits payments in key order until visit returns false.
func (s *ordset) each(visit func(*payment) bool) { each(s.root, visit) }

func each(n *node, visit func(*payment) bool) bool {
	return n == nil || (each(n.left, visit) && visit(n.pay) && each(n.right, visit))
}
