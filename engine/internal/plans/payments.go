package plans

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

type Payment struct {
	ID          string `json:"id"`
	Provider    string `json:"provider"`
	Agent       string `json:"agent,omitempty"`
	Date        string `json:"date"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
	Description string `json:"description,omitempty"`
	Source      string `json:"source,omitempty"`
}

func (p *Payment) UnmarshalJSON(data []byte) error {
	type fields Payment
	decoded := struct {
		fields
		AmountMinor *int64 `json:"amount_minor"`
	}{}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	if decoded.AmountMinor == nil {
		return fmt.Errorf("payment %q: amount_minor is required", decoded.ID)
	}
	*p = Payment(decoded.fields)
	p.AmountMinor = *decoded.AmountMinor
	return nil
}

type PaymentSummary struct {
	From              string                 `json:"from,omitempty"`
	To                string                 `json:"to,omitempty"`
	Totals            []PaymentCurrencyTotal `json:"totals"`
	ByProvider        []PaymentProviderTotal `json:"by_provider"`
	DuplicatesDropped int                    `json:"duplicates_dropped,omitempty"`
}

type PaymentCurrencyTotal struct {
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
	Payments    int    `json:"payments"`
}

type PaymentProviderTotal struct {
	Provider    string `json:"provider"`
	Currency    string `json:"currency"`
	AmountMinor int64  `json:"amount_minor"`
	Payments    int    `json:"payments"`
}

// SummarizePayments groups recorded charges and refunds without currency conversion.
func SummarizePayments(payments []Payment, from, to string, agents []string) (PaymentSummary, error) {
	for _, bound := range []struct{ name, date string }{{"from", from}, {"to", to}} {
		if bound.date != "" {
			if err := validatePaymentDate(bound.date); err != nil {
				return PaymentSummary{}, fmt.Errorf("payment %s: %w", bound.name, err)
			}
		}
	}
	if from != "" && to != "" && from > to {
		return PaymentSummary{}, fmt.Errorf("payment from date must not be after to date")
	}

	summary := PaymentSummary{
		From:       from,
		To:         to,
		Totals:     []PaymentCurrencyTotal{},
		ByProvider: []PaymentProviderTotal{},
	}
	seen := make(map[string]Payment, len(payments))
	unique := make([]Payment, 0, len(payments))
	// validate the full ledger before filtering so an invalid entry cannot disappear from a report
	for i, payment := range payments {
		if strings.TrimSpace(payment.ID) == "" {
			return PaymentSummary{}, fmt.Errorf("payment %d: id is required", i+1)
		}
		if strings.TrimSpace(payment.Provider) == "" {
			return PaymentSummary{}, fmt.Errorf("payment %q: provider is required", payment.ID)
		}
		if err := validatePaymentDate(payment.Date); err != nil {
			return PaymentSummary{}, fmt.Errorf("payment %q: %w", payment.ID, err)
		}
		switch payment.Currency {
		case "EUR", "USD", "GBP":
		default:
			return PaymentSummary{}, fmt.Errorf("payment %q: unsupported currency %q", payment.ID, payment.Currency)
		}
		if previous, exists := seen[payment.ID]; exists {
			if previous != payment {
				return PaymentSummary{}, fmt.Errorf("payment %q: conflicting duplicate id", payment.ID)
			}
			summary.DuplicatesDropped++
			continue
		}
		seen[payment.ID] = payment
		unique = append(unique, payment)
	}

	totals := make(map[string]PaymentCurrencyTotal)
	type providerCurrency struct{ provider, currency string }
	providers := make(map[providerCurrency]PaymentProviderTotal)
	for _, payment := range unique {
		// dates are already local calendar days, with no time of day to convert
		if (from != "" && payment.Date < from) || (to != "" && payment.Date > to) {
			continue
		}
		if len(agents) > 0 && (payment.Agent == "" || !containsFold(agents, payment.Agent)) {
			continue
		}
		total := totals[payment.Currency]
		amount, err := addPaymentAmount(total.AmountMinor, payment.AmountMinor)
		if err != nil {
			return PaymentSummary{}, fmt.Errorf("payment %q: %s total: %w", payment.ID, payment.Currency, err)
		}
		total.Currency = payment.Currency
		total.AmountMinor = amount
		total.Payments++
		totals[payment.Currency] = total

		key := providerCurrency{payment.Provider, payment.Currency}
		provider := providers[key]
		amount, err = addPaymentAmount(provider.AmountMinor, payment.AmountMinor)
		if err != nil {
			return PaymentSummary{}, fmt.Errorf("payment %q: provider %q %s total: %w", payment.ID, payment.Provider, payment.Currency, err)
		}
		provider.Provider = payment.Provider
		provider.Currency = payment.Currency
		provider.AmountMinor = amount
		provider.Payments++
		providers[key] = provider
	}
	for _, total := range totals {
		summary.Totals = append(summary.Totals, total)
	}
	for _, provider := range providers {
		summary.ByProvider = append(summary.ByProvider, provider)
	}
	sort.Slice(summary.Totals, func(i, j int) bool {
		return summary.Totals[i].Currency < summary.Totals[j].Currency
	})
	sort.Slice(summary.ByProvider, func(i, j int) bool {
		if summary.ByProvider[i].Provider != summary.ByProvider[j].Provider {
			return summary.ByProvider[i].Provider < summary.ByProvider[j].Provider
		}
		return summary.ByProvider[i].Currency < summary.ByProvider[j].Currency
	})
	return summary, nil
}

func validatePaymentDate(date string) error {
	parsed, err := time.Parse("2006-01-02", date)
	if err != nil || parsed.Format("2006-01-02") != date {
		return fmt.Errorf("invalid date %q, expected YYYY-MM-DD", date)
	}
	return nil
}

func addPaymentAmount(total, amount int64) (int64, error) {
	if (amount > 0 && total > math.MaxInt64-amount) || (amount < 0 && total < math.MinInt64-amount) {
		return 0, fmt.Errorf("amount_minor overflow")
	}
	return total + amount, nil
}
