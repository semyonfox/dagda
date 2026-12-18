// ADR-0004
package plans

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Subscription struct {
	Agent      string  `json:"agent"`
	Name       string  `json:"name"`
	MonthlyUSD float64 `json:"monthly_usd"`
	// optional YYYY-MM-DD bounds limit charges to days on which the plan was held
	From  string `json:"from,omitempty"`
	Until string `json:"until,omitempty"`
}

type Config struct {
	Subscriptions []Subscription `json:"subscriptions"`
	Payments      []Payment      `json:"payments,omitempty"`
}

type Charge struct {
	Agent string
	Name  string
	USD   float64
	Days  int
}

func Load() (Config, error) {
	path := os.Getenv("DAGDA_PLANS_FILE")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			// no home means no plans file, like the rest of the tool treats it
			return Config{}, nil
		}
		path = filepath.Join(home, ".dagda", "plans.json")
	}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return Config{}, nil
	}
	if err != nil {
		return Config{}, err
	}
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	// Drop entries that carry no usable figure rather than treating them as free.
	out := c.Subscriptions[:0]
	for _, s := range c.Subscriptions {
		if s.MonthlyUSD < 0 || (s.MonthlyUSD > 0 && s.Agent != "") {
			if err := s.validate(); err != nil {
				return Config{}, err
			}
		}
		if s.MonthlyUSD > 0 && s.Agent != "" {
			out = append(out, s)
		}
	}
	c.Subscriptions = out
	return c, nil
}

func (s Subscription) validate() error {
	if s.MonthlyUSD < 0 {
		return fmt.Errorf("subscription %s: monthly_usd must not be negative", subLabel(s))
	}
	if s.From != "" {
		if err := validatePaymentDate(s.From); err != nil {
			return fmt.Errorf("subscription %s: %w", subLabel(s), err)
		}
	}
	if s.Until != "" {
		if err := validatePaymentDate(s.Until); err != nil {
			return fmt.Errorf("subscription %s: %w", subLabel(s), err)
		}
	}
	if s.From != "" && s.Until != "" && s.From > s.Until {
		return fmt.Errorf("subscription %s: from date must not be after until date", subLabel(s))
	}
	return nil
}

func subLabel(s Subscription) string {
	if s.Name != "" {
		return strconv.Quote(s.Name)
	}
	if s.Agent != "" {
		return strconv.Quote(s.Agent)
	}
	return "entry"
}

func (c Config) Empty() bool { return len(c.Subscriptions) == 0 }

func (c Config) ChargesFor(from, to time.Time, agents []string) ([]Charge, error) {
	if c.Empty() || from.IsZero() || to.IsZero() || to.Before(from) {
		return nil, nil
	}
	var out []Charge
	for _, s := range c.Subscriptions {
		if s.MonthlyUSD != 0 {
			if err := s.validate(); err != nil {
				return nil, err
			}
		}
		if len(agents) > 0 && !containsFold(agents, s.Agent) {
			continue
		}
		start, end := from, to
		if s.From != "" {
			d, err := time.ParseInLocation("2006-01-02", s.From, time.Local)
			if err != nil {
				return nil, fmt.Errorf("subscription %s: %w", subLabel(s), err)
			}
			if d.After(start) {
				start = d
			}
		}
		if s.Until != "" {
			d, err := time.ParseInLocation("2006-01-02", s.Until, time.Local)
			if err != nil {
				return nil, fmt.Errorf("subscription %s: %w", subLabel(s), err)
			}
			if d.Before(end) {
				end = d
			}
		}
		if end.Before(start) {
			continue
		}
		usd, days := prorate(s.MonthlyUSD, start, end)
		if usd <= 0 {
			continue
		}
		name := s.Name
		if name == "" {
			name = s.Agent
		}
		out = append(out, Charge{Agent: s.Agent, Name: name, USD: usd, Days: days})
	}
	return out, nil
}

func prorate(monthly float64, from, to time.Time) (float64, int) {
	d := time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.Local)
	last := time.Date(to.Year(), to.Month(), to.Day(), 0, 0, 0, 0, time.Local)
	var total float64
	var days int
	for !d.After(last) {
		total += monthly / float64(daysInMonth(d))
		days++
		d = d.AddDate(0, 0, 1)
	}
	return total, days
}

func daysInMonth(t time.Time) int {
	return time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.Local).Day()
}

func Total(charges []Charge) float64 {
	var v float64
	for _, c := range charges {
		v += c.USD
	}
	return v
}

func containsFold(list []string, v string) bool {
	return slices.ContainsFunc(list, func(x string) bool { return strings.EqualFold(x, v) })
}
