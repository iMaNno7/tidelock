// Package engine implements the deterministic settlement core described in
// spec/SPEC.md. It performs no I/O and never reads the wall clock.
package engine

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"slices"
)

const (
	maxMoney        = 1_000_000_000_000_000
	maxAmountCap    = 1_000_000_000_000
	maxPendingCap   = 1_000_000
	maxParticipants = 4096
	// MaxLineBytes is the largest command line accepted by stage 1.
	MaxLineBytes = 65536
)

// QueuePolicy selects how a sender queue is drained.
type QueuePolicy uint8

// Queue policies (REQ-24).
const (
	FIFO QueuePolicy = iota
	Bypass
)

// Account is the static configuration of one participant account.
type Account struct {
	Participant   string
	Policy        QueuePolicy
	Balance       int64
	CreditLine    int64
	UrgentReserve int64
	MaxPayment    int64
	DailyCap      int64
}

// Currency holds one partition's accounts in ordinal participant order. The
// slice index is the dense account number used throughout the partition.
type Currency struct {
	Code     string
	Accounts []Account
}

type participant struct {
	active bool
	// accounts maps a currency index to a dense account number, or -1.
	accounts []int32
}

// Config is a validated configuration.
type Config struct {
	Policy     QueuePolicy
	CycleEvery int64
	MaxAmount  int64
	MaxPending int
	Currencies []Currency // ordinal code order

	currencyIndex map[string]int
	participants  map[string]*participant
}

type configDTO struct {
	Type         *string           `json:"type"`
	QueuePolicy  *string           `json:"queuePolicy"`
	CycleEvery   *int64            `json:"cycleEvery"`
	MaxAmount    *int64            `json:"maxAmount"`
	MaxPending   *int64            `json:"maxPending"`
	Currencies   *[]string         `json:"currencies"`
	Participants *[]participantDTO `json:"participants"`
}

type participantDTO struct {
	ID       *string       `json:"id"`
	Active   *bool         `json:"active"`
	Accounts *[]accountDTO `json:"accounts"`
}

type accountDTO struct {
	Currency      *string        `json:"currency"`
	QueuePolicy   jsontext.Value `json:"queuePolicy"`
	Balance       *int64         `json:"balance"`
	CreditLine    *int64         `json:"creditLine"`
	UrgentReserve *int64         `json:"urgentReserve"`
	MaxPayment    *int64         `json:"maxPayment"`
	DailyCap      *int64         `json:"dailyCap"`
}

var errMissingField = errors.New("config: missing field")

// ParseConfig validates the configuration line (SPEC 2.1).
func ParseConfig(line []byte) (*Config, error) {
	if len(line) > MaxLineBytes {
		return nil, errors.New("config: line exceeds 65536 bytes")
	}
	var d configDTO
	if err := json.Unmarshal(line, &d, json.RejectUnknownMembers(true)); err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	if d.Type == nil || d.QueuePolicy == nil || d.CycleEvery == nil || d.MaxAmount == nil ||
		d.MaxPending == nil || d.Currencies == nil || d.Participants == nil {
		return nil, errMissingField
	}
	if *d.Type != "config" {
		return nil, errors.New("config: first line must have type config")
	}
	c := &Config{
		CycleEvery:    *d.CycleEvery,
		MaxAmount:     *d.MaxAmount,
		MaxPending:    int(*d.MaxPending),
		currencyIndex: map[string]int{},
		participants:  map[string]*participant{},
	}
	policy, ok := parseQueuePolicy(*d.QueuePolicy)
	if !ok {
		return nil, fmt.Errorf("config: unknown queuePolicy %q", *d.QueuePolicy)
	}
	c.Policy = policy
	if c.CycleEvery < 0 || c.CycleEvery > 1_000_000_000 {
		return nil, errors.New("config: cycleEvery out of range")
	}
	if c.MaxAmount < 1 || c.MaxAmount > maxAmountCap {
		return nil, errors.New("config: maxAmount out of range")
	}
	if *d.MaxPending < 1 || *d.MaxPending > maxPendingCap {
		return nil, errors.New("config: maxPending out of range")
	}
	codes := slices.Clone(*d.Currencies)
	slices.Sort(codes)
	for i, code := range codes {
		if !validCurrency(code) {
			return nil, fmt.Errorf("config: invalid currency %q", code)
		}
		if _, dup := c.currencyIndex[code]; dup {
			return nil, fmt.Errorf("config: duplicate currency %q", code)
		}
		c.currencyIndex[code] = i
		c.Currencies = append(c.Currencies, Currency{Code: code})
	}
	if len(*d.Participants) > maxParticipants {
		return nil, errors.New("config: too many participants")
	}
	return c, c.addParticipants(*d.Participants)
}

func (c *Config) addParticipants(list []participantDTO) error {
	for _, p := range list {
		if p.ID == nil || p.Active == nil || p.Accounts == nil {
			return errMissingField
		}
		if !validID(*p.ID) {
			return fmt.Errorf("config: invalid participant id %q", *p.ID)
		}
	}
	// Accounts are appended in ordinal participant order (Go compares strings bytewise).
	slices.SortFunc(list, func(a, b participantDTO) int { return compareStrings(*a.ID, *b.ID) })
	for _, p := range list {
		if _, dup := c.participants[*p.ID]; dup {
			return fmt.Errorf("config: duplicate participant %q", *p.ID)
		}
		entry := &participant{active: *p.Active, accounts: make([]int32, len(c.Currencies))}
		for i := range entry.accounts {
			entry.accounts[i] = -1
		}
		c.participants[*p.ID] = entry
		for _, a := range *p.Accounts {
			if a.Currency == nil || a.Balance == nil || a.CreditLine == nil || a.UrgentReserve == nil ||
				a.MaxPayment == nil || a.DailyCap == nil {
				return errMissingField
			}
			ci, ok := c.currencyIndex[*a.Currency]
			if !ok || entry.accounts[ci] >= 0 {
				return fmt.Errorf("config: bad or repeated account currency for %q", *p.ID)
			}
			for _, v := range []int64{*a.CreditLine, *a.UrgentReserve, *a.MaxPayment, *a.DailyCap} {
				if v < 0 || v > maxMoney {
					return fmt.Errorf("config: account value out of range for %q", *p.ID)
				}
			}
			if *a.Balance < -*a.CreditLine || *a.Balance > maxMoney {
				return fmt.Errorf("config: balance out of range for %q", *p.ID)
			}
			policy := c.Policy
			if len(a.QueuePolicy) > 0 {
				if a.QueuePolicy.Kind() != jsontext.KindString {
					return fmt.Errorf("config: invalid account queuePolicy for %q", *p.ID)
				}
				var value string
				if err := json.Unmarshal(a.QueuePolicy, &value); err != nil {
					return fmt.Errorf("config: invalid account queuePolicy for %q", *p.ID)
				}
				var ok bool
				if policy, ok = parseQueuePolicy(value); !ok {
					return fmt.Errorf("config: unknown account queuePolicy %q", value)
				}
			}
			cur := &c.Currencies[ci]
			entry.accounts[ci] = int32(len(cur.Accounts))
			cur.Accounts = append(cur.Accounts, Account{
				Participant: *p.ID, Policy: policy, Balance: *a.Balance, CreditLine: *a.CreditLine,
				UrgentReserve: *a.UrgentReserve, MaxPayment: *a.MaxPayment, DailyCap: *a.DailyCap,
			})
		}
	}
	return nil
}

func parseQueuePolicy(value string) (QueuePolicy, bool) {
	switch value {
	case "fifo":
		return FIFO, true
	case "bypass":
		return Bypass, true
	default:
		return 0, false
	}
}

func compareStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func validID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

func validCurrency(s string) bool {
	return len(s) == 3 && isUpper(s[0]) && isUpper(s[1]) && isUpper(s[2])
}

func isUpper(c byte) bool { return c >= 'A' && c <= 'Z' }
