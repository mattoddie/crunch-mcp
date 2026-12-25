package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch/crunchtest"
)

const invoiceFixture = `{
  "id": 500, "status": "ISSUED", "issuedDate": "2026-09-05", "dueDate": "2026-10-03", "currency": "POUND_STERLING",
  "customer": {"id": 42, "name": "Example Customer Ltd", "email": "accounts@example.com"},
  "netAmount": 100, "vatAmount": 20, "grossAmount": 120, "outstandingBalance": 120, "lineItemType": "SIMPLE",
  "items": [{"id": 1, "description": "Consulting", "priceExclVat": 100, "quantity": 1, "vatRate": "Standard"}],
  "payments": [{"id": 600, "amount": 20, "date": "2026-09-10", "reconciled": true, "paymentTarget": {"paymentMethod": {"paymentMethodName": "EFT"}}}],
  "attachments": [{"id": 0, "fileName": "timesheet.pdf"}],
  "bankAccount": {"id": 11, "displayableName": "Business"}, "deletable": false
}`

func TestCreateInvoiceBody(t *testing.T) {
	env := newEnv(t)
	res := env.obj("crunch_create_invoice", map[string]any{
		"client_id": 42, "issued_date": "2026-09-05", "bank_account_id": 11, "payment_terms_days": 28, "note": "Thanks!",
		"items": []any{map[string]any{"description": "Consulting services", "price_excl_vat": "100.00", "vat_rate": "Outside the Scope"}},
	})
	want := `{"attachments":[],"bankAccount":{"id":11},"currency":"POUND_STERLING","customer":{"id":42},"grossAmount":100.00,"issuedDate":"2026-09-05",` +
		`"items":[{"amount":100.00,"description":"Consulting services","lineType":"S","priceExclVat":100.00,"quantity":1,"rate":100.00,` +
		`"vatAmountCharged":0.00,"vatAmountDue":0.00,"vatRate":"Outside the Scope"}],` +
		`"lineItemType":"SIMPLE","netAmount":100.00,"note":{"text":"Thanks!"},"payment":{"paymentTerms":{"days":28}},"vatAmount":0.00}`
	if got := asJSON(t, env.mock.Last("POST").Body); got != want {
		t.Errorf("body:\n got %s\nwant %s", got, want)
	}
	if num(res["id"]) != 9001 {
		t.Errorf("result: %v", res)
	}
	if msg := env.callErr("crunch_create_invoice", map[string]any{"client_id": 42, "issued_date": "2026-09-05", "items": []any{}}); !strings.Contains(msg, "at least one item") {
		t.Errorf("no items: %s", msg)
	}
}

// Crunch's lines carry rate (unit price), priceExclVat (line net = quantity × rate), the
// line's VAT and gross, and the invoice its totals; without them it saves £0 amounts.
func TestInvoiceLineAmounts(t *testing.T) {
	items := []any{
		map[string]any{"description": "Consultancy", "price_excl_vat": 875, "quantity": 5, "vat_rate": "Standard"},
		map[string]any{"description": "Office space", "price_excl_vat": "45.00", "vat_rate": "standard"},
	}
	wantItems := `[{"amount":5250.00,"description":"Consultancy","lineType":"S","priceExclVat":4375.00,"quantity":5,"rate":875,` +
		`"vatAmountCharged":875.00,"vatAmountDue":875.00,"vatRate":"Standard"},` +
		`{"amount":54.00,"description":"Office space","lineType":"S","priceExclVat":45.00,"quantity":1,"rate":45.00,` +
		`"vatAmountCharged":9.00,"vatAmountDue":9.00,"vatRate":"standard"}]`
	check := func(name string, body Obj) {
		t.Helper()
		if got := asJSON(t, body["items"]); got != wantItems {
			t.Errorf("%s items:\n got %s\nwant %s", name, got, wantItems)
		}
		if got := asJSON(t, []any{body["netAmount"], body["vatAmount"], body["grossAmount"]}); got != `[4420.00,884.00,5304.00]` {
			t.Errorf("%s totals: %s", name, got)
		}
	}

	env := newEnv(t)
	env.call("crunch_create_invoice", map[string]any{"client_id": 42, "issued_date": "2026-12-04", "due_date": "2027-01-03", "items": items})
	check("create", env.mock.Last("POST").Body.(Obj))
	if due := env.mock.Last("POST").Body.(Obj)["dueDate"]; due != "2027-01-03" {
		t.Errorf("dueDate not sent: %v", due)
	}

	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "items": items})
	check("update", env.mock.Last("PUT").Body.(Obj))

	// One line alone: 5 × £875 at 20% is 4375 net, 875 VAT, 5250 gross.
	env.call("crunch_create_invoice", map[string]any{"client_id": 42, "issued_date": "2026-12-04", "items": items[:1]})
	body := env.mock.Last("POST").Body.(Obj)
	if got := asJSON(t, []any{body["netAmount"], body["vatAmount"], body["grossAmount"]}); got != `[4375.00,875.00,5250.00]` {
		t.Errorf("single line totals: %s", got)
	}

	msg := env.callErr("crunch_create_invoice", map[string]any{"client_id": 42, "issued_date": "2026-12-04",
		"items": []any{map[string]any{"description": "x", "price_excl_vat": 1, "vat_rate": "STANDARD_RATE"}}})
	if !strings.Contains(msg, `unknown VAT rate "STANDARD_RATE"`) || !strings.Contains(msg, "Outside the Scope") {
		t.Errorf("unknown rate: %s", msg)
	}
}

func TestInvoiceLineRounding(t *testing.T) {
	for _, c := range []struct {
		price, qty string
		pct        float64
		net, vat   int64
	}{
		{"0.10", "0.3333", 20, 3, 1},             // 3.333p net, 0.6p VAT
		{"0.25", "0.5", 20, 13, 3},               // 12.5p rounds up, 2.6p VAT
		{"-0.25", "0.5", 20, -13, -3},            // halves round away from zero
		{"12.50", "1", 5, 1250, 63},              // 62.5p VAT rounds up
		{"999.99", "1.5", 20, 150000 - 1, 30000}, // 1499.985 -> 1499.99, VAT 299.998 -> 300.00
	} {
		l, err := InvoiceItem{PriceExclVAT: Money(c.price), Quantity: Quantity(c.qty)}.line(c.pct)
		if err != nil || l.net != c.net || l.vat != c.vat {
			t.Errorf("%s × %s at %v%%: got %+v %v, want net %d vat %d", c.price, c.qty, c.pct, l, err, c.net, c.vat)
		}
	}
	if _, err := (InvoiceItem{PriceExclVAT: "20000000", Quantity: "1"}).line(20); err == nil {
		t.Error("huge price accepted")
	}
}

func TestInvoicePayments(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.call("crunch_add_invoice_payment", map[string]any{"invoice_id": 500, "date": "2026-09-30", "amount": "100.00"})
	body := env.mock.Last("PUT").Body.(Obj)
	payments := body["payments"].([]any)
	if len(payments) != 2 || asJSON(t, payments[1]) != `{"amount":100.00,"date":"2026-09-30","paymentTarget":{"bankAccount":{"id":11},"paymentMethod":{"paymentMethodName":"EFT"}}}` {
		t.Errorf("payments: %s", asJSON(t, payments))
	}
	if len(body["attachments"].([]any)) != 1 || len(body["items"].([]any)) != 1 {
		t.Error("existing attachments and items must be sent back")
	}
	if msg := env.callErr("crunch_remove_invoice_payment", map[string]any{"invoice_id": 500, "payment_id": 600, "confirm": true}); !strings.Contains(msg, "reconciled") {
		t.Errorf("reconciled payment removal: %s", msg)
	}
}

func TestIssueAndEmailInvoice(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("POST", "/invoices/500/issue", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	if res := env.obj("crunch_issue_invoice", map[string]any{"invoice_id": 500, "confirm": true}); res["status"] != "ISSUED" {
		t.Errorf("issue: %v", res)
	}
	res := env.obj("crunch_email_invoice", map[string]any{"invoice_id": 500, "subject": "Invoice", "include_attachments": true})
	post := env.mock.Last("POST")
	if post.Path != "/invoices/500/email" || post.Query.Get("attachments") != "true" || asJSON(t, post.Body) != `{"emailAddresses":["accounts@example.com"],"subject":"Invoice"}` {
		t.Errorf("email request: %s %v %s", post.Path, post.Query, asJSON(t, post.Body))
	}
	if asJSON(t, res["sent_to"]) != `["accounts@example.com"]` {
		t.Errorf("result: %v", res)
	}
}

func TestListInvoicesByStatusAndTotals(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices", crunchtest.JSON(Obj{"content": []any{
		Obj{"id": 1, "invoiceNumber": "INV-1", "status": "PAID", "grossAmount": 10},
		Obj{"id": 2, "invoiceNumber": "INV-2", "status": "ISSUED", "grossAmount": 20, "outstandingBalance": 20, "customerName": "Acme"},
	}, "last": true, "totalElements": 2}))
	res := env.obj("crunch_list_invoices", map[string]any{"status": "issued", "client_id": 42})
	items := res["items"].([]any)
	if len(items) != 1 || items[0].(Obj)["number"] != "INV-2" || env.mock.Last("GET").Query.Get("clientId") != "42" {
		t.Errorf("filtered: %v", res)
	}

	env.mock.On("GET", "/invoices/sales-invoice-totals", crunchtest.JSON(Obj{"salesTotal": 1000, "outstandingTotal": 250}))
	env.mock.On("GET", "/invoices/filtered-totals", crunchtest.JSON(Obj{"invoicedSum": 300, "owedToYouSum": 100}))
	if tot := env.obj("crunch_get_invoice_totals", nil); num(tot["outstanding"]) != 250 {
		t.Errorf("totals: %v", tot)
	}
	tot := env.obj("crunch_get_invoice_totals", map[string]any{"issued_from": "2026-04-01", "issued_to": "2027-03-31"})
	if q := env.mock.Last("GET").Query; q.Get("issuedDateStart") != "2026-04-01" || q.Get("issuedDateEnd") != "2027-03-31" || num(tot["owed_to_you"]) != 100 {
		t.Errorf("filtered totals: %v %v", q, tot)
	}
}

func TestDownloadInvoicePDF(t *testing.T) {
	dir := filesDir(t)
	o := config.AllTools()
	o.FilesDir = dir
	env := newEnv(t, o)
	env.mock.On("GET", "/invoices/500/pdf", func(crunchtest.Request, []string) (int, any) { return 200, []byte("%PDF-1.7 fake") })
	res := env.raw("crunch_download_invoice_pdf", map[string]any{"invoice_id": 500, "save_to": dir})
	if res.IsError {
		t.Fatal(text(res))
	}
	r, ok := res.Content[1].(*mcp.EmbeddedResource)
	if !ok || r.Resource.MIMEType != "application/pdf" || string(r.Resource.Blob) != "%PDF-1.7 fake" || r.Resource.URI != "crunch://invoices/500/pdf" {
		t.Errorf("resource: %#v", res.Content[1])
	}
	if b, err := os.ReadFile(filepath.Join(dir, "invoice-500.pdf")); err != nil || string(b) != "%PDF-1.7 fake" {
		t.Errorf("saved file: %v", err)
	}
	// Never overwrites.
	if msg := env.callErr("crunch_download_invoice_pdf", map[string]any{"invoice_id": 500, "save_to": dir}); !strings.Contains(msg, "already exists") {
		t.Errorf("overwrite: %s", msg)
	}
}

func TestInvoiceAttachmentLimit(t *testing.T) {
	env := newEnv(t)
	inv := jsonObj(t, invoiceFixture)
	inv["attachments"] = []any{Obj{"id": 0}, Obj{"id": 1}, Obj{"id": 2}, Obj{"id": 3}, Obj{"id": 4}}
	env.mock.On("GET", "/invoices/500", crunchtest.JSON(inv))
	msg := env.callErr("crunch_add_invoice_attachment", map[string]any{"invoice_id": 500, "attachments": []any{map[string]any{"filename": "a.txt", "content_base64": "YQ=="}}})
	if !strings.Contains(msg, "at most 5") {
		t.Errorf("limit: %s", msg)
	}
}

// Crunch has no idempotency key, so a repeated payment is refused unless allow_duplicate is set.
func TestAddPaymentRefusesDuplicates(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", crunchtest.JSON(jsonObj(t, invoiceFixture)))
	env.mock.On("GET", "/expenses/77", crunchtest.JSON(jsonObj(t, expenseFixture)))
	for _, c := range []struct {
		tool, id string
		record   int
		date     string
		amount   any
		want     string
	}{
		{"crunch_add_invoice_payment", "invoice_id", 500, "2026-09-10", "20.00", "payment 600"},
		{"crunch_add_expense_payment", "expense_id", 77, "2026-09-14", 50, "payment 300"},
	} {
		args := func(extra Obj) map[string]any {
			return deepMerge(Obj{c.id: c.record, "date": c.date, "amount": c.amount}, extra)
		}
		sent := len(env.writesSent())
		for _, same := range []Obj{nil, {"payment_method": "eft"}, {"dry_run": true}} {
			if msg := env.callErr(c.tool, args(same)); !strings.Contains(msg, c.want) || !strings.Contains(msg, "allow_duplicate=true") {
				t.Errorf("%s %v: %s", c.tool, same, msg)
			}
		}
		if n := len(env.writesSent()); n != sent {
			t.Fatalf("%s: a duplicate was sent", c.tool)
		}
		// Another date, amount or method, or allow_duplicate, goes through.
		for _, other := range []Obj{{"date": "2026-09-11"}, {"amount": "20.01"}, {"payment_method": "CASH"}, {"allow_duplicate": true}} {
			env.call(c.tool, args(other))
		}
		if n := len(env.writesSent()); n != sent+4 {
			t.Errorf("%s: sent %d payments, want 4", c.tool, n-sent)
		}
	}
}

func TestListInvoicesByStatusIgnoresPage(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices", func(r crunchtest.Request, _ []string) (int, any) {
		if r.Query.Get("page") == "0" {
			return 200, Obj{"content": []any{Obj{"id": 1, "status": "ISSUED"}, Obj{"id": 2, "status": "ISSUED"}}, "totalElements": 3, "last": false}
		}
		return 200, Obj{"content": []any{Obj{"id": 3, "status": "ISSUED"}}, "totalElements": 3, "last": true}
	})
	for _, args := range []map[string]any{{"status": "ISSUED", "page": 1}, {"all": true, "page": 1}} {
		if res := env.obj("crunch_list_invoices", args); num(res["total"]) != 3 || num(res["returned"]) != 3 {
			t.Errorf("%v: %v", args, res)
		}
	}
}

func TestInvoiceSummaryShowsCurrencyNumberAndReminders(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/501", crunchtest.JSON(Obj{"id": 501, "invoiceNumber": "INV-2", "status": "ISSUED", "currency": "EUR", "grossAmount": 300,
		"payment": Obj{"paymentTerms": Obj{"sendReminders": true}}}))
	if res := env.obj("crunch_get_invoice", map[string]any{"invoice_id": 501}); res["currency"] != "EUR" || res["number"] != "INV-2" || res["send_reminders"] != true {
		t.Errorf("summary: %v", res)
	}
	env.mock.On("GET", "/invoices/502", crunchtest.JSON(Obj{"id": 502, "payment": Obj{"paymentTerms": Obj{"sendReminders": nil}}}))
	if res := env.obj("crunch_get_invoice", map[string]any{"invoice_id": 502}); res["send_reminders"] != nil {
		t.Errorf("reminders unset: %v", res)
	}
	env.mock.On("GET", "/invoices/500", crunchtest.JSON(jsonObj(t, invoiceFixture)))
	if res := env.obj("crunch_get_invoice", map[string]any{"invoice_id": 500}); res["currency"] != nil || res["send_reminders"] != nil {
		t.Errorf("sterling, no reminders: %v", res)
	}
}

func TestIssueInvoiceReturnsItsNumber(t *testing.T) {
	env := newEnv(t)
	issue := func() Obj { return env.obj("crunch_issue_invoice", map[string]any{"invoice_id": 500, "confirm": true}) }
	issued := Obj{"id": 500, "status": "ISSUED"}
	env.mock.On("POST", "/invoices/500/issue", crunchtest.JSON(issued))
	if res := issue(); res["status"] != "ISSUED" || res["number"] != nil { // no number anywhere: still a success
		t.Errorf("without a number: %v", res)
	}
	env.mock.On("GET", "/invoices/500/state", crunchtest.JSON(Obj{"id": 500, "invoiceNumber": "INV-0045"}))
	if res := issue(); res["number"] != "INV-0045" || res["warning"] != nil {
		t.Errorf("number from the state: %v", res)
	}
	env.mock.On("POST", "/invoices/500/issue", crunchtest.JSON(Obj{"id": 500, "status": "ISSUED", "invoiceNumber": "INV-0046", "payment": Obj{"paymentTerms": Obj{"sendReminders": true}}}))
	if res := issue(); res["number"] != "INV-0046" || !strings.Contains(asJSON(t, res["warning"]), "reminders are on") {
		t.Errorf("number and reminders: %v", res)
	}
}
