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
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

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

// question is what a confirmed tool asks: the text shown to the user, and the record it
// describes. An answer only counts while both are unchanged, so the user can't approve
// one version of a record and have another one changed.
type question struct {
	Text   string
	Record any
}

// digest identifies the question and the record as they were when the user was asked.
// It covers the whole record, which only works because Crunch returns the same JSON for
// an unchanged record: checked against the live API (invoices and expenses, attachments
// included, which carry a file name but no signed link), with no timestamps or
// per-request values. A field like that would make every yes fail and ask again.
func (q question) digest() []byte {
	h := sha256.New()
	h.Write([]byte(q.Text))
	h.Write([]byte{0})
	b, _ := json.Marshal(q.Record) // map keys are sorted, so the same record hashes the same
	h.Write(b)
	return h.Sum(nil)
}

// nonceLen is the length of the random value that makes each request state single-use.
const nonceLen = 16

// confirmState signs request states, so a client can't skip the question by sending an
// answer it was never asked for, reuse one answer for a different call or a changed
// record, or send the same answer twice.
type confirmState struct {
	key  []byte
	mu   sync.Mutex
	used map[string]int64 // nonces of answers already acted on, with their expiry
}

func newConfirmState() *confirmState {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return &confirmState{key: key, used: map[string]int64{}}
}

func (s *confirmState) mac(tool string, args, digest, nonce []byte, expiry int64) []byte {
	m := hmac.New(sha256.New, s.key)
	for _, part := range [][]byte{[]byte(tool), args, digest, nonce} {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(part)))
		m.Write(n[:])
		m.Write(part)
	}
	var e [8]byte
	binary.BigEndian.PutUint64(e[:], uint64(expiry))
	m.Write(e[:])
	return m.Sum(nil)
}

// sign returns a single-use request state for this call and question, valid for confirmTTL.
func (s *confirmState) sign(tool string, args, digest []byte, now time.Time) string {
	expiry := now.Add(confirmTTL).Unix()
	head := make([]byte, 8+nonceLen)
	binary.BigEndian.PutUint64(head, uint64(expiry))
	if _, err := rand.Read(head[8:]); err != nil {
		panic(err)
	}
	enc := base64.RawURLEncoding
	return enc.EncodeToString(head) + "." + enc.EncodeToString(s.mac(tool, args, digest, head[8:], expiry))
}

// redeem reports whether state was signed for this call and question, hasn't expired and
// hasn't been redeemed before, and marks it redeemed, so one answer acts only once.
func (s *confirmState) redeem(state, tool string, args, digest []byte, now time.Time) bool {
	h, sum, ok := strings.Cut(state, ".")
	if !ok {
		return false
	}
	enc := base64.RawURLEncoding
	head, err := enc.DecodeString(h)
	if err != nil || len(head) != 8+nonceLen {
		return false
	}
	got, err := enc.DecodeString(sum)
	if err != nil {
		return false
	}
	expiry, nonce := int64(binary.BigEndian.Uint64(head)), head[8:]
	if now.Unix() > expiry || !hmac.Equal(got, s.mac(tool, args, digest, nonce, expiry)) {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, exp := range s.used {
		if now.Unix() > exp {
			delete(s.used, n) // expired states are refused anyway
		}
	}
	if _, seen := s.used[string(nonce)]; seen {
		return false
	}
	s.used[string(nonce)] = expiry
	return true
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

// confirmedKey is the context key under which a handler finds the question the user
// said yes to (see stillAsConfirmed).
type confirmedKey struct{}

// stillAsConfirmed refuses a change when the user said yes to a question about a record
// that has changed since: for handlers that fetch the record again before changing it.
func stillAsConfirmed(ctx context.Context, kind string, current any) error {
	confirmed, ok := ctx.Value(confirmedKey{}).(question)
	if !ok {
		return nil
	}
	if !bytes.Equal(recordJSON(confirmed.Record), recordJSON(current)) {
		return fmt.Errorf("the %s changed after the user confirmed, so nothing was changed. Call the tool again to ask them about it as it is now", kind)
	}
	return nil
}

func recordJSON(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

// confirmStep decides what a confirmed tool does with this call. proceed means run the
// handler, with ctx (which carries the confirmed question, if any); otherwise res is the
// result to return (the question, the refusal or the error).
func (c *Context) confirmStep(ctx context.Context, d Def, req *mcp.CallToolRequest, ask func(context.Context) (question, error)) (_ context.Context, res *mcp.CallToolResult, proceed bool) {
	args := parseArgs(req.Params.Arguments)
	if args["dry_run"] == true {
		return ctx, nil, true
	}
	call := crunch.CallFrom(ctx)
	if !c.canElicit(req) {
		if args[confirmKey] == true {
			call.SetConfirmation("argument")
			return ctx, nil, true
		}
		return ctx, errorResult(fmt.Errorf("%s needs the user's confirmation, and this client can't ask them. Tell the user exactly what will happen, and call again with confirm: true only once they agree", lowerFirst(firstNonEmpty(d.Title, d.Name)))), false
	}
	answer, answered := req.Params.InputResponses[confirmKey].(*mcp.ElicitResult)
	if answered && (answer.Action != "accept" || answer.Content[confirmKey] != true) {
		// Nothing changes on a no, so it needs no checks.
		action := answer.Action
		if action == "accept" {
			action = "decline"
		}
		call.SetConfirmation("declined")
		return ctx, textResult(Obj{"done": false, "user_answer": action, "note": declinedNote}), false
	}
	// Ask builds the question from the record as it is now, on the answer too: a yes only
	// counts for the question the user saw, about the record as it was then.
	q, err := ask(ctx)
	if err != nil {
		return ctx, errorResult(err), false
	}
	canonical := canonicalArgs(req.Params.Arguments)
	now := time.Now()
	if answered && c.confirm.redeem(req.Params.RequestState, d.Name, canonical, q.digest(), now) {
		call.SetConfirmation("user")
		return context.WithValue(ctx, confirmedKey{}, q), nil, true
	}
	// No answer yet, or a yes that doesn't count (the record changed, it expired, or it was
	// already used): ask, again if need be.
	call.SetConfirmation("asked")
	return ctx, &mcp.CallToolResult{
		InputRequests: mcp.InputRequestMap{confirmKey: &mcp.ElicitParams{
			Message: q.Text,
			RequestedSchema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					confirmKey: {Type: "boolean", Title: "Confirm", Description: "Tick to go ahead", Default: json.RawMessage("false")},
				},
				Required: []string{confirmKey},
			},
		}},
		RequestState: c.confirm.sign(d.Name, canonical, q.digest(), now),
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

// money formats an amount for a question: 1200 → "1200.00", followed by the currency of
// the record cur when it isn't sterling ("1200.00 EUR"). It's "" when there's no amount.
func money(o, cur Obj, field ...string) string {
	n, ok := crunch.Num(o, field...)
	if !ok {
		return ""
	}
	return fmt.Sprintf("%.2f", n) + currencySuffix(cur)
}

// lowerFirst lower-cases the first letter of s, for a title used mid-sentence.
func lowerFirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if r == utf8.RuneError {
		return s
	}
	return string(unicode.ToLower(r)) + s[n:]
}

// maxNameLen is how many characters of a name a question shows.
const maxNameLen = 100

// named returns ` "name"` for a question, or "" when the record has no name. The model can
// set names, so they're quoted, with line breaks escaped, and cut short: a name can't pass
// for the question's own words or push the amount out of sight.
func named(name string) string {
	if name == "" {
		return ""
	}
	if r := []rune(name); len(r) > maxNameLen {
		name = string(r[:maxNameLen]) + "…"
	}
	return fmt.Sprintf(" %q", name)
}

// deleteQuestion asks to delete a record, naming it.
func deleteQuestion(kind, name string, id any, extra string) string {
	return fmt.Sprintf("Delete the %s%s (id %v)%s? This can't be undone.", kind, named(name), id, extra)
}

// currencySuffix is " EUR" (the record's currency) for anything but sterling.
func currencySuffix(o Obj) string {
	return prefixed(" ", crunch.Currency(o))
}

// inBrackets returns ` (label value)`, or "" when value is empty.
func inBrackets(label, value string) string {
	if value == "" {
		return ""
	}
	return fmt.Sprintf(" (%s %s)", label, value)
}

// prefixed returns prefix+s, or "" when s is empty, so questions read well when a record
// lacks a field.
func prefixed(prefix, s string) string {
	if s == "" {
		return ""
	}
	return prefix + s
}
