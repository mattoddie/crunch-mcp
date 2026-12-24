package httpserver

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch"
	"github.com/mattoddie/crunch-mcp/internal/crunch/crunchtest"
	"github.com/mattoddie/crunch-mcp/internal/tools"
)

// Over stateless HTTP the question and the answer are separate requests: a current client
// is asked, and an older one, which can't be, needs confirm: true.
func TestConfirmOverHTTP(t *testing.T) {
	for _, tc := range []struct {
		name, version, action string
		args                  map[string]any
		asked                 int
		isError, deleted      bool
	}{
		{"current client accepts", "", "accept", map[string]any{"client_id": 4}, 1, false, true},
		{"current client declines", "", "decline", map[string]any{"client_id": 4}, 1, false, false},
		{"older client", "2025-11-25", "accept", map[string]any{"client_id": 4}, 0, true, false},
		{"older client with confirm", "2025-11-25", "accept", map[string]any{"client_id": 4, "confirm": true}, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := crunchtest.New()
			t.Cleanup(m.Server.Close)
			m.On("GET", "/clients/4", crunchtest.JSON(map[string]any{"id": 4, "name": "Example Customer Ltd"}))
			cfg := m.Config(filepath.Join(t.TempDir(), "tokens.json"))
			cfg.AccessToken = crunchtest.AccessToken
			client, err := crunch.New(cfg)
			if err != nil {
				t.Fatal(err)
			}
			opts := config.AllTools()
			opts.StatelessHTTP = true
			srv := httptest.NewServer(Handler(config.HTTP{}, tools.NewServer(client, opts, nil)))
			t.Cleanup(srv.Close)

			asked := 0
			c := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, &mcp.ClientOptions{
				ElicitationHandler: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked++
					return &mcp.ElicitResult{Action: tc.action, Content: map[string]any{"confirm": tc.action == "accept"}}, nil
				}})
			ctx := context.Background()
			session, err := c.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: srv.URL + "/mcp", DisableStandaloneSSE: true},
				&mcp.ClientSessionOptions{ProtocolVersion: tc.version})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { session.Close() })
			res, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "crunch_delete_client", Arguments: tc.args})
			if err != nil {
				t.Fatal(err)
			}
			if deleted := m.Last("DELETE") != nil; asked != tc.asked || res.IsError != tc.isError || deleted != tc.deleted {
				t.Fatalf("asked %d, error %v, deleted %v; want %d, %v, %v", asked, res.IsError, deleted, tc.asked, tc.isError, tc.deleted)
			}
		})
	}
}
