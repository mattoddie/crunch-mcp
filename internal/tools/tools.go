// Package tools defines crunch-mcp's MCP tools and prompts.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

// Obj is a JSON object from the API.
type Obj = crunch.Obj

// Gate is the setting a tool needs before it is registered.
type Gate int

const (
	Read   Gate = iota // always registered
	Write              // CRUNCH_ALLOW_WRITES
	Delete             // CRUNCH_ALLOW_WRITES and CRUNCH_ALLOW_DELETES
	Email              // CRUNCH_ALLOW_WRITES and CRUNCH_ALLOW_EMAIL
)

func (g Gate) String() string {
	return [...]string{"read", "write", "delete", "email"}[g]
}

// Context is shared by the tool definitions.
type Context struct {
	Server *mcp.Server
	Client *crunch.Client
	config.Tools
	// Registered records each registered tool's toolset and gate, for the docs generator.
	Registered map[string]Info
	// guarded holds the tools that change things: they take dry_run and are audited.
	guarded map[string]guard
	audit   *auditLog
	// available holds every tool registered under these settings, found by a first pass
	// over the definitions (probe), so descriptions can mention only tools that exist.
	available map[string]bool
	probe     bool
	// confirm signs the request state of confirmation questions (see confirm.go).
	confirm *confirmState
}

// ifTool returns text when the named tool is registered under the current settings and ""
// otherwise. Descriptions use it to point at a tool behind another gate or toolset, so a
// model is never sent to a tool it can't call.
func (c *Context) ifTool(name, text string) string {
	if c.available[name] {
		return text
	}
	return ""
}

// enabled reports whether a tool in toolset with gate g is registered under the current settings.
func (c *Context) enabled(toolset string, g Gate) bool {
	if !c.Toolsets[toolset] {
		return false
	}
	switch g {
	case Write:
		return c.AllowWrites
	case Delete:
		return c.AllowWrites && c.AllowDeletes
	case Email:
		return c.AllowWrites && c.AllowEmail
	}
	return true
}

// Info describes a registered tool.
type Info struct {
	Toolset string
	Gate    Gate
}

// Def describes a tool.
type Def struct {
	Toolset     string
	Name        string
	Title       string
	Description string
	Gate        Gate
	// ReadOnly overrides the readOnlyHint annotation (defaults to Gate == Read).
	ReadOnly *bool
	// Destructive overrides the destructiveHint annotation (defaults to Gate == Delete).
	Destructive *bool
	Idempotent  bool
	// OpenWorld marks tools that reach outside Crunch, such as emailing a customer.
	OpenWorld bool
	// Enums restricts string arguments to fixed values, keyed by argument name.
	Enums map[string][]string
	// Writes marks a Read-gated tool that can still change things (the raw request tool
	// with writes enabled), so it gets dry_run and the audit log like Write tools.
	Writes bool
	// Reads, for a tool that changes things, reports whether a call's arguments only
	// read; such calls are left out of the audit log.
	Reads func(args map[string]any) bool
	// Audited logs calls of a Read-gated tool that changes the server's own state rather
	// than Crunch's (logging in), without giving it dry_run.
	Audited bool
}

// Money is an amount given as a number (120) or a decimal string ("120.00"), with at most
// two decimal places. It is sent to Crunch as a JSON number.
type Money string

var (
	moneyRe    = regexp.MustCompile(`^-?\d+(\.\d{1,2})?$`)
	quantityRe = regexp.MustCompile(`^-?\d+(\.\d{1,4})?$`)
)

// UnmarshalJSON accepts numbers and decimal strings in pounds and pence. Exponents and
// fractions of a penny are refused rather than rounded, so what is sent is what was meant.
func (m *Money) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if !moneyRe.MatchString(s) {
		return fmt.Errorf("%q is not an amount; use a number with at most two decimal places, like 120.00", s)
	}
	*m = Money(s)
	return nil
}

// Quantity is a quantity on an invoice line, with at most four decimal places.
type Quantity string

// UnmarshalJSON accepts numbers and decimal strings.
func (q *Quantity) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if !quantityRe.MatchString(s) {
		return fmt.Errorf("%q is not a quantity; use a number with at most four decimal places, like 1.5", s)
	}
	*q = Quantity(s)
	return nil
}

// MarshalJSON sends the quantity as a JSON number.
func (q Quantity) MarshalJSON() ([]byte, error) {
	if q == "" {
		return []byte("null"), nil
	}
	return []byte(q), nil
}

// MarshalJSON sends the amount as a JSON number.
func (m Money) MarshalJSON() ([]byte, error) {
	if m == "" {
		return []byte("null"), nil
	}
	return []byte(m), nil
}

// Float returns the amount as a float64.
func (m Money) Float() float64 {
	f, _ := json.Number(m).Float64()
	return f
}

// Date is a YYYY-MM-DD date.
type Date = string

var typeSchemas = map[reflect.Type]*jsonschema.Schema{
	reflect.TypeFor[Money]():    {Types: []string{"number", "string"}, Pattern: moneyRe.String()},
	reflect.TypeFor[Quantity](): {Types: []string{"number", "string"}, Pattern: quantityRe.String()},
}

const datePattern = `^\d{4}-\d{2}-\d{2}$`

func boolPtr(b bool) *bool { return &b }

// schemaFor infers the input schema from In: descriptions come from `jsonschema` tags, optional
// fields have `omitempty`, fields named *date* get a date pattern, and Enums become enum lists.
func schemaFor[In any](d Def) *jsonschema.Schema {
	s, err := jsonschema.For[In](&jsonschema.ForOptions{TypeSchemas: typeSchemas})
	if err != nil {
		panic(fmt.Sprintf("tool %s: %v", d.Name, err))
	}
	var walk func(*jsonschema.Schema)
	walk = func(s *jsonschema.Schema) {
		if s == nil {
			return
		}
		// Optional pointer and slice fields infer as ["null", T]; plain T reads better, and omitting the argument is how to leave it out.
		if len(s.Types) == 2 && contains(s.Types, "null") {
			for _, t := range s.Types {
				if t != "null" {
					s.Type, s.Types = t, nil
				}
			}
		}
		for name, p := range s.Properties {
			if (name == "date" || strings.HasSuffix(name, "_date") || strings.HasPrefix(name, "date_")) && (p.Type == "string" || contains(p.Types, "string")) {
				p.Pattern = datePattern
			}
			if values, ok := d.Enums[name]; ok {
				p.Enum = nil
				for _, v := range values {
					p.Enum = append(p.Enum, v)
				}
			}
			walk(p)
			walk(p.Items)
		}
	}
	walk(s)
	return s
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// Result lets a handler return a fully formed tool result (e.g. with file content) instead of JSON.
type Result struct{ *mcp.CallToolResult }

// textResult renders a handler's value as indented JSON.
func textResult(v any) *mcp.CallToolResult {
	if r, ok := v.(Result); ok {
		return r.CallToolResult
	}
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		b = []byte(fmt.Sprintf("%v", v))
	}
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}
}

// add registers a tool if its toolset and gate are enabled.
func add[In any](c *Context, d Def, h func(ctx context.Context, in In) (any, error)) {
	register(c, d, nil, h)
}

// addConfirmed registers a tool that asks the user to confirm before it changes anything:
// ask returns the question, describing what will happen, with the record it describes
// (fetched fresh each time; a yes only counts while it's unchanged). Ask should refuse
// calls the handler would refuse, so the user isn't asked about a change that can't
// happen. Clients that can't ask the user must pass confirm: true instead. Dry runs never ask.
func addConfirmed[In any](c *Context, d Def, ask func(ctx context.Context, in In) (question, error), h func(ctx context.Context, in In) (any, error)) {
	register(c, d, ask, h)
}

func register[In any](c *Context, d Def, ask func(ctx context.Context, in In) (question, error), h func(ctx context.Context, in In) (any, error)) {
	if !c.enabled(d.Toolset, d.Gate) {
		return
	}
	if c.probe {
		c.available[d.Name] = true
		return
	}
	readOnly := d.Gate == Read
	if d.ReadOnly != nil {
		readOnly = *d.ReadOnly
	}
	ann := &mcp.ToolAnnotations{Title: d.Title, ReadOnlyHint: readOnly, IdempotentHint: d.Idempotent, OpenWorldHint: boolPtr(d.OpenWorld)}
	if !readOnly {
		ann.DestructiveHint = boolPtr(d.Gate == Delete)
		if d.Destructive != nil {
			ann.DestructiveHint = d.Destructive
		}
	}
	schema := schemaFor[In](d)
	guarded := d.Gate != Read || d.Writes
	if guarded {
		addDryRunArg(schema)
		if c.guarded == nil {
			c.guarded = map[string]guard{}
		}
		c.guarded[d.Name] = guard{reads: d.Reads}
	} else if d.Audited {
		if c.guarded == nil {
			c.guarded = map[string]guard{}
		}
		c.guarded[d.Name] = guard{}
	}
	if ask != nil {
		addConfirmArg(schema)
		d.Description += confirmDescription
	}
	tool := &mcp.Tool{Name: d.Name, Title: d.Title, Description: d.Description, Annotations: ann, InputSchema: schema}
	mcp.AddTool(c.Server, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (*mcp.CallToolResult, any, error) {
		if ask != nil {
			var res *mcp.CallToolResult
			var proceed bool
			ctx, res, proceed = c.confirmStep(ctx, d, req, func(ctx context.Context) (question, error) { return ask(ctx, in) })
			if !proceed {
				return res, nil, nil
			}
		}
		out, err := h(ctx, in)
		if guarded {
			out, err = dryRunResult(ctx, out, err)
		}
		if err != nil {
			return errorResult(err), nil, nil
		}
		return textResult(out), nil, nil
	})
	if c.Registered != nil {
		c.Registered[d.Name] = Info{Toolset: d.Toolset, Gate: d.Gate}
	}
}

// NoArgs is the input of tools without arguments.
type NoArgs struct{}
