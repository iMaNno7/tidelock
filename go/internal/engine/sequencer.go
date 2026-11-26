package engine

import "math"

// Route tells the caller which partition work an admitted command requires.
type Route struct {
	// Currency is a partition index, AllCurrencies, or NoRoute.
	Currency int
	Op       Op
}

// Special Route.Currency values.
const (
	NoRoute       = -1
	AllCurrencies = -2
)

// Op is one unit of partition work.
type Op struct {
	Kind     Kind
	ID       string
	After    string
	AfterAll []string
	From, To int32
	Amount   int64
	Urgent   bool
	Day      int64
}

type record struct {
	payload  Payload
	code     Code // stage 4 rejection, if any
	currency int
}

// Sequencer runs the order-dependent stages 3 and 4. It is the only component
// that sees every command, so it owns payment identity and the business day. It
// is not safe for concurrent use.
type Sequencer struct {
	cfg          *Config
	day          int64
	dayExhausted bool
	seen         map[string]record
	out          *stream
}

func newSequencer(cfg *Config, out *stream) *Sequencer {
	return &Sequencer{cfg: cfg, day: 1, seen: make(map[string]record), out: out}
}

func (s *Sequencer) emit(line int64, id string, code Code) {
	s.out.start = len(s.out.buf)
	s.out.buf = appendInt(s.out.buf, line)
	s.out.str(id).str(string(code)).end()
}

// Admit decides what happens to the command on the given line.
func (s *Sequencer) Admit(line int64, c *Command) Route {
	none := Route{Currency: NoRoute}
	switch c.Kind {
	case Pay:
		return s.admitPay(line, c)
	case Cancel, Reprioritize:
		r, ok := s.seen[c.ID]
		if !ok || r.code != codeNone {
			s.emit(line, c.ID, CodeNoop)
			return none
		}
		return Route{Currency: r.currency, Op: Op{Kind: c.Kind, ID: c.ID, Urgent: c.Urgent}}
	case EndOfDay:
		if s.dayExhausted || c.Day != s.day {
			s.emit(line, "-", CodeBadEOD)
			return none
		}
		if s.day == math.MaxInt64 {
			s.dayExhausted = true
		} else {
			s.day++
		}
		return Route{Currency: AllCurrencies, Op: Op{Kind: EndOfDay, Day: c.Day}}
	default:
		s.emit(line, "-", CodeSchema)
		return none
	}
}

func (s *Sequencer) admitPay(line int64, c *Command) Route {
	none := Route{Currency: NoRoute}
	if c.refCode != codeNone {
		s.emit(line, c.ID, c.refCode)
		return none
	}
	if prior, ok := s.seen[c.ID]; ok {
		code := CodeIDConflict
		if prior.payload == c.Payload {
			code = CodeDuplicate
		}
		s.emit(line, c.ID, code)
		return none
	}
	code := s.businessRules(&c.Payload)
	s.seen[c.ID] = record{payload: c.Payload, code: code, currency: c.currency}
	if code != codeNone {
		s.emit(line, c.ID, code)
		return none
	}
	return Route{Currency: c.currency, Op: Op{
		Kind: Pay, ID: c.ID, After: c.Payload.After, AfterAll: c.AfterAll, From: c.from, To: c.to,
		Amount: c.Payload.Amount, Urgent: c.Payload.Urgent,
	}}
}

// businessRules is stage 4 (REQ-13).
func (s *Sequencer) businessRules(p *Payload) Code {
	switch {
	case s.dayExhausted:
		return CodeCutoffPassed
	case p.Day < s.day:
		return CodeCutoffPassed
	case p.Day > s.day:
		return CodeFutureDay
	case p.Amount <= 0:
		return CodeInvalidAmount
	case p.Amount > s.cfg.MaxAmount:
		return CodeAmountTooLarge
	case p.From == p.To:
		return CodeSelfPayment
	}
	return codeNone
}
