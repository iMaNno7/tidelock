package engine

import (
	"bytes"
	"encoding/json/jsontext"
	"io"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Kind identifies a parsed command.
type Kind uint8

// Command kinds. Invalid means the line failed stage 1.
const (
	Invalid Kind = iota
	Pay
	Cancel
	Reprioritize
	EndOfDay
)

// Code is a rejection or sequencer outcome code.
type Code string

// Codes defined by SPEC sections 3 and 4.
const (
	codeNone              Code = ""
	CodeSchema            Code = "SCHEMA"
	CodeUnknownCurrency   Code = "UNKNOWN_CURRENCY"
	CodeUnknownParty      Code = "UNKNOWN_PARTICIPANT"
	CodeInactiveParty     Code = "INACTIVE_PARTICIPANT"
	CodeNoAccount         Code = "NO_ACCOUNT"
	CodeDuplicate         Code = "DUPLICATE"
	CodeIDConflict        Code = "ID_CONFLICT"
	CodeCutoffPassed      Code = "CUTOFF_PASSED"
	CodeFutureDay         Code = "FUTURE_DAY"
	CodeInvalidAmount     Code = "INVALID_AMOUNT"
	CodeAmountTooLarge    Code = "AMOUNT_TOO_LARGE"
	CodeSelfPayment       Code = "SELF_PAYMENT"
	CodeNoop              Code = "NOOP"
	CodeBadEOD            Code = "BAD_EOD"
	CodePartitionFull     Code = "PARTITION_FULL"
	CodeLimitPayment      Code = "LIMIT_PAYMENT"
	CodeLimitDaily        Code = "LIMIT_DAILY"
	CodeUnknownDependency Code = "UNKNOWN_DEPENDENCY"
	CodeDependencyFailed  Code = "DEPENDENCY_FAILED"
	CodeEODUnsettled      Code = "EOD_UNSETTLED"
)

// Payload is the idempotency identity of a payment (REQ-12). It is comparable.
type Payload struct {
	Day      int64
	Currency string
	From     string
	To       string
	Amount   int64
	Urgent   bool
	After    string
	AfterAll string
}

// Command is the result of the stateless stages 1 and 2. Parsing it has no side
// effects, so many commands can be parsed concurrently.
type Command struct {
	Kind     Kind
	ID       string // payment id, or cancel/reprioritize target
	Day      int64
	Urgent   bool
	AfterAll []string
	Payload  Payload

	refCode  Code // stage 2 failure
	currency int
	from, to int32
}

// Parser runs stages 1 and 2. It is not safe for concurrent use; create one per
// goroutine.
type Parser struct {
	cfg    *Config
	reader bytes.Reader
	dec    *jsontext.Decoder
}

// NewParser returns a parser bound to cfg.
func NewParser(cfg *Config) *Parser {
	return &Parser{cfg: cfg, dec: new(jsontext.Decoder)}
}

const (
	fType = 1 << iota
	fID
	fDay
	fCurrency
	fFrom
	fTo
	fAmount
	fPriority
	fAfter
	fAfterAll
	fTarget
)

const (
	payRequired          = fType | fID | fDay | fCurrency | fFrom | fTo | fAmount | fPriority
	cancelRequired       = fType | fTarget
	reprioritizeRequired = fType | fTarget | fPriority
	eodRequired          = fType | fDay
)

type rawFields struct {
	seen                                                 int
	typ, id, currency, from, to, priority, after, target string
	afterAll                                             []string
	day, amount                                          int64
}

// Parse validates one command line.
func (p *Parser) Parse(line []byte) Command {
	var f rawFields
	if !p.decode(line, &f) {
		return Command{}
	}
	switch {
	case f.typ == "pay" && f.seen&^(fAfter|fAfterAll) == payRequired:
		if f.seen&fAfter != 0 && f.seen&fAfterAll != 0 {
			return Command{}
		}
		if len(f.afterAll) > 16 {
			return Command{}
		}
		if !validID(f.id) || !validID(f.from) || !validID(f.to) || !validCurrency(f.currency) ||
			(f.priority != "urgent" && f.priority != "normal") || (f.seen&fAfter != 0 && !validID(f.after)) ||
			(f.seen&fAfterAll != 0 && (len(f.afterAll) == 0 || !validDistinctIDs(f.afterAll))) {
			return Command{}
		}
		sort.Strings(f.afterAll)
		afterAllKey := strings.Join(f.afterAll, ",")
		c := Command{Kind: Pay, ID: f.id, Day: f.day, Payload: Payload{
			Day: f.day, Currency: f.currency, From: f.from, To: f.to, Amount: f.amount,
			Urgent: f.priority == "urgent", After: f.after, AfterAll: afterAllKey,
		}, AfterAll: f.afterAll}
		p.resolve(&c)
		return c
	case f.typ == "cancel" && f.seen == cancelRequired && validID(f.target):
		return Command{Kind: Cancel, ID: f.target}
	case f.typ == "reprioritize" && f.seen == reprioritizeRequired && validID(f.target) &&
		(f.priority == "urgent" || f.priority == "normal"):
		return Command{Kind: Reprioritize, ID: f.target, Urgent: f.priority == "urgent"}
	case f.typ == "eod" && f.seen == eodRequired:
		return Command{Kind: EndOfDay, Day: f.day}
	}
	return Command{}
}

func validDistinctIDs(ids []string) bool {
	for i, id := range ids {
		if !validID(id) {
			return false
		}
		for j := 0; j < i; j++ {
			if ids[j] == id {
				return false
			}
		}
	}
	return true
}

// resolve is stage 2 (REQ-11).
func (p *Parser) resolve(c *Command) {
	ci, ok := p.cfg.currencyIndex[c.Payload.Currency]
	if !ok {
		c.refCode = CodeUnknownCurrency
		return
	}
	c.currency = ci
	c.from, c.refCode = p.party(c.Payload.From, ci)
	if c.refCode == codeNone {
		c.to, c.refCode = p.party(c.Payload.To, ci)
	}
}

func (p *Parser) party(id string, currency int) (int32, Code) {
	entry, ok := p.cfg.participants[id]
	switch {
	case !ok:
		return 0, CodeUnknownParty
	case !entry.active:
		return 0, CodeInactiveParty
	case entry.accounts[currency] < 0:
		return 0, CodeNoAccount
	}
	return entry.accounts[currency], codeNone
}

// decode reads exactly one flat JSON object. jsontext rejects duplicate names
// and invalid UTF-8 by default.
func (p *Parser) decode(line []byte, f *rawFields) bool {
	if len(line) > MaxLineBytes || !utf8.Valid(line) {
		return false
	}
	p.reader.Reset(line)
	p.dec.Reset(&p.reader)
	if tok, err := p.dec.ReadToken(); err != nil || tok.Kind() != '{' {
		return false
	}
	for {
		name, err := p.dec.ReadToken()
		if err != nil {
			return false
		}
		if name.Kind() == '}' {
			break
		}
		var text *string
		var number *int64
		var bit int
		switch name.String() {
		case "type":
			text, bit = &f.typ, fType
		case "id":
			text, bit = &f.id, fID
		case "day":
			number, bit = &f.day, fDay
		case "currency":
			text, bit = &f.currency, fCurrency
		case "from":
			text, bit = &f.from, fFrom
		case "to":
			text, bit = &f.to, fTo
		case "amount":
			number, bit = &f.amount, fAmount
		case "priority":
			text, bit = &f.priority, fPriority
		case "after":
			text, bit = &f.after, fAfter
		case "afterAll":
			f.seen |= fAfterAll
			tok, err := p.dec.ReadToken()
			if err != nil || tok.Kind() != '[' {
				return false
			}
			for {
				tok, err = p.dec.ReadToken()
				if err != nil {
					return false
				}
				if tok.Kind() == ']' {
					break
				}
				if tok.Kind() != '"' || len(f.afterAll) == 16 {
					return false
				}
				f.afterAll = append(f.afterAll, tok.String())
			}
			continue
		case "target":
			text, bit = &f.target, fTarget
		default:
			return false
		}
		f.seen |= bit
		if text != nil {
			tok, err := p.dec.ReadToken()
			if err != nil || tok.Kind() != '"' {
				return false
			}
			*text = tok.String()
			continue
		}
		value, err := p.dec.ReadValue()
		if err != nil || value.Kind() != '0' {
			return false
		}
		// ParseInt rejects fractions, exponents, and out-of-range values; the
		// JSON grammar already rejected '+' and leading zeros.
		n, err := strconv.ParseInt(string(value), 10, 64)
		if err != nil {
			return false
		}
		*number = n
	}
	_, err := p.dec.ReadToken()
	return err == io.EOF
}
