package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/config"
)

// confirmFixture is an MCP session with one confirmed test tool, "test_change".
type confirmFixture struct {
	session *mcp.ClientSession
	mu      sync.Mutex
	ran     int      // times the tool's handler ran
	asked   []string // elicitation messages the client was shown
}

type confirmTestArgs struct {
	ID int `json:"id" jsonschema:"Record ID"`
}

// newConfirmFixture connects a client that answers every question with answer (nil: the
// client has no elicitation support).
func newConfirmFixture(t *testing.T, answer *mcp.ElicitResult, auditLog ...string) *confirmFixture {
	t.Helper()
	f := &confirmFixture{}
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	opts := config.Tools{AllowWrites: true, Toolsets: map[string]bool{"test": true}}
	c := &Context{Server: s, Tools: opts, guarded: map[string]guard{}, available: map[string]bool{}, confirm: newConfirmState()}
	if len(auditLog) > 0 {
		c.audit = newAuditLog(auditLog[0])
	}
	s.AddReceivingMiddleware(c.guardMiddleware)
	addConfirmed(c, Def{Toolset: "test", Name: "test_change", Title: "Change record", Gate: Write},
		func(_ context.Context, in confirmTestArgs) (string, error) {
			return "Change record " + jsonString(in.ID) + "?", nil
		},
		func(_ context.Context, in confirmTestArgs) (any, error) {
			f.mu.Lock()
			f.ran++
			f.mu.Unlock()
			return Obj{"changed": in.ID}, nil
		})
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	if _, err := s.Connect(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	var copts *mcp.ClientOptions
	if answer != nil {
		copts = &mcp.ClientOptions{ElicitationHandler: func(_ context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
			f.mu.Lock()
			f.asked = append(f.asked, req.Params.Message)
			f.mu.Unlock()
			return answer, nil
		}}
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, copts).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	f.session = session
	return f
}

func jsonString(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (f *confirmFixture) call(t *testing.T, args map[string]any) (*mcp.CallToolResult, Obj) {
	t.Helper()
	res, err := f.session.CallTool(context.Background(), &mcp.CallToolParams{Name: "test_change", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	var out Obj
	if len(res.Content) > 0 {
		if tc, ok := res.Content[0].(*mcp.TextContent); ok {
			_ = json.Unmarshal([]byte(tc.Text), &out)
		}
	}
	return res, out
}

func (f *confirmFixture) text(res *mcp.CallToolResult) string {
	if len(res.Content) == 0 {
		return ""
	}
	tc, _ := res.Content[0].(*mcp.TextContent)
	if tc == nil {
		return ""
	}
	return tc.Text
}

func accept(confirm bool) *mcp.ElicitResult {
	return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": confirm}}
}

func TestConfirmAccept(t *testing.T) {
	f := newConfirmFixture(t, accept(true))
	res, out := f.call(t, map[string]any{"id": 7})
	if res.IsError {
		t.Fatalf("error: %s", f.text(res))
	}
	if f.ran != 1 {
		t.Fatalf("handler ran %d times, want 1", f.ran)
	}
	if len(f.asked) != 1 || f.asked[0] != "Change record 7?" {
		t.Fatalf("asked %q", f.asked)
	}
	if out["changed"] != float64(7) {
		t.Fatalf("result %v", out)
	}
}

func TestConfirmDecline(t *testing.T) {
	for _, action := range []string{"decline", "cancel"} {
		t.Run(action, func(t *testing.T) {
			f := newConfirmFixture(t, &mcp.ElicitResult{Action: action})
			res, out := f.call(t, map[string]any{"id": 7})
			if res.IsError {
				t.Fatalf("error: %s", f.text(res))
			}
			if f.ran != 0 {
				t.Fatal("handler ran after the user said no")
			}
			if out["user_answer"] != action || out["done"] != false {
				t.Fatalf("result %v", out)
			}
		})
	}
}

func TestConfirmAcceptUnticked(t *testing.T) {
	f := newConfirmFixture(t, accept(false))
	_, out := f.call(t, map[string]any{"id": 7})
	if f.ran != 0 {
		t.Fatal("handler ran without the box ticked")
	}
	if out["user_answer"] != "decline" {
		t.Fatalf("result %v", out)
	}
}

func TestConfirmDryRunSkipsQuestion(t *testing.T) {
	f := newConfirmFixture(t, accept(true))
	res, _ := f.call(t, map[string]any{"id": 7, "dry_run": true})
	if res.IsError {
		t.Fatalf("error: %s", f.text(res))
	}
	if len(f.asked) != 0 {
		t.Fatalf("asked %q in a dry run", f.asked)
	}
}

func TestConfirmNoElicitationNeedsArg(t *testing.T) {
	f := newConfirmFixture(t, nil)
	res, _ := f.call(t, map[string]any{"id": 7})
	if !res.IsError || !strings.Contains(f.text(res), "confirm: true") {
		t.Fatalf("want an error asking for confirm: true, got %q", f.text(res))
	}
	if f.ran != 0 {
		t.Fatal("handler ran without confirmation")
	}
	res, _ = f.call(t, map[string]any{"id": 7, "confirm": true})
	if res.IsError || f.ran != 1 {
		t.Fatalf("with confirm: true: ran %d, %q", f.ran, f.text(res))
	}
}

func TestConfirmArgDoesNotSkipQuestion(t *testing.T) {
	f := newConfirmFixture(t, &mcp.ElicitResult{Action: "decline"})
	f.call(t, map[string]any{"id": 7, "confirm": true})
	if len(f.asked) != 1 || f.ran != 0 {
		t.Fatalf("asked %d times, ran %d: confirm: true must not skip the question", len(f.asked), f.ran)
	}
}

func TestConfirmStatelessLegacyCannotAsk(t *testing.T) {
	form := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{}}
	urlOnly := &mcp.ClientCapabilities{Elicitation: &mcp.ElicitationCapabilities{URL: &mcp.URLElicitationCapabilities{}}}
	for _, tc := range []struct {
		name      string
		caps      *mcp.ClientCapabilities
		version   string
		stateless bool
		want      bool
	}{
		{"stdio legacy", form, "2025-11-25", false, true},
		{"http legacy", form, "2025-11-25", true, false},
		{"http current", form, "2026-07-28", true, true},
		{"no capability", &mcp.ClientCapabilities{}, "2026-07-28", false, false},
		{"nil capabilities", nil, "2026-07-28", false, false},
		{"url only", urlOnly, "2026-07-28", false, false},
		{"unknown version over http", form, "", true, false},
	} {
		if got := elicitAvailable(tc.caps, tc.version, tc.stateless); got != tc.want {
			t.Errorf("%s: elicitAvailable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestConfirmStateBoundToArgs(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	state := s.sign("crunch_delete_client", []byte(`{"client_id":1}`), now)
	if !s.verify(state, "crunch_delete_client", []byte(`{"client_id":1}`), now) {
		t.Fatal("matching call refused")
	}
	if s.verify(state, "crunch_delete_client", []byte(`{"client_id":2}`), now) {
		t.Fatal("state accepted for other arguments")
	}
	if s.verify(state, "crunch_delete_supplier", []byte(`{"client_id":1}`), now) {
		t.Fatal("state accepted for another tool")
	}
}

func TestConfirmForgedState(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	args := []byte(`{"client_id":1}`)
	state := s.sign("t", args, now)
	for _, forged := range []string{"", "x", state + "A", strings.Replace(state, ".", ".A", 1), newConfirmState().sign("t", args, now)} {
		if s.verify(forged, "t", args, now) {
			t.Errorf("forged state %q accepted", forged)
		}
	}
}

func TestConfirmExpiredState(t *testing.T) {
	s := newConfirmState()
	now := time.Now()
	state := s.sign("t", nil, now)
	if !s.verify(state, "t", nil, now.Add(9*time.Minute)) {
		t.Fatal("refused within 10 minutes")
	}
	if s.verify(state, "t", nil, now.Add(11*time.Minute)) {
		t.Fatal("accepted after 10 minutes")
	}
}

func TestCanonicalArgsIgnoresConfirmAndDryRun(t *testing.T) {
	a := canonicalArgs(json.RawMessage(`{"b":1,"a":2,"confirm":true}`))
	b := canonicalArgs(json.RawMessage(`{"a":2,"dry_run":false,"b":1}`))
	if string(a) != string(b) {
		t.Fatalf("%s != %s", a, b)
	}
}

func TestConfirmAuditsQuestion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "audit.log")
	f := newConfirmFixture(t, &mcp.ElicitResult{Action: "decline"}, path)
	f.call(t, map[string]any{"id": 7})
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 2 || !strings.Contains(lines[0], `"outcome":"asked_user"`) || !strings.Contains(lines[1], `"outcome":"ok"`) {
		t.Fatalf("audit log:\n%s", b)
	}
}
