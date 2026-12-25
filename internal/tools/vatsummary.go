package tools

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

type vatSummaryArgs struct {
	StartDate Date `json:"from" jsonschema:"First day of the period (YYYY-MM-DD), for example the start of a VAT quarter"`
	EndDate   Date `json:"to" jsonschema:"Last day of the period (YYYY-MM-DD)"`
}

// maxVATInvoices caps how many invoices one VAT summary fetches in full (one request each).
const maxVATInvoices = 2000

const vatSummaryNote = "Built from the lines of the sales invoices (by issue date, drafts left out) and expenses (by expense date) recorded in Crunch. It is not a VAT return: " +
	"on the Flat Rate Scheme VAT due is a percentage of turnover, on cash accounting it follows payment dates, and credit notes are not deducted here (see credit_notes)."

// vatTotals adds up net, VAT and gross by VAT type, in whole pence.
type vatTotals struct {
	types map[string]*vatLine
}

type vatLine struct {
	net, vat, gross int64
	lines           int
}

func newVATTotals() *vatTotals { return &vatTotals{types: map[string]*vatLine{}} }

func (t *vatTotals) add(vatType string, net, vat, gross int64) {
	if vatType == "" {
		vatType = "(none)"
	}
	l := t.types[vatType]
	if l == nil {
		l = &vatLine{}
		t.types[vatType] = l
	}
	l.net += net
	l.vat += vat
	l.gross += gross
	l.lines++
}

func (t *vatTotals) result(countKey string, count int) Obj {
	names := make([]string, 0, len(t.types))
	for n := range t.types {
		names = append(names, n)
	}
	sort.Strings(names)
	var total vatLine
	rows := []Obj{}
	for _, n := range names {
		l := t.types[n]
		total.net += l.net
		total.vat += l.vat
		total.gross += l.gross
		rows = append(rows, Obj{"vat_type": n, "net": poundsFromPence(l.net), "vat": poundsFromPence(l.vat), "gross": poundsFromPence(l.gross), "lines": l.lines})
	}
	return Obj{countKey: count, "by_vat_type": rows, "total": Obj{"net": poundsFromPence(total.net), "vat": poundsFromPence(total.vat), "gross": poundsFromPence(total.gross)}, "vat_pence": total.vat}
}

// vatPeriod is a period's sales and purchases in one currency.
type vatPeriod struct {
	sales, purchases             *vatTotals
	invoices, expenses           int
	salesCredits, expenseCredits int64
}

func newVATPeriod() *vatPeriod {
	return &vatPeriod{sales: newVATTotals(), purchases: newVATTotals()}
}

func (p *vatPeriod) result() Obj {
	s, e := p.sales.result("invoices", p.invoices), p.purchases.result("expenses", p.expenses)
	diff := s["vat_pence"].(int64) - e["vat_pence"].(int64)
	delete(s, "vat_pence")
	delete(e, "vat_pence")
	out := Obj{"sales": s, "purchases": e, "vat_on_sales_minus_purchases": poundsFromPence(diff)}
	if p.salesCredits != 0 || p.expenseCredits != 0 {
		out["credit_notes"] = Obj{"sales_gross": poundsFromPence(p.salesCredits), "purchases_gross": poundsFromPence(p.expenseCredits)}
	}
	return out
}

// addInvoiceLines adds a sales invoice's lines. Each line's net is its priceExclVat (Crunch's
// line net, quantity × rate; worked out from rate when missing) and its VAT is vatAmountCharged. When the lines don't add up to the invoice's own
// net and VAT (for example a line without vatAmountCharged), an invoice with one VAT rate is
// counted from its totals instead, and one with several rates is reported for checking.
func addInvoiceLines(t *vatTotals, inv Obj) (ok bool) {
	items := crunch.List(inv, "items")
	invNet, _ := amountPence(inv, "netAmount")
	invVAT, _ := amountPence(inv, "vatAmount")
	type line struct {
		rate     string
		net, vat int64
	}
	var lines []line
	var sumNet, sumVAT int64
	rates := map[string]bool{}
	for _, it := range items {
		net, hasNet := amountPence(it, "priceExclVat")
		if !hasNet {
			rate, _ := crunch.Num(it, "rate")
			qty, hasQty := crunch.Num(it, "quantity")
			if !hasQty {
				qty = 1
			}
			net = pence(rate * qty)
		}
		vat, _ := amountPence(it, "vatAmountCharged")
		l := line{crunch.Str(it, "vatRate"), net, vat}
		lines = append(lines, l)
		sumNet += l.net
		sumVAT += l.vat
		rates[l.rate] = true
	}
	switch {
	case len(lines) > 0 && sumNet == invNet && sumVAT == invVAT:
		for _, l := range lines {
			t.add(l.rate, l.net, l.vat, l.net+l.vat)
		}
		return true
	case len(rates) <= 1:
		rate := ""
		for r := range rates {
			rate = r
		}
		t.add(rate, invNet, invVAT, invNet+invVAT)
		return true
	}
	for _, l := range lines {
		t.add(l.rate, l.net, l.vat, l.net+l.vat)
	}
	return false
}

func registerVATSummary(c *Context) {
	cl := c.Client

	add(c, Def{
		Toolset: "reports", Name: "crunch_get_vat_summary", Title: "VAT summary",
		Description: "Net, VAT and gross by VAT type for a period, for sales (issued invoices by issue date) and purchases (expenses by expense date), with VAT on sales minus VAT on purchases. Totals are in GBP, with any other currency kept apart in other_currencies. " +
			"Use it to sense-check a VAT return; it is not one (Crunch's API has no VAT returns, and the Flat Rate Scheme and cash accounting work VAT out differently). Reads each invoice in the period, so long periods take a while.",
	}, func(ctx context.Context, a vatSummaryArgs) (any, error) {
		if a.EndDate < a.StartDate {
			return nil, errors.New("to must not be before from")
		}
		invoices, truncInv, err := allPages(ctx, cl, "/invoices", nil, "issuedDate,desc")
		if err != nil {
			return nil, err
		}
		// Sterling's totals are under "".
		currencies := map[string]*vatPeriod{"": newVATPeriod()}
		period := func(currency string) *vatPeriod {
			if currencies[currency] == nil {
				currencies[currency] = newVATPeriod()
			}
			return currencies[currency]
		}
		var ids []any
		var periods []*vatPeriod // of each of ids
		for _, inv := range invoices {
			d := crunch.Str(inv, "issuedDate")
			if d < a.StartDate || d > a.EndDate || strings.EqualFold(crunch.Str(inv, "status"), "DRAFT") {
				continue
			}
			p := period(crunch.Currency(inv))
			ids, periods = append(ids, crunch.ID(inv, "id")), append(periods, p)
			credits, _ := amountPence(inv, "totalCreditsAmount")
			p.salesCredits += credits
			p.invoices++
		}
		if len(ids) > maxVATInvoices {
			return nil, fmt.Errorf("the period has %d invoices, more than the %d this summary reads one by one; use a shorter period", len(ids), maxVATInvoices)
		}
		full, err := fetchEach(ctx, cl, ids)
		if err != nil {
			return nil, err
		}
		var check []any
		for i, inv := range full {
			if !addInvoiceLines(periods[i].sales, inv) {
				check = append(check, ids[i])
			}
		}

		expenses, truncExp, err := allPages(ctx, cl, "/expenses", crunch.Query{"startDate": a.StartDate, "endDate": a.EndDate}, "date,asc")
		if err != nil {
			return nil, err
		}
		for _, e := range expenses {
			if d := crunch.Str(e, "postingDate"); d < a.StartDate || d > a.EndDate {
				continue
			}
			p := period(crunch.Currency(e))
			p.expenses++
			credits, _ := amountPence(e, "totalCreditsAmount")
			p.expenseCredits += credits
			for _, l := range crunch.List(e, "expenseLineItems") {
				gross, _ := amountPence(l, "amount", "grossAmount")
				vat, _ := amountPence(l, "amount", "vatAmount")
				net, hasNet := amountPence(l, "amount", "netAmount")
				if !hasNet {
					net = gross - vat
				}
				p.purchases.add(crunch.Str(l, "vatType"), net, vat, gross)
			}
		}

		out := currencies[""].result()
		out["from"], out["to"], out["note"] = a.StartDate, a.EndDate, vatSummaryNote
		other := Obj{}
		for currency, p := range currencies {
			if currency != "" {
				other[currency] = p.result()
			}
		}
		if len(other) > 0 {
			out["other_currencies"] = other
		}
		if check != nil {
			out["check_invoices"] = Obj{"ids": check, "note": "These invoices have several VAT rates and their lines don't add up to the invoice's net and VAT, so their split by VAT type may be off. Check them with crunch_get_invoice."}
		}
		if truncInv || truncExp {
			out["warning"] = "Crunch returned more than 10000 invoices or expenses; only the first 10000 were read, so the totals may be incomplete."
		}
		return out, nil
	})
}

// fetchEach gets the invoices with the given ids, a few at a time.
func fetchEach(ctx context.Context, cl *crunch.Client, ids []any) ([]Obj, error) {
	out := make([]Obj, len(ids))
	errs := make([]error, len(ids))
	sem := make(chan struct{}, 8)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			errs[i] = cl.Get(ctx, fmt.Sprintf("/invoices/%v", id), nil, &out[i])
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
