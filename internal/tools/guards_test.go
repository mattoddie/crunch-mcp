package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch"
	"github.com/mattoddie/crunch-mcp/internal/crunch/crunchtest"
)

func writesOnly() config.Tools {
	o := config.AllTools()
	o.AllowDeletes, o.AllowEmail = false, false
	return o
}

var oneItem = []any{map[string]any{"description": "Work", "price_excl_vat": 100, "vat_rate": "Standard"}}

func TestPaymentRemindersNeedEmail(t *testing.T) {
	env := newEnv(t, writesOnly())
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	create := func(extra map[string]any) map[string]any {
		args := map[string]any{"client_id": 42, "issued_date": "2026-09-05", "items": oneItem}
		for k, v := range extra {
			args[k] = v
		}
		return args
	}
	for name, args := range map[string]map[string]any{
		"create send_reminders":    create(map[string]any{"send_reminders": true}),
		"create extra":             create(map[string]any{"extra": map[string]any{"payment": map[string]any{"paymentTerms": map[string]any{"SendReminders": true}}}}),
		"create extra, not a bool": create(map[string]any{"extra": map[string]any{"sendReminders": "yes"}}),
	} {
		if msg := env.callErr("crunch_create_invoice", args); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
			t.Errorf("%s: %s", name, msg)
		}
	}
	for name, args := range map[string]map[string]any{
		"update send_reminders": {"invoice_id": 500, "send_reminders": true},
		"update changes":        {"invoice_id": 500, "changes": map[string]any{"payment": map[string]any{"paymentTerms": map[string]any{"send_reminders": true}}}},
	} {
		if msg := env.callErr("crunch_update_invoice", args); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
			t.Errorf("%s: %s", name, msg)
		}
	}
	if msg := env.callErr("crunch_update_client", map[string]any{"client_id": 1, "extra": map[string]any{"sendReminders": true}}); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
		t.Errorf("client extra: %s", msg)
	}
	if env.mock.Last("POST") != nil || env.mock.Last("PUT") != nil {
		t.Fatal("a refused request reached Crunch")
	}

	// Turning reminders off is fine.
	env.call("crunch_create_invoice", create(map[string]any{"send_reminders": false}))
	if got := asJSON(t, env.mock.Last("POST").Body.(Obj)["payment"]); got != `{"paymentTerms":{"sendReminders":false}}` {
		t.Errorf("reminders off: %s", got)
	}

	// The raw tool: turning reminders on is refused, keeping them on where they already are is not.
	raw := func(method, path string, body any) map[string]any {
		return map[string]any{"method": method, "path": path, "body": body}
	}
	if msg := env.callErr("crunch_api_request", raw("POST", "/invoices", map[string]any{"payment": map[string]any{"paymentTerms": map[string]any{"sendReminders": true}}})); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
		t.Errorf("raw POST: %s", msg)
	}
	inv := jsonObj(t, invoiceFixture)
	inv["payment"] = Obj{"paymentTerms": Obj{"sendReminders": true}}
	if msg := env.callErr("crunch_api_request", raw("PUT", "/invoices/500", inv)); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
		t.Errorf("raw PUT turning reminders on: %s", msg)
	}
	inv["id"] = 501
	env.mock.On("GET", "/invoices/501", crunchtest.JSON(inv))
	env.call("crunch_api_request", raw("PUT", "/invoices/501", inv))

	// With email allowed, all of it works.
	o := writesOnly()
	o.AllowEmail = true
	env = newEnv(t, o)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.call("crunch_create_invoice", create(map[string]any{"send_reminders": true}))
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "send_reminders": true})
	if got := asJSON(t, env.mock.Last("PUT").Body.(Obj)["payment"]); got != `{"paymentTerms":{"sendReminders":true}}` {
		t.Errorf("reminders on: %s", got)
	}
}

// unchangedPayment is invoiceFixture's payment, as a client sends it back.
var unchangedPayment = Obj{"id": 600, "amount": 20, "date": "2026-09-10", "reconciled": true, "paymentTarget": Obj{"paymentMethod": Obj{"paymentMethodName": "EFT"}}}

func TestUpdatesKeepPaymentsAndAttachmentsWithoutDeletes(t *testing.T) {
	env := newEnv(t, writesOnly())
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("GET", "/expenses/77", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, expenseFixture) })
	env.mock.On("GET", "/expenses/recurring-expenses/8", crunchtest.JSON(Obj{"id": 8, "supplierPayments": []any{Obj{"id": 1, "date": "2026-11-01"}}}))
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"payments": []any{}}}, "payments (id 600)"},
		{"crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"attachments": nil}}, "attachments (id 0)"},
		{"crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"Payments": []any{}}}, `field name "payments"`},
		{"crunch_update_expense", map[string]any{"expense_id": 77, "changes": map[string]any{"supplierPayments": []any{}, "attachments": []any{}}}, "CRUNCH_ALLOW_DELETES"},
		{"crunch_update_recurring_expense", map[string]any{"recurring_expense_id": 8, "changes": map[string]any{"supplierPayments": []any{}}}, "supplierPayments (id 1)"},
		{"crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": map[string]any{"reference": "x"}}, "payments (id 600)"},
		{"crunch_api_request", map[string]any{"method": "PUT", "path": "/expenses/77/", "body": map[string]any{"supplierPayments": []any{Obj{"id": 300}}}}, "attachments (id 0)"},
		{"crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": []any{}}, "JSON object"},
	} {
		if msg := env.callErr(c.tool, c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%s %v: %s", c.tool, c.args, msg)
		}
	}
	if env.mock.Last("PUT") != nil {
		t.Fatal("a refused update reached Crunch")
	}

	// Ordinary updates send the existing entries back, so they pass.
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "reference": "PO-1"})
	env.call("crunch_update_expense", map[string]any{"expense_id": 77, "note": "ok"})
	env.call("crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": jsonObj(t, invoiceFixture)})
	// Adding a payment keeps the old ones too.
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"payments": []any{unchangedPayment, Obj{"amount": 5}}}})

	// With deletes allowed, dropping attachments (or using the raw API tool) is the caller's choice.
	env = newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"attachments": []any{}}})
	env.call("crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": map[string]any{"reference": "x"}})
}

// Removing a payment asks the user, so an update must not be a way round it, even with
// deletes allowed.
func TestUpdatesNeverDropPayments(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("GET", "/expenses/77", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, expenseFixture) })
	for _, c := range []struct {
		tool, id string
		record   int
		changes  map[string]any
		want     string
	}{
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{}}, "crunch_remove_invoice_payment"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": nil}, "payments (id 600)"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{Obj{"amount": 20}}}, "payments (id 600)"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"Payments": []any{}}, `field name "payments"`},
		{"crunch_update_expense", "expense_id", 77, map[string]any{"supplierPayments": []any{}}, "crunch_remove_expense_payment"},
		// Keeping the id isn't enough: the rest of the payment must come back unchanged too.
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{Obj{"id": 600}}}, "payments (id 600)"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{Obj{"id": 600, "amount": 0}}}, "crunch_remove_invoice_payment"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{unchangedPayment, Obj{"id": 600, "amount": 0}}}, "must not have an id"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": []any{unchangedPayment, Obj{"ID": 600, "amount": 0}}}, "must not have an id"},
		{"crunch_update_invoice", "invoice_id", 500, map[string]any{"payments": Obj{"id": 600}}, "payments (id 600)"},
		{"crunch_update_expense", "expense_id", 77, map[string]any{"supplierPayments": []any{Obj{"id": 300, "amount": 0}}}, "supplierPayments (id 300)"},
	} {
		if msg := env.callErr(c.tool, map[string]any{c.id: c.record, "changes": c.changes}); !strings.Contains(msg, c.want) {
			t.Errorf("%s %v: %s", c.tool, c.changes, msg)
		}
	}
	if env.mock.Last("PUT") != nil {
		t.Fatal("a refused update reached Crunch")
	}
	// Adding a payment keeps the existing ones, so it passes.
	env.call("crunch_update_invoice", map[string]any{"invoice_id": 500, "changes": map[string]any{"payments": []any{unchangedPayment, Obj{"amount": 5}}}})
}

// Issuing an invoice asks the user, so raw fields must not be a way round it.
func TestInvoiceRawFieldsCannotIssue(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", crunchtest.JSON(draftInvoice))
	for _, raw := range []map[string]any{{"status": "ISSUED"}, {"Status": "ISSUED"}, {"issued": true}} {
		for tool, args := range map[string]map[string]any{
			"crunch_update_invoice": {"invoice_id": 500, "changes": raw},
			"crunch_create_invoice": {"client_id": 42, "issued_date": "2026-09-05", "extra": raw,
				"items": []any{map[string]any{"description": "Consulting", "price_excl_vat": "100.00", "vat_rate": "Standard"}}},
		} {
			if msg := env.callErr(tool, args); !strings.Contains(msg, "crunch_issue_invoice") {
				t.Errorf("%s %v: %s", tool, raw, msg)
			}
		}
	}
	if env.mock.Last("PUT") != nil || env.mock.Last("POST") != nil {
		t.Fatal("a refused change reached Crunch")
	}
}

func TestRawPathsMustBeCanonical(t *testing.T) {
	env := newEnv(t, writesOnly())
	for _, p := range []string{
		"/invoices/1/email/.", "/invoices/1/email;x", "/invoices/1//email", "/invoices/1/./email", "/invoices/x/../1/email",
		"/invoices/1/%65mail", "/invoices/1/email%2F", "/invoices/1/email\x00", "/invoices/1/email\n", "/invoices/1/ email",
		"/invoices/1/email//", "/invoices/1/émail", "//invoices/1/email", "/v1//invoices/1/email",
	} {
		if msg := env.callErr("crunch_api_request", map[string]any{"method": "POST", "path": p}); !strings.Contains(msg, "path must") {
			t.Errorf("%q: %s", p, msg)
		}
	}
	for _, p := range []string{"/invoices/1/email", "/invoices/1/email/", "/Invoices/1/EMAIL", "/v1/invoices/1/email"} {
		if msg := env.callErr("crunch_api_request", map[string]any{"method": "POST", "path": p}); !strings.Contains(msg, "CRUNCH_ALLOW_EMAIL") {
			t.Errorf("%q: %s", p, msg)
		}
	}
	if env.mock.Last("") != nil {
		t.Fatal("a refused request reached Crunch")
	}
	// Crunch's own camelCase paths still work.
	env.mock.On("GET", "/banking/credit-cards/3/openingBalance", crunchtest.JSON(Obj{"openingBalance": "100"}))
	env.call("crunch_api_request", map[string]any{"path": "/banking/credit-cards/3/openingBalance"})
}

func TestLocalFilesStayInFilesDir(t *testing.T) {
	// Disabled without CRUNCH_FILES_DIR.
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("GET", "/invoices/500/pdf", func(crunchtest.Request, []string) (int, any) { return 200, []byte("%PDF") })
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	attach := func(p string) map[string]any {
		return map[string]any{"invoice_id": 500, "attachments": []any{map[string]any{"filename": "a.txt", "file_path": p}}}
	}
	if msg := env.callErr("crunch_add_invoice_attachment", attach(outside)); !strings.Contains(msg, "CRUNCH_FILES_DIR") {
		t.Errorf("file_path without a files dir: %s", msg)
	}
	if msg := env.callErr("crunch_download_invoice_pdf", map[string]any{"invoice_id": 500, "save_to": t.TempDir()}); !strings.Contains(msg, "CRUNCH_FILES_DIR") {
		t.Errorf("save_to without a files dir: %s", msg)
	}

	// With it, only paths inside it work.
	dir := filesDir(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hi"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "out")); err != nil {
		t.Fatal(err)
	}
	o := config.AllTools()
	o.FilesDir = dir
	env = newEnv(t, o)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("GET", "/invoices/500/pdf", func(crunchtest.Request, []string) (int, any) { return 200, []byte("%PDF") })
	for _, p := range []string{"a.txt", filepath.Join(dir, "a.txt")} {
		env.call("crunch_add_invoice_attachment", attach(p))
		files := env.mock.Last("PUT").Body.(Obj)["attachments"].([]any)
		if got := files[len(files)-1].(Obj)["fileContents"]; got != "data:text/plain;base64,aGk=" {
			t.Errorf("%s: %v", p, got)
		}
	}
	for _, p := range []string{outside, "../secret.txt", "link.txt", "out/secret.txt", filepath.Join(dir, "..", "x")} {
		if msg := env.callErr("crunch_add_invoice_attachment", attach(p)); !strings.Contains(msg, "outside CRUNCH_FILES_DIR") {
			t.Errorf("file_path %s: %s", p, msg)
		}
		if msg := env.callErr("crunch_download_invoice_pdf", map[string]any{"invoice_id": 500, "save_to": p}); !strings.Contains(msg, "outside CRUNCH_FILES_DIR") {
			t.Errorf("save_to %s: %s", p, msg)
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "secret" {
		t.Error("the file outside was changed")
	}
	env.call("crunch_download_invoice_pdf", map[string]any{"invoice_id": 500, "save_to": "sub.pdf"})
	if b, err := os.ReadFile(filepath.Join(dir, "sub.pdf")); err != nil || string(b) != "%PDF" {
		t.Errorf("saved: %v", err)
	}
}

func TestLocalFilesNeverTouchCredentials(t *testing.T) {
	dir := filesDir(t)
	tokenFile := filepath.Join(dir, "tokens.json")
	if err := os.WriteFile(tokenFile, []byte(`{"refresh_token":"fake"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(tokenFile, filepath.Join(dir, "innocent.txt")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(tokenFile, filepath.Join(dir, "hardlink.txt")); err != nil {
		t.Fatal(err)
	}
	m := crunchtest.New()
	defer m.Server.Close()
	client, err := crunch.New(m.Config(tokenFile))
	if err != nil {
		t.Fatal(err)
	}
	c := &Context{Client: client, Tools: config.Tools{FilesDir: dir}}
	for _, p := range []string{"tokens.json", "innocent.txt", "hardlink.txt", tokenFile} {
		if _, err := c.readLocalFile(p); err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Errorf("read %s: %v", p, err)
		}
	}
	for _, p := range []string{"tokens.json.lock", "tokens.json.1.tmp"} {
		if _, err := c.saveLocalFile(p, "x", []byte("x")); err == nil || !strings.Contains(err.Error(), "credentials") {
			t.Errorf("save %s: %v", p, err)
		}
	}
	// A download whose name is the token file's, saved into the directory, is refused too.
	if _, err := c.saveLocalFile(".", "tokens.json.lock", []byte("x")); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Errorf("save into dir: %v", err)
	}
	root := &Context{Tools: config.Tools{FilesDir: "/"}}
	if _, err := root.filesPath("/run/secrets/crunch_client_secret"); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Errorf("/run/secrets: %v", err)
	}
}

// changes, extra and raw bodies come from the model: they must not point an update
// at a different record from the one fetched and checked at the path.
func TestUpdatesStayOnTheRecordInThePath(t *testing.T) {
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	env.mock.On("GET", "/expenses/77", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, expenseFixture) })
	env.mock.On("GET", "/expenses/recurring-expenses/8", crunchtest.JSON(Obj{"id": 8, "recurringEvent": Obj{"id": 3, "enabled": true}}))
	env.mock.On("GET", "/clients/4", crunchtest.JSON(Obj{"id": 4, "name": "Example Ltd"}))
	for _, c := range []struct {
		tool, path string
		args       map[string]any
		want       string
	}{
		{"crunch_update_invoice", "/invoices/500", map[string]any{"invoice_id": 500, "changes": map[string]any{"id": 501, "ID": 502}}, "500"},
		{"crunch_update_expense", "/expenses/77", map[string]any{"expense_id": 77, "changes": map[string]any{"id": 78}}, "77"},
		{"crunch_update_recurring_expense", "/expenses/recurring-expenses/8", map[string]any{"recurring_expense_id": 8, "changes": map[string]any{"id": 9, "recurringEvent": map[string]any{"id": 4}}}, "8"},
		{"crunch_update_client", "/clients/4", map[string]any{"client_id": 4, "extra": map[string]any{"id": 5}}, "4"},
	} {
		env.call(c.tool, c.args)
		put := env.mock.Last("PUT")
		body := put.Body.(Obj)
		if put.Path != c.path || fmt.Sprint(body["id"]) != c.want || body["ID"] != nil {
			t.Errorf("%s: PUT %s with id %v (%v)", c.tool, put.Path, body["id"], body)
		}
		if ev, ok := body["recurringEvent"].(Obj); ok && fmt.Sprint(ev["id"]) != "3" {
			t.Errorf("%s: recurringEvent id %v", c.tool, ev["id"])
		}
	}

	env.mock.Reset()
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	for _, body := range []map[string]any{{"id": 501}, {"Id": "501"}} {
		if msg := env.callErr("crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": body}); !strings.Contains(msg, "doesn't match the record in the path") {
			t.Errorf("raw PUT %v: %s", body, msg)
		}
	}
	if env.mock.Last("PUT") != nil {
		t.Fatal("a raw PUT for another record reached Crunch")
	}
	env.call("crunch_api_request", map[string]any{"method": "PUT", "path": "/invoices/500", "body": jsonObj(t, invoiceFixture)})
}

// The raw tool's email and delete switches also look at the query and at POST bodies.
func TestRawEmailAndDeleteChecksCoverQueryAndPost(t *testing.T) {
	env := newEnv(t, writesOnly())
	env.mock.On("GET", "/invoices/500", func(crunchtest.Request, []string) (int, any) { return 200, jsonObj(t, invoiceFixture) })
	for _, c := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"method": "POST", "path": "/invoices/500/issue", "query": map[string]any{"sendReminders": true}}, "CRUNCH_ALLOW_EMAIL"},
		{map[string]any{"method": "POST", "path": "/invoices/500/issue", "query": map[string]any{"sendEmail": "true"}}, "CRUNCH_ALLOW_EMAIL"},
		{map[string]any{"method": "PUT", "path": "/invoices/500", "query": map[string]any{"notifyByEmail": "1"}}, "CRUNCH_ALLOW_EMAIL"},
		{map[string]any{"method": "POST", "path": "/invoices", "body": map[string]any{"sendToCustomer": true}}, "CRUNCH_ALLOW_EMAIL"},
		{map[string]any{"method": "POST", "path": "/invoices/500", "body": map[string]any{"reference": "x"}}, "not one of the write endpoints"},
		{map[string]any{"method": "POST", "path": "/invoices/1/send-reminder"}, "not one of the write endpoints"},
		{map[string]any{"method": "POST", "path": "/invoices/500/share"}, "not one of the write endpoints"},
		{map[string]any{"method": "POST", "path": "/invoices", "body": map[string]any{"id": 500, "reference": "x"}}, "must not name an existing one"},
		{map[string]any{"method": "POST", "path": "/expenses", "body": map[string]any{"ID": "77"}}, "must not name an existing one"},
	} {
		if msg := env.callErr("crunch_api_request", c.args); !strings.Contains(msg, c.want) {
			t.Errorf("%v: %s", c.args, msg)
		}
	}
	if env.mock.Last("POST") != nil || env.mock.Last("PUT") != nil {
		t.Fatal("a refused request reached Crunch")
	}
	// Reading with an email filter, and sending a client's email address, are fine.
	env.mock.On("GET", "/clients/list", crunchtest.JSON([]any{}))
	env.call("crunch_api_request", map[string]any{"path": "/clients/list", "query": map[string]any{"email": "sam@example.com"}})
	env.call("crunch_api_request", map[string]any{"method": "POST", "path": "/clients", "body": map[string]any{"name": "Example Ltd", "email": "sam@example.com", "sendReminders": false}})
}

// CRUNCH_RAW_ALLOWED_PATHS limits the raw tool to path prefixes, and CRUNCH_RAW_READ_ONLY keeps it to reading.
func TestRawAllowAndReadOnly(t *testing.T) {
	o := config.AllTools()
	o.RawAllow, o.RawReadOnly = []string{"/expenses", "/clients"}, true
	env := newEnv(t, o)
	env.mock.On("GET", "/expenses/vat-types", crunchtest.JSON([]any{}))
	env.call("crunch_api_request", map[string]any{"path": "/v1/expenses/vat-types"})
	for _, p := range []string{"/banking/bank-accounts", "/expenses-x", "/invoices/1"} {
		if msg := env.callErr("crunch_api_request", map[string]any{"path": p}); !strings.Contains(msg, "CRUNCH_RAW_ALLOWED_PATHS") {
			t.Errorf("%s: %s", p, msg)
		}
	}
	for _, m := range []string{"POST", "PUT", "DELETE"} {
		if msg := env.callErr("crunch_api_request", map[string]any{"method": m, "path": "/clients/1", "body": map[string]any{}}); !strings.Contains(msg, "CRUNCH_RAW_READ_ONLY") {
			t.Errorf("%s: %s", m, msg)
		}
	}
	if len(env.writesSent()) != 0 {
		t.Fatalf("sent %v", env.writesSent())
	}
	tool := toolNames(t, env.session)["crunch_api_request"]
	if _, has := tool.InputSchema.(map[string]any)["properties"].(map[string]any)["dry_run"]; has || !tool.Annotations.ReadOnlyHint {
		t.Error("a read-only raw tool should be annotated read-only, without dry_run")
	}
	if !strings.Contains(tool.Description, "/expenses, /clients") || !strings.Contains(tool.Description, "CRUNCH_RAW_READ_ONLY") {
		t.Errorf("description: %s", tool.Description)
	}
}

// Keeping an entry's id isn't enough: without deletes, a payment set to zero or an
// attachment sent with other contents is as good as deleted.
func TestUpdatesKeepEntriesUnchangedWithoutDeletes(t *testing.T) {
	template := Obj{"id": 1, "amount": 50, "paymentTarget": Obj{"paymentMethod": Obj{"paymentMethodName": "EFT"}}}
	recurring := Obj{"id": 8, "supplierPayments": []any{template}}
	attachment := Obj{"id": 0, "fileName": "timesheet.pdf"} // as in invoiceFixture
	empty := Obj{"id": 0, "fileName": "timesheet.pdf", "fileContents": "data:application/pdf;base64,"}
	mock := func(env *testEnv) {
		env.mock.On("GET", "/invoices/500", crunchtest.JSON(jsonObj(t, invoiceFixture)))
		env.mock.On("GET", "/expenses/77", crunchtest.JSON(jsonObj(t, expenseFixture)))
		env.mock.On("GET", "/expenses/recurring-expenses/8", crunchtest.JSON(recurring))
	}
	env := newEnv(t, writesOnly())
	mock(env)
	invoice := func(changes map[string]any) map[string]any {
		return map[string]any{"invoice_id": 500, "changes": changes}
	}
	rawPut := func(path string, record Obj, changes Obj) map[string]any {
		return map[string]any{"method": "PUT", "path": path, "body": deepMerge(record, changes)}
	}
	for _, c := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"crunch_update_invoice", invoice(Obj{"attachments": []any{empty}}), "attachments (id 0)"},
		// The original is still there, but a second entry with its id would replace it.
		{"crunch_update_invoice", invoice(Obj{"attachments": []any{attachment, empty}}), "attachments (id 0)"},
		{"crunch_update_invoice", invoice(Obj{"attachments": []any{attachment, Obj{"ID": "0", "fileContents": "data:,"}}}), "attachments (id 0)"},
		// Crunch may read an id leniently, so one that isn't a plain number is refused too.
		{"crunch_update_invoice", invoice(Obj{"attachments": []any{attachment, Obj{"id": "00", "fileContents": "data:,"}}}), "attachments (id 00)"},
		{"crunch_update_invoice", invoice(Obj{"attachments": []any{attachment, Obj{"id": 0.4, "fileContents": "data:,"}}}), "attachments (id 0.4)"},
		{"crunch_api_request", rawPut("/invoices/500", jsonObj(t, invoiceFixture), Obj{"payments": []any{unchangedPayment, Obj{"id": " 600", "amount": 0}}}), "payments (id  600)"},
		{"crunch_api_request", rawPut("/invoices/500", jsonObj(t, invoiceFixture), Obj{"payments": []any{unchangedPayment, Obj{"id": "+600", "amount": 0}}}), "payments (id +600)"},
		// The lists' names in another letter case.
		{"crunch_update_invoice", invoice(Obj{"Attachments": []any{empty}}), `"attachments"`},
		{"crunch_api_request", rawPut("/invoices/500", jsonObj(t, invoiceFixture), Obj{"Payments": []any{Obj{"id": 600, "amount": 0}}}), `"payments"`},
		{"crunch_update_expense", map[string]any{"expense_id": 77, "changes": Obj{"attachments": []any{Obj{"id": 0, "fileName": "x", "fileContents": "data:,"}}}}, "attachments (id 0)"},
		{"crunch_update_recurring_expense", map[string]any{"recurring_expense_id": 8, "changes": Obj{"supplierPayments": []any{Obj{"id": 1, "amount": 0}}}}, "supplierPayments (id 1)"},
		{"crunch_api_request", rawPut("/invoices/500", jsonObj(t, invoiceFixture), Obj{"payments": []any{Obj{"id": 600, "amount": 0}}}), "payments (id 600)"},
		{"crunch_api_request", rawPut("/invoices/500", jsonObj(t, invoiceFixture), Obj{"payments": []any{unchangedPayment, Obj{"id": 600, "amount": 0}}}), "payments (id 600)"},
		{"crunch_api_request", rawPut("/expenses/77", jsonObj(t, expenseFixture), Obj{"attachments": []any{Obj{"id": 0, "fileContents": "data:,"}}}), "attachments (id 0)"},
		{"crunch_api_request", rawPut("/expenses/recurring-expenses/8", recurring, Obj{"supplierPayments": []any{Obj{"id": 1}}}), "supplierPayments (id 1)"},
	} {
		if msg := env.callErr(c.tool, c.args); !strings.Contains(msg, c.want) || (!strings.Contains(msg, "CRUNCH_ALLOW_DELETES") && !strings.Contains(msg, "field name")) {
			t.Errorf("%s %v: %s", c.tool, c.args, msg)
		}
	}
	if put := env.mock.Last("PUT"); put != nil {
		t.Fatalf("a refused update reached Crunch: %v", put.Body)
	}

	// Entries sent back as they were pass, in any order and number format, and so do new ones.
	env.call("crunch_update_invoice", invoice(Obj{"attachments": []any{Obj{"id": 1, "fileName": "new.pdf", "fileContents": "data:application/pdf;base64,JVBERi0="}, attachment}}))
	env.call("crunch_update_recurring_expense", map[string]any{"recurring_expense_id": 8, "note": "ok"})
	for path, record := range map[string]Obj{"/invoices/500": jsonObj(t, invoiceFixture), "/expenses/77": jsonObj(t, expenseFixture), "/expenses/recurring-expenses/8": recurring} {
		env.call("crunch_api_request", rawPut(path, record, nil))
	}
	env.call("crunch_add_invoice_attachment", map[string]any{"invoice_id": 500, "attachments": []any{map[string]any{"filename": "a.txt", "content_base64": "YQ=="}}})
	env.call("crunch_add_expense_payment", map[string]any{"expense_id": 77, "date": "2026-09-20", "amount": 70})

	// With deletes on, changing them is allowed, as dropping them is.
	env = newEnv(t)
	mock(env)
	env.call("crunch_update_invoice", invoice(Obj{"attachments": []any{empty}}))
}
