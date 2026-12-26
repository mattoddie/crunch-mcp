package tools

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

// LineItem is one line of an expense.
type LineItem struct {
	ExpenseType string `json:"expense_type" jsonschema:"Expense type name, for example ACCOUNTANCY or TELEPHONE (see crunch_list_expense_types)"`
	Description string `json:"description,omitempty" jsonschema:"What was bought"`
	GrossAmount Money  `json:"gross_amount" jsonschema:"Total including VAT, for example 120.00"`
	NetAmount   Money  `json:"net_amount,omitempty" jsonschema:"Amount before VAT (normally worked out by Crunch from the VAT type)"`
	VATAmount   Money  `json:"vat_amount,omitempty" jsonschema:"VAT amount (normally worked out by Crunch from the VAT type)"`
	VATType     string `json:"vat_type,omitempty" jsonschema:"VAT type display name, for example Standard, Exempt or Outside the Scope (see crunch_list_vat_types). Defaults to the expense type's default VAT type."`
	EmployeeID  *int64 `json:"employee_id,omitempty" jsonschema:"Director or employee the line relates to (see crunch_list_persons)"`
}

// Payment records how an expense (or invoice) was paid.
type Payment struct {
	Date          Date   `json:"date" jsonschema:"Payment date (YYYY-MM-DD)"`
	Amount        Money  `json:"amount" jsonschema:"Amount paid, for example 120.00"`
	PaymentMethod string `json:"payment_method,omitempty" jsonschema:"Payment method name, for example EFT, CASH or DIRECTORS_EXPENSES (default EFT; see crunch_list_payment_methods)"`
	BankAccountID *int64 `json:"bank_account_id,omitempty" jsonschema:"Bank account the payment went through (see crunch_list_bank_accounts)"`
	CreditCardID  *int64 `json:"credit_card_id,omitempty" jsonschema:"Credit card the payment was made with (see crunch_list_credit_cards)"`
	PersonID      *int64 `json:"person_id,omitempty" jsonschema:"For DIRECTORS_EXPENSES: the director who paid (see crunch_list_persons)"`
}

// defaultPaymentMethod is the payment method when none is given.
const defaultPaymentMethod = "EFT"

func paymentTarget(method string, bankAccount, creditCard, person *int64) Obj {
	if method == "" {
		method = defaultPaymentMethod
	}
	return set(Obj{"paymentMethod": Obj{"paymentMethodName": method}}, "bankAccount", ref(bankAccount), "creditCard", ref(creditCard), "person", ref(person))
}

func (p Payment) body() Obj {
	return Obj{"date": p.Date, "amount": p.Amount, "paymentTarget": paymentTarget(p.PaymentMethod, p.BankAccountID, p.CreditCardID, p.PersonID)}
}

// DuplicateArg lets a payment tool record a payment that looks like a repeat.
type DuplicateArg struct {
	AllowDuplicate bool `json:"allow_duplicate,omitempty" jsonschema:"Record the payment even if one with the same date, amount and payment method is already there (default false: refuse, and name the existing payment)"`
}

const duplicatePaymentHelp = "Refuses a payment that matches an existing one (same date, amount and payment method) unless allow_duplicate=true."

// checkPayment refuses a payment that existing already holds. Crunch has no idempotency
// key, so a repeated or retried call would otherwise record the payment twice.
func (d DuplicateArg) checkPayment(existing []Obj, date string, amount Money, method string) error {
	if d.AllowDuplicate {
		return nil
	}
	method = firstNonEmpty(method, defaultPaymentMethod)
	for _, p := range existing {
		had, ok := amountPence(p, "amount")
		hadMethod := crunch.Str(p, "paymentTarget", "paymentMethod", "paymentMethodName")
		if ok && had == pence(amount.Float()) && strings.HasPrefix(crunch.Str(p, "date"), date) && (hadMethod == "" || strings.EqualFold(hadMethod, method)) {
			return fmt.Errorf("this looks like a duplicate: payment %s already has the same date (%s), amount (%.2f) and payment method. If this really is a separate payment, call again with allow_duplicate=true", crunch.Str(p, "id"), date, amount.Float())
		}
	}
	return nil
}

// lineItemsBody builds expense lines, filling in each expense type's default VAT type when vat_type is left out.
func lineItemsBody(ctx context.Context, cl *crunch.Client, lines []LineItem) ([]Obj, error) {
	var defaults map[string]string
	for _, l := range lines {
		if l.VATType == "" && defaults == nil {
			var err error
			if defaults, err = expenseTypeDefaults(ctx, cl); err != nil {
				return nil, err
			}
		}
	}
	out := make([]Obj, 0, len(lines))
	for _, l := range lines {
		vat := l.VATType
		if vat == "" {
			vat = defaults[l.ExpenseType]
		}
		if vat == "" {
			return nil, fmt.Errorf("no vat_type given for the %s line, and Crunch has no default for that expense type; check crunch_list_expense_types", l.ExpenseType)
		}
		out = append(out, set(Obj{
			"expenseType": l.ExpenseType,
			"vatType":     vat,
			"amount":      set(Obj{}, "grossAmount", l.GrossAmount, "netAmount", l.NetAmount, "vatAmount", l.VATAmount),
		}, "description", l.Description, "employee", ref(l.EmployeeID)))
	}
	return out, nil
}

// SupplierRef chooses the supplier of an expense.
type SupplierRef struct {
	SupplierID     *int64 `json:"supplier_id,omitempty" jsonschema:"Supplier ID (see crunch_list_suppliers). Give this or supplier_name."`
	SupplierName   string `json:"supplier_name,omitempty" jsonschema:"Instead of supplier_id: the supplier's exact name"`
	CreateSupplier bool   `json:"create_supplier,omitempty" jsonschema:"With supplier_name: create the supplier if it doesn't exist yet (default false)"`
}

// resolve turns supplier_id or supplier_name into a supplier reference, optionally creating
// the supplier; created reports whether it did.
func (s SupplierRef) resolve(ctx context.Context, cl *crunch.Client, expenseType string) (supplier Obj, created bool, err error) {
	if s.SupplierID != nil {
		return ref(s.SupplierID), false, nil
	}
	if s.SupplierName == "" {
		return nil, false, errors.New("give supplier_id or supplier_name")
	}
	found, err := findSuppliersByName(ctx, cl, s.SupplierName)
	if err != nil {
		return nil, false, err
	}
	var matches []Obj
	for _, m := range found {
		if !crunch.Bool(m, "archived") {
			matches = append(matches, m)
		}
	}
	switch {
	case len(matches) == 1:
		return Obj{"id": matches[0]["id"]}, false, nil
	case len(matches) > 1:
		var ids []string
		for _, m := range matches {
			ids = append(ids, crunch.Str(m, "id"))
		}
		return nil, false, fmt.Errorf("several suppliers are called %q (IDs %s); pass supplier_id instead", s.SupplierName, strings.Join(ids, ", "))
	case !s.CreateSupplier:
		return nil, false, fmt.Errorf("no supplier called exactly %q. Check crunch_list_suppliers (search), or pass create_supplier=true to create it", s.SupplierName)
	}
	body := Obj{"companyName": s.SupplierName}
	if expenseType != "" {
		body["expenseType"] = Obj{"expenseTypeName": expenseType}
	}
	var res Obj
	if err := cl.Post(ctx, "/expenses/suppliers", nil, body, &res); err != nil {
		var dry *crunch.DryRunError
		if errors.As(err, &dry) {
			// A dry run carries on, so the preview shows the expense too; the new
			// supplier's id isn't known yet.
			return Obj{"id": nil, "companyName": s.SupplierName}, true, nil
		}
		return nil, false, err
	}
	return Obj{"id": res["id"]}, true, nil
}

// leftBehind adds to an expense's error that the supplier created for it is still there,
// so the next try uses it.
func (s SupplierRef) leftBehind(err error, supplier Obj) error {
	id := crunch.Str(supplier, "id")
	if id == "" {
		return err // a dry run, which created nothing
	}
	return fmt.Errorf("%w (the supplier%s (id %s) was created for this expense and is still there: pass its supplier_id if you try again)", err, named(s.SupplierName), id)
}

// ExpenseInput is shared by one-off and recurring expenses.
type ExpenseInput struct {
	SupplierRef
	LineItems         []LineItem `json:"line_items" jsonschema:"One or more lines, each with its own expense type, VAT type and amount"`
	SupplierReference string     `json:"supplier_reference,omitempty" jsonschema:"The supplier's invoice or receipt number"`
	Note              string     `json:"note,omitempty" jsonschema:"Internal note"`
}

// body builds the expense; newSupplier reports whether it created the supplier, so call it
// after everything else that can fail.
func (in ExpenseInput) body(ctx context.Context, cl *crunch.Client, postingDate string) (body Obj, newSupplier bool, err error) {
	if len(in.LineItems) == 0 {
		return nil, false, errors.New("give at least one line item")
	}
	// Lines (and their default VAT types) are checked before the supplier is resolved,
	// so a bad line doesn't leave behind a supplier created for an expense that fails.
	lines, err := lineItemsBody(ctx, cl, in.LineItems)
	if err != nil {
		return nil, false, err
	}
	supplier, newSupplier, err := in.resolve(ctx, cl, in.LineItems[0].ExpenseType)
	if err != nil {
		return nil, false, err
	}
	return set(Obj{"supplier": supplier, "expenseLineItems": lines}, "postingDate", postingDate, "supplierReference", in.SupplierReference, "note", in.Note), newSupplier, nil
}

type listExpensesFilters struct {
	SupplierID       *int64 `json:"supplier_id,omitempty" jsonschema:"Only this supplier's expenses"`
	ExpenseType      string `json:"expense_type,omitempty" jsonschema:"Only this expense type, for example TRAVEL_AND_SUBSISTENCE"`
	HasAttachment    *bool  `json:"has_attachment,omitempty" jsonschema:"Only expenses with (true) or without (false) a receipt attached"`
	PaymentMethod    string `json:"payment_method,omitempty" jsonschema:"Only expenses paid this way, for example EFT"`
	StartDate        Date   `json:"from,omitempty" jsonschema:"Expenses dated on or after (YYYY-MM-DD)"`
	EndDate          Date   `json:"to,omitempty" jsonschema:"Expenses dated on or before (YYYY-MM-DD)"`
	PaymentStartDate Date   `json:"payment_from,omitempty" jsonschema:"Paid on or after (YYYY-MM-DD)"`
	PaymentEndDate   Date   `json:"payment_to,omitempty" jsonschema:"Paid on or before (YYYY-MM-DD)"`
}

func (f listExpensesFilters) query() crunch.Query {
	return crunch.Query{
		"supplierId": f.SupplierID, "expenseType": f.ExpenseType, "attachment": f.HasAttachment, "paymentMethod": f.PaymentMethod,
		"startDate": f.StartDate, "endDate": f.EndDate, "paymentStartDate": f.PaymentStartDate, "paymentEndDate": f.PaymentEndDate,
	}
}

type listExpensesArgs struct {
	listExpensesFilters
	PageArgs
	ListArgs
	Raw bool `json:"raw,omitempty" jsonschema:"Return the full objects from the API instead of compact summaries (larger)"`
}

type expenseIDArgs struct {
	ExpenseID int64 `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
}

type getExpenseArgs struct {
	ExpenseID int64 `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	Raw       bool  `json:"raw,omitempty" jsonschema:"Return the API object unchanged (the base for hand-made updates)"`
}

type expensesTotalArgs struct {
	Status string `json:"status" jsonschema:"Expense status to total, as Crunch names it in the status field of expenses (see crunch_list_expenses)"`
	listExpensesFilters
}

type createExpenseArgs struct {
	ExpenseInput
	PostingDate Date           `json:"posting_date" jsonschema:"Date of the expense or receipt (YYYY-MM-DD); must be in an open accounting period"`
	Payments    []Payment      `json:"payments,omitempty" jsonschema:"How it was paid; leave out to record it as unpaid"`
	Attachments []Attachment   `json:"attachments,omitempty" jsonschema:"Receipts or invoices to attach"`
	Extra       map[string]any `json:"extra,omitempty" jsonschema:"Additional raw ExpenseDto fields, using Crunch's own field names (advanced). Merged last."`
	// Crunch has no idempotency key, so a retried or repeated call would record the expense twice.
	AllowDuplicate bool `json:"allow_duplicate,omitempty" jsonschema:"Create the expense even if one with the same supplier, date, gross amount and supplier reference already exists (default false: refuse, and name the existing expense)"`
}

type updateExpenseArgs struct {
	ExpenseID         int64          `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	SupplierID        *int64         `json:"supplier_id,omitempty" jsonschema:"Move the expense to this supplier"`
	PostingDate       Date           `json:"posting_date,omitempty" jsonschema:"New date (YYYY-MM-DD)"`
	SupplierReference *string        `json:"supplier_reference,omitempty" jsonschema:"New supplier reference"`
	Note              *string        `json:"note,omitempty" jsonschema:"New internal note"`
	LineItems         []LineItem     `json:"line_items,omitempty" jsonschema:"Replacement lines (all existing lines are replaced)"`
	Changes           map[string]any `json:"changes,omitempty" jsonschema:"Raw ExpenseDto fields to merge into the current expense (advanced)"`
}

type addExpensePaymentArgs struct {
	ExpenseID int64 `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	Payment
	DuplicateArg
}

type removeExpensePaymentArgs struct {
	ExpenseID int64  `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	PaymentID *int64 `json:"payment_id,omitempty" jsonschema:"Payment to remove (see crunch_get_expense). Required unless all is true"`
	All       bool   `json:"all,omitempty" jsonschema:"Remove every payment of the expense instead of one; payment_id must then be left out"`
}

// check refuses calls that name neither one payment nor all of them, or both.
func (a removeExpensePaymentArgs) check() error {
	switch {
	case a.PaymentID == nil && !a.All:
		return errors.New("give the payment_id to remove (see crunch_get_expense), or all=true to remove every payment")
	case a.PaymentID != nil && a.All:
		return errors.New("give either payment_id or all=true, not both")
	}
	return nil
}

// split finds the payments to remove from expense e and those to keep, refusing an
// expense without payments, a payment it doesn't have, or a reconciled one. The question
// and the change both use it, so the user is never asked about a removal that would fail.
func (a removeExpensePaymentArgs) split(e Obj) (removed []Obj, keep []any, err error) {
	payments := crunch.List(e, "supplierPayments")
	if len(payments) == 0 {
		return nil, nil, errors.New("the expense has no payments")
	}
	keep = []any{}
	for _, p := range payments {
		if a.PaymentID == nil || crunch.ID(p, "id") == *a.PaymentID {
			removed = append(removed, p)
		} else {
			keep = append(keep, p)
		}
	}
	if len(removed) == 0 {
		return nil, nil, fmt.Errorf("the expense has no payment %d", *a.PaymentID)
	}
	for _, p := range removed {
		if crunch.Bool(p, "reconciled") {
			return nil, nil, errors.New("reconciled payments can't be removed; unreconcile them in Crunch first")
		}
	}
	return removed, keep, nil
}

// paymentsTotal is the total of payments of expense e for a question ("142.50 in total"),
// or "" when any of them lacks an amount.
func paymentsTotal(payments []Obj, e Obj) string {
	var total float64
	for _, p := range payments {
		n, ok := crunch.Num(p, "amount")
		if !ok {
			return ""
		}
		total += n
	}
	return fmt.Sprintf("%.2f%s in total", total, currencySuffix(e))
}

type addAttachmentArgs struct {
	ExpenseID   int64        `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	Attachments []Attachment `json:"attachments" jsonschema:"Files to attach"`
}

type downloadExpenseAttachmentArgs struct {
	ExpenseID    int64  `json:"expense_id" jsonschema:"Expense ID (see crunch_list_expenses)"`
	AttachmentID int64  `json:"attachment_id" jsonschema:"Attachment ID within the expense (0, 1, 2...; see crunch_get_expense)"`
	FileName     string `json:"filename,omitempty" jsonschema:"Attachment file name (looked up when omitted)"`
	SaveTo       string `json:"save_to,omitempty" jsonschema:"Also save the file in the server's CRUNCH_FILES_DIR: a directory (the file keeps its name) or a file path, absolute or relative to it. Existing files are never overwritten. Only works when the server sets CRUNCH_FILES_DIR"`
}

func summarizeExpenseFull(e Obj) Obj {
	out := crunch.SummarizeExpense(e)
	out["lines"] = mapItems(crunch.List(e, "expenseLineItems"), func(l Obj) Obj {
		return crunch.Compact(Obj{
			"id": crunch.ID(l, "id"), "type": crunch.Str(l, "expenseType"), "description": crunch.Str(l, "description"), "vat_type": crunch.Str(l, "vatType"),
			"gross": crunch.Money(l, "amount", "grossAmount"), "net": crunch.Money(l, "amount", "netAmount"), "vat": crunch.Money(l, "amount", "vatAmount"),
			"employee": crunch.Str(l, "employee", "displayableName"),
		})
	})
	out["payments"] = mapItems(crunch.List(e, "supplierPayments"), func(p Obj) Obj {
		return crunch.Compact(Obj{
			"id": crunch.ID(p, "id"), "date": crunch.Str(p, "date"), "amount": crunch.Money(p, "amount"),
			"method":       crunch.Str(p, "paymentTarget", "paymentMethod", "paymentMethodName"),
			"bank_account": firstNonEmpty(crunch.Str(p, "paymentTarget", "bankAccount", "displayableName"), crunch.Str(p, "paymentTarget", "bankAccount", "id")),
			"credit_card":  firstNonEmpty(crunch.Str(p, "paymentTarget", "creditCard", "displayableName"), crunch.Str(p, "paymentTarget", "creditCard", "id")),
			"person":       crunch.Str(p, "paymentTarget", "person", "displayableName"),
			"reconciled":   crunch.Bool(p, "reconciled"),
		})
	})
	out["attachment_files"] = mapItems(crunch.List(e, "attachments"), func(f Obj) Obj {
		return Obj{"id": crunch.ID(f, "id"), "filename": crunch.Str(f, "fileName")}
	})
	out["credit_notes"] = e["creditNotes"]
	out["editable"] = e["editable"]
	out["deletable"] = e["deletable"]
	out["period_open"] = e["expenseLedgerIsOpen"]
	out["recharged_to"] = crunch.Str(e, "rechargedClient", "name")
	return compactKeepFalse(out)
}

// compactKeepFalse is Compact without dropping false booleans, which matter for editable/deletable.
func compactKeepFalse(o Obj) Obj {
	keep := Obj{}
	for k, v := range o {
		if b, ok := v.(bool); ok && !b {
			keep[k] = false
		}
	}
	return merge(crunch.Compact(o), keep)
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// pence converts an amount to whole pence, so amounts compare exactly.
func pence(f float64) int64 { return int64(math.Round(f * 100)) }

// checkDuplicateExpense refuses an expense when the supplier already has one on the same
// date with the same gross amount and supplier reference. Crunch has no idempotency key, so
// a repeated or retried call would otherwise record the purchase twice.
func checkDuplicateExpense(ctx context.Context, cl *crunch.Client, body Obj, lines []LineItem) error {
	supplierID := crunch.Get(body, "supplier", "id")
	date, _ := body["postingDate"].(string)
	if supplierID == nil || date == "" {
		return nil // a supplier that doesn't exist yet has no expenses
	}
	var gross int64
	for _, l := range lines {
		gross += pence(l.GrossAmount.Float())
	}
	ref := strings.TrimSpace(crunch.Str(body, "supplierReference"))
	var res Obj
	q := crunch.Query{"supplierId": fmt.Sprint(supplierID), "startDate": date, "endDate": date, "page": 0, "size": 200}
	if err := cl.Get(ctx, "/expenses", q, &res); err != nil {
		return fmt.Errorf("could not check for an existing copy of this expense (%w); pass allow_duplicate=true to create it without the check", err)
	}
	var ids []string
	for _, e := range crunch.List(res, "content") {
		g, _ := crunch.Num(e, "amount", "grossAmount")
		if crunch.Str(e, "postingDate") == date && fmt.Sprint(crunch.Get(e, "supplier", "id")) == fmt.Sprint(supplierID) &&
			pence(g) == gross && strings.EqualFold(strings.TrimSpace(crunch.Str(e, "supplierReference")), ref) {
			ids = append(ids, crunch.Str(e, "id"))
		}
	}
	if len(ids) > 0 {
		return fmt.Errorf("this looks like a duplicate: expense %s already has the same supplier, date (%s), gross amount (%.2f) and supplier reference. Check it with crunch_get_expense; if this really is a separate purchase, call again with allow_duplicate=true", strings.Join(ids, ", "), date, float64(gross)/100)
	}
	return nil
}

func registerExpenses(c *Context) {
	cl := c.Client

	getExpense := func(ctx context.Context, id int64) (Obj, error) {
		var e Obj
		return e, cl.Get(ctx, path("/expenses/%d", id), nil, &e)
	}
	putExpense := func(ctx context.Context, id int64, body Obj) (Obj, error) {
		var e Obj
		return e, cl.Put(ctx, path("/expenses/%d", id), nil, pinID(body, id), &e)
	}

	add(c, Def{
		Toolset: "expenses", Name: "crunch_list_expenses", Title: "List expenses",
		Description: "List expenses (purchases, receipts and bills), newest first, filtered by supplier, expense type, date, payment date, payment method or whether a receipt is attached. Each result shows supplier, amounts, status, outstanding balance and payment method. Paged (up to 200 per page); use all=true to fetch every page.",
	}, func(ctx context.Context, a listExpensesArgs) (any, error) {
		var mapFn func(Obj) Obj
		if !a.Raw {
			mapFn = crunch.SummarizeExpense
		}
		return fetchPaged(ctx, cl, "/expenses", a.query(), a.PageArgs, a.ListArgs, "date,desc", mapFn)
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_get_expense", Title: "Get expense",
		Description: "Get one expense: its lines (types, VAT, amounts), payments, attachments, credit notes, and whether it can still be edited or deleted. raw=true returns the API object.",
	}, func(ctx context.Context, a getExpenseArgs) (any, error) {
		e, err := getExpense(ctx, a.ExpenseID)
		if err != nil || a.Raw {
			return e, err
		}
		return summarizeExpenseFull(e), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_get_expenses_total", Title: "Get expenses total",
		Description: "Total the expenses matching the filters (gross amount, plus under- and over-paid amounts) without listing them. Handy for \"how much did I spend on travel this year?\".",
	}, func(ctx context.Context, a expensesTotalArgs) (any, error) {
		q := a.query()
		q["status"] = a.Status
		var res Obj
		if err := cl.Get(ctx, "/expenses/total", q, &res); err != nil {
			return nil, err
		}
		return crunch.Compact(Obj{"gross": crunch.Money(res, "grossAmount"), "underpaid": crunch.Money(res, "underpaid"), "overpaid": crunch.Money(res, "overpaid")}), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_create_expense", Title: "Create expense",
		Description: "Record an expense: who it was from, the date, one or more lines (expense type, VAT type, gross amount), and optionally how it was paid and the receipt. " +
			"Look up valid values first: crunch_list_expense_types, crunch_list_vat_types, crunch_list_payment_methods, crunch_list_bank_accounts. The date must be in an open accounting period. " +
			"Refuses an expense that matches an existing one (same supplier, date, gross amount and supplier reference) unless allow_duplicate=true.",
		Gate: Write,
	}, func(ctx context.Context, a createExpenseArgs) (any, error) {
		if err := c.checkFields(a.Extra, true); err != nil {
			return nil, err
		}
		var files []Obj
		if len(a.Attachments) > 0 {
			var err error
			if files, err = attachmentsBody(ctx, c, a.Attachments, 0); err != nil {
				return nil, err
			}
		}
		body, newSupplier, err := a.body(ctx, cl, a.PostingDate)
		if err != nil {
			return nil, err
		}
		if len(a.Payments) > 0 {
			var payments []Obj
			for _, p := range a.Payments {
				payments = append(payments, p.body())
			}
			body["supplierPayments"] = payments
		}
		if files != nil {
			body["attachments"] = files
		}
		if !a.AllowDuplicate && !newSupplier { // a new supplier has no expenses
			if err := checkDuplicateExpense(ctx, cl, body, a.LineItems); err != nil {
				return nil, err
			}
		}
		supplier, _ := body["supplier"].(Obj)
		var created Obj
		if err := cl.Post(ctx, "/expenses", nil, merge(body, a.Extra), &created); err != nil {
			if newSupplier {
				err = a.leftBehind(err, supplier)
			}
			return nil, err
		}
		return summarizeExpenseFull(created), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_update_expense", Title: "Update expense",
		Description: "Change an expense. The current expense is fetched and only what you pass changes: posting_date, supplier, reference, note, or line_items (which replace all lines). " +
			"Payments and attachments are kept as they are; use crunch_add_expense_payment" + c.ifTool("crunch_remove_expense_payment", ", crunch_remove_expense_payment") + " and crunch_add_expense_attachment for those. Reconciled expenses and closed years can't be changed.",
		Gate: Write, Idempotent: true,
	}, func(ctx context.Context, a updateExpenseArgs) (any, error) {
		if err := c.checkFields(a.Changes, false); err != nil {
			return nil, err
		}
		current, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return nil, err
		}
		patch := set(Obj{}, "supplier", ref(a.SupplierID), "postingDate", a.PostingDate)
		if a.SupplierReference != nil {
			patch["supplierReference"] = *a.SupplierReference
		}
		if a.Note != nil {
			patch["note"] = *a.Note
		}
		if len(a.LineItems) > 0 {
			if patch["expenseLineItems"], err = lineItemsBody(ctx, cl, a.LineItems); err != nil {
				return nil, err
			}
		}
		if len(patch) == 0 && len(a.Changes) == 0 {
			return nil, errors.New("nothing to change")
		}
		body := deepMerge(deepMerge(current, patch), a.Changes)
		if err := c.checkKeepsEntries(current, body); err != nil {
			return nil, err
		}
		if err := checkKeepsPayments(current, body, "crunch_remove_expense_payment"); err != nil {
			return nil, err
		}
		updated, err := putExpense(ctx, a.ExpenseID, body)
		if err != nil {
			return nil, err
		}
		return summarizeExpenseFull(updated), nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_add_expense_payment", Title: "Record expense payment",
		Description: "Record that an expense was paid (fully or partly): date, amount, payment method and the bank account, credit card or director it was paid from. Existing payments are kept. " + duplicatePaymentHelp,
		Gate:        Write,
	}, func(ctx context.Context, a addExpensePaymentArgs) (any, error) {
		current, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return nil, err
		}
		if err := a.checkPayment(crunch.List(current, "supplierPayments"), a.Date, a.Amount, a.PaymentMethod); err != nil {
			return nil, err
		}
		payments, _ := current["supplierPayments"].([]any)
		current["supplierPayments"] = append(payments, a.Payment.body())
		outstanding, hasOutstanding := crunch.Num(current, "outstandingBalance")
		updated, err := putExpense(ctx, a.ExpenseID, current)
		if err != nil {
			return nil, err
		}
		out := summarizeExpenseFull(updated)
		if hasOutstanding && a.Amount.Float() > outstanding+0.005 {
			out["warning"] = fmt.Sprintf("The payment is more than the %.2f that was outstanding.", outstanding)
		}
		return out, nil
	})

	addConfirmed(c, Def{
		Toolset: "expenses", Name: "crunch_remove_expense_payment", Title: "Remove expense payment",
		Description: "Remove a payment from an expense (or all of its payments with all=true), leaving the expense itself (it becomes unpaid or part-paid). Reconciled payments can't be removed. See crunch_get_expense for payment IDs.",
		Gate:        Delete,
	}, func(ctx context.Context, a removeExpensePaymentArgs) (question, error) {
		if err := a.check(); err != nil {
			return question{}, err
		}
		e, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return question{}, err
		}
		removed, _, err := a.split(e)
		if err != nil {
			return question{}, err
		}
		what := fmt.Sprintf("expense %d%s%s", a.ExpenseID, prefixed(" from", named(crunch.Str(e, "supplier", "companyName"))), prefixed(" dated ", crunch.Str(e, "postingDate")))
		if a.All {
			return question{fmt.Sprintf("Remove all payments (%d%s) from %s? It will show as unpaid.", len(removed), prefixed(", ", paymentsTotal(removed, e)), what), e}, nil
		}
		p := removed[0]
		return question{fmt.Sprintf("Remove the %s payment%s from %s?", money(p, e, "amount"), prefixed(" dated ", crunch.Str(p, "date")), what), e}, nil
	}, func(ctx context.Context, a removeExpensePaymentArgs) (any, error) {
		if err := a.check(); err != nil {
			return nil, err
		}
		current, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return nil, err
		}
		if err := stillAsConfirmed(ctx, "expense", current); err != nil {
			return nil, err
		}
		removed, keep, err := a.split(current)
		if err != nil {
			return nil, err
		}
		current["supplierPayments"] = keep
		updated, err := putExpense(ctx, a.ExpenseID, current)
		if err != nil {
			return nil, err
		}
		return Obj{
			"removed": mapItems(removed, func(p Obj) Obj {
				return crunch.Compact(Obj{"id": crunch.ID(p, "id"), "date": crunch.Str(p, "date"), "amount": crunch.Money(p, "amount")})
			}),
			"expense": summarizeExpenseFull(updated),
		}, nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_add_expense_attachment", Title: "Attach receipt to expense",
		Description: "Attach one or more files (receipts, invoices) to an existing expense. Existing attachments are kept.",
		Gate:        Write,
	}, func(ctx context.Context, a addAttachmentArgs) (any, error) {
		if len(a.Attachments) == 0 {
			return nil, errors.New("give at least one attachment")
		}
		current, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return nil, err
		}
		existing, _ := current["attachments"].([]any)
		next := int64(0)
		for _, f := range crunch.Objs(existing) {
			if id, ok := crunch.ID(f, "id").(int64); ok && id >= next {
				next = id + 1
			}
		}
		files, err := attachmentsBody(ctx, c, a.Attachments, next)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			existing = append(existing, f)
		}
		current["attachments"] = existing
		updated, err := putExpense(ctx, a.ExpenseID, current)
		if err != nil {
			return nil, err
		}
		return Obj{"expense_id": a.ExpenseID, "attachments": mapItems(crunch.List(updated, "attachments"), func(f Obj) Obj {
			return Obj{"id": crunch.ID(f, "id"), "filename": crunch.Str(f, "fileName")}
		})}, nil
	})

	add(c, Def{
		Toolset: "expenses", Name: "crunch_download_expense_attachment", Title: "Download expense attachment",
		Description: "Download a receipt or other file attached to an expense. Images are returned so you can read them; other files (PDFs) come back as an embedded resource. Attachment IDs and names come from crunch_get_expense.",
		ReadOnly:    c.downloadReadOnly(),
	}, func(ctx context.Context, a downloadExpenseAttachmentArgs) (any, error) {
		name := a.FileName
		if name == "" {
			e, err := getExpense(ctx, a.ExpenseID)
			if err != nil {
				return nil, err
			}
			for _, f := range crunch.List(e, "attachments") {
				if crunch.ID(f, "id") == a.AttachmentID {
					name = crunch.Str(f, "fileName")
				}
			}
			if name == "" {
				return nil, fmt.Errorf("expense %d has no attachment %d", a.ExpenseID, a.AttachmentID)
			}
		}
		f, err := cl.GetFile(ctx, "/expenses/attachments", crunch.Query{"expenseId": a.ExpenseID, "attachmentId": a.AttachmentID, "fileName": name})
		if err != nil {
			return nil, err
		}
		if len(f.Data) == 0 {
			return nil, errors.New("the attachment is empty; it may have been uploaded without a data: URI prefix")
		}
		return fileResult(c, f, name, fmt.Sprintf("crunch://expenses/%d/attachments/%d", a.ExpenseID, a.AttachmentID), a.SaveTo)
	})

	addConfirmed(c, Def{
		Toolset: "expenses", Name: "crunch_delete_expense", Title: "Delete expense",
		Description: "Permanently delete an expense with its lines, payments and attachments. Not possible for reconciled expenses or those in a closed year.",
		Gate:        Delete,
	}, func(ctx context.Context, a expenseIDArgs) (question, error) {
		e, err := getExpense(ctx, a.ExpenseID)
		if err != nil {
			return question{}, err
		}
		return question{deleteQuestion("expense", crunch.Str(e, "supplier", "companyName"), a.ExpenseID,
			prefixed(" for ", money(e, e, "amount", "grossAmount"))+prefixed(" dated ", crunch.Str(e, "postingDate"))+", with its lines, payments and attachments"), e}, nil
	}, func(ctx context.Context, a expenseIDArgs) (any, error) {
		if err := cl.Delete(ctx, path("/expenses/%d", a.ExpenseID), nil, nil); err != nil {
			return nil, err
		}
		return Obj{"expense_id": a.ExpenseID, "deleted": true}, nil
	})
}
