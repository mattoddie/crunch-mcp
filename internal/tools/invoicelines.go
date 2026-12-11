package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

// Crunch's SalesInvoice lines carry their amounts worked out: rate is the unit price,
// priceExclVat the line's net (quantity × rate), vatAmountCharged and vatAmountDue its
// VAT, and amount its gross. The invoice carries netAmount, vatAmount and grossAmount.
// Crunch saves what it's sent, so lines without these come out as £0: they are worked
// out here, in whole pence, from the unit price, the quantity and the VAT rate's percentage.

// Bounds that keep quantity × unit price within int64 (each product is below 1e18).
const (
	maxQuantityUnits = 1_000_000_000 // 100,000 in ten-thousandths
	maxUnitPence     = 1_000_000_000 // £10,000,000
)

// scaled parses a decimal string (as Money and Quantity hold it) as an integer number
// of 1/10^places units, exactly.
func scaled(s string, places int) (int64, error) {
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" || len(frac) > places {
		return 0, fmt.Errorf("%q has more than %d decimal places", s, places)
	}
	frac += strings.Repeat("0", places-len(frac))
	var n int64
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("%q is not a number", s)
		}
		if n > (math.MaxInt64-9)/10 {
			return 0, fmt.Errorf("%q is too large", s)
		}
		n = n*10 + int64(r-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}

// divRound divides n by d (d > 0), rounding halves away from zero.
func divRound(n, d int64) int64 {
	if n < 0 {
		return -((-n + d/2) / d)
	}
	return (n + d/2) / d
}

// moneyFromPence formats whole pence as an amount in pounds, for example 437500 as 4375.00.
func moneyFromPence(p int64) Money {
	sign := ""
	if p < 0 {
		sign, p = "-", -p
	}
	return Money(fmt.Sprintf("%s%d.%02d", sign, p/100, p%100))
}

// invoiceVATRates returns the percentage of each invoice VAT type, keyed by its lower-case
// display name and name, plus the display names for error messages.
func invoiceVATRates(ctx context.Context, cl *crunch.Client) (map[string]float64, []string, error) {
	var res Obj
	if err := cl.Get(ctx, "/invoices/vat-types", nil, &res); err != nil {
		return nil, nil, fmt.Errorf("looking up the invoice VAT rates: %w", err)
	}
	rates := map[string]float64{}
	var names []string
	for _, v := range crunch.List(res, "vatTypes") {
		pct, ok := crunch.Num(v, "vatPercent")
		if !ok {
			continue
		}
		display := firstNonEmpty(crunch.Str(v, "displayName"), crunch.Str(v, "name"))
		names = append(names, display)
		for _, n := range []string{crunch.Str(v, "displayName"), crunch.Str(v, "name")} {
			if n != "" {
				rates[strings.ToLower(n)] = pct
			}
		}
	}
	sort.Strings(names)
	return rates, names, nil
}

// invoiceLine is one line's amounts, in whole pence.
type invoiceLine struct {
	net, vat int64
}

// line works out a line's net and VAT from its unit price, quantity and VAT percentage.
func (it InvoiceItem) line(pct float64) (invoiceLine, error) {
	qty := string(it.Quantity)
	if qty == "" {
		qty = "1"
	}
	q, err := scaled(qty, 4)
	if err != nil {
		return invoiceLine{}, err
	}
	unit, err := scaled(string(it.PriceExclVAT), 2)
	if err != nil {
		return invoiceLine{}, err
	}
	if q > maxQuantityUnits || q < -maxQuantityUnits || unit > maxUnitPence || unit < -maxUnitPence {
		return invoiceLine{}, fmt.Errorf("line %q: the quantity or price is too large", it.Description)
	}
	net := divRound(q*unit, 10_000)
	// net*pct is a whole number for whole percentages, so halves divide exactly and round away from zero.
	vat := int64(math.Round(float64(net) * pct / 100))
	return invoiceLine{net: net, vat: vat}, nil
}

// invoiceItemsBody builds the invoice lines with their amounts worked out, and the
// invoice's netAmount, vatAmount and grossAmount as the sums of the lines.
func invoiceItemsBody(ctx context.Context, cl *crunch.Client, items []InvoiceItem) ([]Obj, Obj, error) {
	if len(items) == 0 {
		return nil, nil, errors.New("give at least one item")
	}
	rates, names, err := invoiceVATRates(ctx, cl)
	if err != nil {
		return nil, nil, err
	}
	out := make([]Obj, len(items))
	var net, vat int64
	for i, it := range items {
		pct, ok := rates[strings.ToLower(strings.TrimSpace(it.VATRate))]
		if !ok {
			return nil, nil, fmt.Errorf("unknown VAT rate %q for invoices; use one of: %s (see crunch_list_vat_types for=invoices)", it.VATRate, strings.Join(names, ", "))
		}
		l, err := it.line(pct)
		if err != nil {
			return nil, nil, err
		}
		qty := it.Quantity
		if qty == "" {
			qty = "1"
		}
		lineType := it.LineType
		if lineType == "" {
			lineType = "S"
		}
		out[i] = Obj{
			"description":      it.Description,
			"quantity":         qty,
			"rate":             it.PriceExclVAT,
			"priceExclVat":     moneyFromPence(l.net),
			"vatAmountCharged": moneyFromPence(l.vat),
			"vatAmountDue":     moneyFromPence(l.vat),
			"amount":           moneyFromPence(l.net + l.vat),
			"vatRate":          it.VATRate,
			"lineType":         lineType,
		}
		net += l.net
		vat += l.vat
	}
	totals := Obj{"netAmount": moneyFromPence(net), "vatAmount": moneyFromPence(vat), "grossAmount": moneyFromPence(net + vat)}
	return out, totals, nil
}
