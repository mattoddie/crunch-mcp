package tools

// Confirmations: tools whose changes can't be undone (issuing an invoice, deleting a
// record) ask the user directly through the MCP client (form elicitation) before going
// ahead, so the check doesn't rest on the model. The question travels as a multi
// round-trip result (SEP-2322): the first call returns the question and a signed
// request state, and the client calls again with the user's answer. For clients on
// older protocol versions the SDK turns this into an elicitation/create request, which
// needs a channel back to the client (stdio); over stateless HTTP they can't be asked.
// Clients that can't be asked must pass confirm: true instead.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

// confirmTTL is how long a question stays valid: an answer arriving later asks again.
const confirmTTL = 10 * time.Minute

// confirmKey is the input request ID of the question, and the name of its one field.
const confirmKey = "confirm"

// inputRequiredVersion is the protocol revision from which the question travels in the
// tool result instead of as a request from the server. Versions are dates (YYYY-MM-DD),
// so they compare as strings.
const inputRequiredVersion = "2026-07-28"

const confirmArgDescription = "Only for clients that can't ask the user themselves: must be true. Set it only once the user has agreed to this exact change"

const confirmDescription = " Asks the user to confirm first, showing what will change (or needs confirm: true when the client can't ask)."

const declinedNote = "The user did not confirm, so nothing was changed. Don't try again unless they ask."

// confirmState signs request states, so a client can't skip the question by sending an
// answer it was never asked for, or reuse one answer for a different call.
type confirmState struct{ key []byte }

func newConfirmState() *confirmState {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &confirmState{key: key}
}

func (s *confirmState) mac(tool string, args []byte, expiry int64) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write([]byte(tool))
	m.Write([]byte{0})
	m.Write(args)
	m.Write([]byte{0})
	var e [8]byte
	binary.BigEndian.PutUint64(e[:], uint64(expiry))
	m.Write(e[:])
	return m.Sum(nil)
}

// sign returns a request state for this tool and these arguments, valid for confirmTTL.
func (s *confirmState) sign(tool string, args []byte, now time.Time) string {
	expiry := now.Add(confirmTTL).Unix()
	var e [8]byte
	binary.BigEndian.PutUint64(e[:], uint64(expiry))
	enc := base64.RawURLEncoding
	return enc.EncodeToString(e[:]) + "." + enc.EncodeToString(s.mac(tool, args, expiry))
}

// verify reports whether state was signed for this tool and these arguments and hasn't expired.
func (s *confirmState) verify(state, tool string, args []byte, now time.Time) bool {
	exp, sum, ok := strings.Cut(state, ".")
	if !ok {
		return false
	}
	enc := base64.RawURLEncoding
	e, err := enc.DecodeString(exp)
	if err != nil || len(e) != 8 {
		return false
	}
	got, err := enc.DecodeString(sum)
	if err != nil {
		return false
	}
	expiry := int64(binary.BigEndian.Uint64(e))
	if now.Unix() > expiry {
		return false
	}
	return hmac.Equal(got, s.mac(tool, args, expiry))
}

// canonicalArgs returns a call's arguments without dry_run and confirm, with sorted keys,
// so the same call signs the same way on every round.
func canonicalArgs(raw json.RawMessage) []byte {
	args := parseArgs(raw)
	delete(args, "dry_run")
	delete(args, confirmKey)
	b, _ := json.Marshal(args)
	return b
}

// elicitAvailable reports whether the server can ask the user a form question.
func elicitAvailable(caps *mcp.ClientCapabilities, version string, statelessHTTP bool) bool {
	if caps == nil || caps.Elicitation == nil {
		return false
	}
	// Elicitation with neither mode listed means form, for older clients.
	if caps.Elicitation.Form == nil && caps.Elicitation.URL != nil {
		return false
	}
	return version >= inputRequiredVersion || !statelessHTTP
}

func (c *Context) canElicit(req *mcp.CallToolRequest) bool {
	return elicitAvailable(req.ClientCapabilities(), req.ProtocolVersion(), c.StatelessHTTP)
}

func addConfirmArg(s *jsonschema.Schema) {
	if s.Properties == nil {
		s.Properties = map[string]*jsonschema.Schema{}
	}
	s.Properties[confirmKey] = &jsonschema.Schema{Type: "boolean", Description: confirmArgDescription}
}

// confirmStep decides what a confirmed tool does with this call. proceed means run the
// handler; otherwise res is the result to return (the question, the refusal or the error).
func (c *Context) confirmStep(ctx context.Context, d Def, req *mcp.CallToolRequest, ask func(context.Context) (string, error)) (res *mcp.CallToolResult, proceed bool) {
	args := parseArgs(req.Params.Arguments)
	if args["dry_run"] == true {
		return nil, true
	}
	if !c.canElicit(req) {
		if args[confirmKey] == true {
			return nil, true
		}
		return errorResult(fmt.Errorf("%s needs the user's confirmation, and this client can't ask them. Tell the user exactly what will happen, and call again with confirm: true only once they agree", strings.ToLower(d.Title[:1])+d.Title[1:])), false
	}
	canonical := canonicalArgs(req.Params.Arguments)
	now := time.Now()
	if answer, ok := req.Params.InputResponses[confirmKey].(*mcp.ElicitResult); ok && c.confirm.verify(req.Params.RequestState, d.Name, canonical, now) {
		if answer.Action == "accept" && answer.Content[confirmKey] == true {
			return nil, true
		}
		action := answer.Action
		if action == "accept" {
			action = "decline"
		}
		return textResult(Obj{"done": false, "user_answer": action, "note": declinedNote}), false
	}
	question, err := ask(ctx)
	if err != nil {
		return errorResult(err), false
	}
	return &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{confirmKey: &mcp.ElicitParams{
			Message: question,
			RequestedSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					confirmKey: {Type: "boolean", Title: "Confirm", Description: "Tick to go ahead", Default: json.RawMessage("false")},
				},
				Required: []string{confirmKey},
			},
		}},
		RequestState: c.confirm.sign(d.Name, canonical, now),
	}, false
}

func errorResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "Error: " + err.Error()}}, IsError: true}
}

// fetch gets one Crunch record, for a confirmation question.
func fetch(ctx context.Context, c *Context, p string) (Obj, error) {
	var o Obj
	return o, c.Client.Get(ctx, p, nil, &o)
}

// amount formats a money value for a question: 1200 → "1200.00", with the currency when
// it isn't sterling.
func amount(o Obj, field ...string) string {
	n, ok := crunch.Num(o, field...)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%.2f", n)
}

// named returns ` "name"` for a question, or "" when the record has no name.
func named(name string) string {
	if name == "" {
		return ""
	}
	return fmt.Sprintf(" %q", name)
}

// deleteQuestion asks to delete a record, naming it.
func deleteQuestion(kind, name string, id any, extra string) string {
	return fmt.Sprintf("Delete the %s%s (id %v)%s? This can't be undone.", kind, named(name), id, extra)
}

// currencySuffix is " EUR" (the record's currency) for anything but sterling.
func currencySuffix(o Obj) string {
	cur := crunch.Str(o, "currency")
	if cur == "" || cur == "POUND_STERLING" {
		return ""
	}
	return " " + cur
}

// prefixed returns prefix+s, or "" when s is empty, so questions read well when a record
// lacks a field.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}
