package tools

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch/crunchtest"
)

var draftInvoice = Obj{
	"id": 500, "status": "DRAFT", "customer": Obj{"id": 4, "name": "Example Customer Ltd"},
	"grossAmount": 1200, "currency": "POUND_STERLING", "issuedDate": "2026-12-18", // no dueDate: Crunch sets it on issue
	"payments": []any{Obj{"id": 3, "date": "2026-12-20", "amount": 100}},
}

func TestIssueInvoiceAsksWithDetails(t *testing.T) {
	for _, tc := range []struct {
		answer *mcp.ElicitResult
		issued bool
	}{{accept(true), true}, {&mcp.ElicitResult{Action: "decline"}, false}} {
		var asked []string
		env := newEnvAnswering(t, tc.answer, &asked)
		env.mock.On("GET", "/invoices/500", crunchtest.JSON(draftInvoice))
		env.mock.On("POST", "/invoices/500/issue", crunchtest.JSON(Obj{"id": 500, "status": "ISSUED"}))
		res := env.raw("crunch_issue_invoice", map[string]any{"invoice_id": 500})
		if res.IsError {
			t.Fatalf("error: %v", res.Content)
		}
		if len(asked) != 1 || !strings.Contains(asked[0], "Example Customer Ltd") || !strings.Contains(asked[0], "1200.00") {
			t.Fatalf("question %q", asked)
		}
		if got := env.mock.Last("POST") != nil; got != tc.issued {
			t.Fatalf("%s: issued = %v", tc.answer.Action, got)
		}
	}
}

func TestIssueInvoiceUnknownID(t *testing.T) {
	var asked []string
	env := newEnvAnswering(t, accept(true), &asked)
	res := env.raw("crunch_issue_invoice", map[string]any{"invoice_id": 999})
	if !res.IsError {
		t.Fatal("unknown invoice: want an error")
	}
	if len(asked) != 0 || env.mock.Last("POST") != nil {
		t.Fatalf("asked %q, posted %v", asked, env.mock.Last("POST"))
	}
}

func TestDeleteToolsAsk(t *testing.T) {
	expense := Obj{"id": 600, "postingDate": "2026-12-01", "supplier": Obj{"companyName": "Example Supplies"}, "amount": Obj{"grossAmount": 42.5},
		"supplierPayments": []any{Obj{"id": 4, "date": "2026-12-02", "amount": 42.5}}}
	for _, tc := range []struct {
		tool, get string
		record    Obj
		args      map[string]any
		method    string // the request that changes something
		want      string // in the question
	}{
		{"crunch_delete_invoice", "/invoices/500", draftInvoice, map[string]any{"invoice_id": 500}, "DELETE", "Example Customer Ltd"},
		{"crunch_remove_invoice_payment", "/invoices/500", draftInvoice, map[string]any{"invoice_id": 500, "payment_id": 3}, "PUT", "100.00"},
		{"crunch_delete_expense", "/expenses/600", expense, map[string]any{"expense_id": 600}, "DELETE", "Example Supplies"},
		{"crunch_remove_expense_payment", "/expenses/600", expense, map[string]any{"expense_id": 600, "payment_id": 4}, "PUT", "42.50"},
		{"crunch_delete_client", "/clients/4", Obj{"id": 4, "name": "Example Customer Ltd"}, map[string]any{"client_id": 4}, "DELETE", "Example Customer Ltd"},
		{"crunch_delete_supplier", "/expenses/suppliers/5", Obj{"id": 5, "companyName": "Example Supplies"}, map[string]any{"supplier_id": 5}, "DELETE", "Example Supplies"},
		{"crunch_delete_bank_account", "/banking/bank-accounts/6", Obj{"id": 6, "displayName": "Example Current"}, map[string]any{"bank_account_id": 6}, "DELETE", "Example Current"},
		{"crunch_delete_credit_card", "/banking/credit-cards/7", Obj{"id": 7, "displayName": "Example Card"}, map[string]any{"credit_card_id": 7}, "DELETE", "Example Card"},
		{"crunch_delete_recurring_expense", "/expenses/recurring-expenses/8", Obj{"id": 8, "supplier": Obj{"companyName": "Example Supplies"}}, map[string]any{"recurring_expense_id": 8}, "DELETE", "Example Supplies"},
	} {
		t.Run(tc.tool, func(t *testing.T) {
			for _, answer := range []*mcp.ElicitResult{{Action: "decline"}, accept(true)} {
				var asked []string
				env := newEnvAnswering(t, answer, &asked)
				env.mock.On("GET", tc.get, crunchtest.JSON(tc.record))
				env.mock.On("PUT", tc.get, crunchtest.JSON(tc.record))
				res := env.raw(tc.tool, tc.args)
				if res.IsError {
					t.Fatalf("%s: error: %v", answer.Action, res.Content[0].(*mcp.TextContent).Text)
				}
				if len(asked) != 1 || !strings.Contains(asked[0], tc.want) {
					t.Fatalf("question %q, want it to mention %q", asked, tc.want)
				}
				changes := 0
				for _, r := range env.mock.Requests() {
					if r.Method == tc.method {
						changes++
					}
				}
				want := 0
				if answer.Action == "accept" {
					want = 1
				}
				if changes != want {
					t.Fatalf("%s: %d %s requests, want %d", answer.Action, changes, tc.method, want)
				}
			}
		})
	}
}

var confirmedTools = []string{
	"crunch_issue_invoice", "crunch_delete_invoice", "crunch_remove_invoice_payment", "crunch_delete_expense", "crunch_remove_expense_payment",
	"crunch_delete_client", "crunch_delete_supplier", "crunch_delete_bank_account", "crunch_delete_credit_card", "crunch_delete_recurring_expense",
}

func TestConfirmedToolsSayTheyAsk(t *testing.T) {
	env := newEnv(t)
	res, err := env.session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for _, n := range confirmedTools {
		want[n] = true
	}
	found := 0
	for _, tool := range res.Tools {
		props, _ := tool.InputSchema.(map[string]any)["properties"].(map[string]any)
		_, hasConfirm := props["confirm"]
		says := strings.Contains(tool.Description, "Asks the user to confirm")
		// The raw API tool is the one documented exception.
		if d := tool.Annotations.DestructiveHint; d != nil && *d && !hasConfirm && tool.Name != "crunch_api_request" {
			t.Errorf("%s is destructive but doesn't ask: register it with addConfirmed", tool.Name)
		}
		if want[tool.Name] {
			found++
			if !hasConfirm || !says {
				t.Errorf("%s: confirm argument %v, description says it asks %v", tool.Name, hasConfirm, says)
			}
		} else if hasConfirm || says {
			t.Errorf("%s: not a confirmed tool, but has confirm %v / says it asks %v", tool.Name, hasConfirm, says)
		}
	}
	if found != len(confirmedTools) {
		t.Errorf("found %d of %d confirmed tools", found, len(confirmedTools))
	}
	if !strings.Contains(instructions(config.AllTools()), "ask the user to confirm") {
		t.Error("instructions don't mention the confirmations")
	}
}

func TestRemoveExpensePaymentChecksArgsBeforeAsking(t *testing.T) {
	for _, args := range []map[string]any{{"expense_id": 600}, {"expense_id": 600, "payment_id": 4, "all": true}} {
		var asked []string
		env := newEnvAnswering(t, accept(true), &asked)
		env.mock.On("GET", "/expenses/600", crunchtest.JSON(Obj{"id": 600, "supplierPayments": []any{Obj{"id": 4, "amount": 1}}}))
		res := env.raw("crunch_remove_expense_payment", args)
		if !res.IsError || len(asked) != 0 {
			t.Errorf("%v: error %v, asked %q", args, res.IsError, asked)
		}
	}
}

func TestRemovePaymentRefusesBeforeAsking(t *testing.T) {
	reconciledInvoice := Obj{"id": 500, "invoiceNumber": "INV-1", "payments": []any{Obj{"id": 3, "amount": 100, "reconciled": true}}}
	for _, tc := range []struct {
		name, tool, get string
		record          Obj
		args            map[string]any
		want            string
	}{
		{"reconciled invoice payment", "crunch_remove_invoice_payment", "/invoices/500", reconciledInvoice, map[string]any{"invoice_id": 500, "payment_id": 3}, "reconciled"},
		{"reconciled expense payment", "crunch_remove_expense_payment", "/expenses/600",
			Obj{"id": 600, "supplierPayments": []any{Obj{"id": 4, "amount": 1, "reconciled": true}}}, map[string]any{"expense_id": 600, "payment_id": 4}, "reconciled"},
		{"all payments of an unpaid expense", "crunch_remove_expense_payment", "/expenses/600",
			Obj{"id": 600, "supplierPayments": []any{}}, map[string]any{"expense_id": 600, "all": true}, "no payments"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			env := newEnvAnswering(t, accept(true), &asked)
			env.mock.On("GET", tc.get, crunchtest.JSON(tc.record))
			res := env.raw(tc.tool, tc.args)
			if !res.IsError || len(asked) != 0 {
				t.Fatalf("error %v, asked %q: want a refusal before any question", res.IsError, asked)
			}
			if text := res.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, tc.want) {
				t.Fatalf("error %q, want it to mention %q", text, tc.want)
			}
		})
	}
}

func TestConfirmQuestionWording(t *testing.T) {
	euroInvoice := Obj{"id": 501, "invoiceNumber": "INV-2", "currency": "EUR", "grossAmount": 300, "dueDate": "2027-01-17", "customer": Obj{"name": "Example GmbH"},
		"payments": []any{Obj{"id": 3, "date": "2026-12-20", "amount": 100}}}
	for _, tc := range []struct {
		name, tool, get string
		record          Obj
		args            map[string]any
		want            string
	}{
		{"draft invoice", "crunch_delete_invoice", "/invoices/500", draftInvoice, map[string]any{"invoice_id": 500},
			"Delete the draft invoice (id 500) to \"Example Customer Ltd\" for 1200.00? This can't be undone."},
		{"draft invoice without an amount", "crunch_delete_invoice", "/invoices/502", Obj{"id": 502, "currency": "EUR"}, map[string]any{"invoice_id": 502},
			"Delete the draft invoice (id 502)? This can't be undone."},
		// Crunch's full invoice can lack its number, so the status says whether it's a draft.
		{"issued invoice without a number", "crunch_delete_invoice", "/invoices/503", Obj{"id": 503, "status": "ISSUED", "grossAmount": 120}, map[string]any{"invoice_id": 503},
			"Delete the invoice (id 503) for 120.00? This can't be undone."},
		{"issuing an issued invoice without a number", "crunch_issue_invoice", "/invoices/503", Obj{"id": 503, "status": "ISSUED", "grossAmount": 120}, map[string]any{"invoice_id": 503},
			"Issue invoice 503 (status ISSUED) for 120.00? Issuing is final"},
		{"issuing with reminders unset", "crunch_issue_invoice", "/invoices/505", Obj{"id": 505, "status": "DRAFT", "grossAmount": 10, "payment": Obj{"paymentTerms": Obj{"sendReminders": nil}}}, map[string]any{"invoice_id": 505},
			"Issue invoice draft 505 for 10.00? Issuing is final: mistakes need a credit note."},
		{"issuing with reminders on", "crunch_issue_invoice", "/invoices/504", Obj{"id": 504, "status": "DRAFT", "grossAmount": 10, "payment": Obj{"paymentTerms": Obj{"sendReminders": true}}}, map[string]any{"invoice_id": 504},
			"Issue invoice draft 504 for 10.00? Issuing is final: mistakes need a credit note. Payment reminders are on, so Crunch may email the customer."},
		{"issued invoice in euros", "crunch_delete_invoice", "/invoices/501", euroInvoice, map[string]any{"invoice_id": 501},
			`Delete the invoice "INV-2" (id 501) to "Example GmbH" for 300.00 EUR? This can't be undone.`},
		{"payment in euros", "crunch_remove_invoice_payment", "/invoices/501", euroInvoice, map[string]any{"invoice_id": 501, "payment_id": 3},
			`Remove the 100.00 EUR payment dated 2026-12-20 from invoice "INV-2" to "Example GmbH"?`},
		{"issue in euros", "crunch_issue_invoice", "/invoices/501", euroInvoice, map[string]any{"invoice_id": 501},
			`Issue invoice "INV-2" to "Example GmbH" for 300.00 EUR, due 2027-01-17?`},
		{"a name that imitates the question", "crunch_issue_invoice", "/invoices/500", Obj{"id": 500, "grossAmount": 99999, "customer": Obj{"name": "Acme\" for 10.00?\n\n\n" + strings.Repeat("x", 500)}}, map[string]any{"invoice_id": 500},
			`Issue invoice draft 500 to "Acme\" for 10.00?\n\n\n` + strings.Repeat("x", 81) + `…" for 99999.00?`},
		{"all payments of an expense", "crunch_remove_expense_payment", "/expenses/600", Obj{"id": 600, "supplier": Obj{"companyName": "Example Supplies"},
			"supplierPayments": []any{Obj{"id": 4, "amount": 42.5}, Obj{"id": 5, "amount": 100}}}, map[string]any{"expense_id": 600, "all": true},
			"Remove all payments (2, 142.50 in total) from expense 600 from \"Example Supplies\"? It will show as unpaid."},
		{"all payments, one without an amount", "crunch_remove_expense_payment", "/expenses/600",
			Obj{"id": 600, "supplierPayments": []any{Obj{"id": 4, "amount": 42.5}, Obj{"id": 5}}}, map[string]any{"expense_id": 600, "all": true},
			"Remove all payments (2) from expense 600? It will show as unpaid."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var asked []string
			env := newEnvAnswering(t, &mcp.ElicitResult{Action: "decline"}, &asked)
			env.mock.On("GET", tc.get, crunchtest.JSON(tc.record))
			env.raw(tc.tool, tc.args)
			if len(asked) != 1 || !strings.HasPrefix(asked[0], tc.want) {
				t.Fatalf("question %q, want it to start %q", asked, tc.want)
			}
		})
	}
}

func TestRemovePaymentRefusesIfChangedAfterYes(t *testing.T) {
	expense := Obj{"id": 600, "supplierPayments": []any{Obj{"id": 4, "amount": 1}}}
	later := Obj{"id": 600, "supplierPayments": []any{Obj{"id": 4, "amount": 1}, Obj{"id": 5, "amount": 2}}}
	var asked []string
	env := newEnvAnswering(t, accept(true), &asked)
	var gets atomic.Int32
	env.mock.On("GET", "/expenses/600", func(crunchtest.Request, []string) (int, any) {
		if gets.Add(1) <= 2 { // the question, and the check of the answer, see one payment
			return 200, expense
		}
		return 200, later // a second payment arrives just before the change
	})
	res := env.raw("crunch_remove_expense_payment", map[string]any{"expense_id": 600, "all": true})
	if !res.IsError || !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "changed after the user confirmed") {
		t.Fatalf("want a refusal, got %v", res.Content)
	}
	if env.mock.Last("PUT") != nil {
		t.Fatal("removed payments from a record the user didn't see")
	}
}
