package tools

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mattoddie/crunch-mcp/internal/config"
	"github.com/mattoddie/crunch-mcp/internal/crunch/crunchtest"
)

// attachmentServer serves attachment downloads for every host name: the test transport
// dials it whatever the URL's host, so the allowlist sees real-looking host names.
func attachmentServer(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	addr := srv.Listener.Addr().String()
	prev := attachmentTransport
	attachmentTransport = &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
	}
	t.Cleanup(func() { attachmentTransport = prev })
}

func attachFromURL(env *testEnv, u string) (string, Obj) {
	args := map[string]any{"invoice_id": 500, "attachments": []any{map[string]any{"filename": "timesheet", "url": u}}}
	res := env.raw("crunch_add_invoice_attachment", args)
	if res.IsError {
		return text(res), nil
	}
	return "", env.mock.Last("PUT").Body.(Obj)
}

func TestAttachmentURL(t *testing.T) {
	pdf := []byte("%PDF-1.7 fake timesheet")
	attachmentServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file":
			w.Header().Set("Content-Type", "application/pdf; qs=0.9")
			w.Write(pdf)
		case "/to-allowed":
			http.Redirect(w, r, "https://other.sharepoint.com/file", http.StatusFound)
		case "/to-elsewhere":
			http.Redirect(w, r, "https://attacker.example.com/file", http.StatusFound)
		case "/to-http":
			http.Redirect(w, r, "http://contoso.sharepoint.com/file", http.StatusFound)
		case "/big":
			w.Write(make([]byte, maxUploadBytes+1))
		case "/page":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Write([]byte("<html>Sign in</html>"))
		default:
			http.NotFound(w, r)
		}
	})
	env := newEnv(t)
	env.mock.On("GET", "/invoices/500", crunchtest.JSON(jsonObj(t, invoiceFixture)))

	// Allowed host, and a redirect that stays on the list: downloaded, MIME type from Content-Type.
	for _, u := range []string{"https://contoso.sharepoint.com/file", "https://contoso.sharepoint.com/to-allowed"} {
		msg, body := attachFromURL(env, u)
		if msg != "" {
			t.Fatalf("%s: %s", u, msg)
		}
		files := body["attachments"].([]any)
		want := "data:application/pdf;base64," + base64.StdEncoding.EncodeToString(pdf)
		if len(files) != 2 || files[1].(Obj)["fileContents"] != want || files[1].(Obj)["fileName"] != "timesheet" {
			t.Errorf("%s: attachments %s", u, asJSON(t, files))
		}
	}

	for _, c := range []struct{ url, want string }{
		{"https://attacker.example.com/file", "attacker.example.com is not an allowed host"},
		{"https://sharepoint.com/file", "sharepoint.com is not an allowed host"},
		{"https://contoso.sharepoint.com.example.com/file", "not an allowed host"},
		{"http://contoso.sharepoint.com/file", "must use https"},
		{"https://contoso.sharepoint.com:8443/file", "default https port"},
		{"https://user:pw@contoso.sharepoint.com/file", "user name or password"},
		{"https://contoso.sharepoint.com/to-elsewhere", "refusing redirect to https://attacker.example.com/file"},
		{"https://contoso.sharepoint.com/to-http", "refusing redirect"},
		{"https://contoso.sharepoint.com/big", "larger than 10 MB"},
		{"https://contoso.sharepoint.com/page", "returned a web page"},
		{"https://contoso.sharepoint.com/missing", "HTTP 404"},
	} {
		if msg, _ := attachFromURL(env, c.url); !strings.Contains(msg, c.want) {
			t.Errorf("%s: got %q, want %q", c.url, msg, c.want)
		}
	}

	args := map[string]any{"invoice_id": 500, "attachments": []any{map[string]any{"filename": "a.pdf", "url": "https://contoso.sharepoint.com/file", "content_base64": "YQ=="}}}
	if msg := env.callErr("crunch_add_invoice_attachment", args); !strings.Contains(msg, "only one of") {
		t.Errorf("two sources: %s", msg)
	}

	// Turned off with CRUNCH_ATTACHMENT_URL_HOSTS=none.
	o := config.AllTools()
	o.AttachmentURLHosts = nil
	off := newEnv(t, o)
	off.mock.On("GET", "/invoices/500", crunchtest.JSON(jsonObj(t, invoiceFixture)))
	if msg, _ := attachFromURL(off, "https://contoso.sharepoint.com/file"); !strings.Contains(msg, "disabled") {
		t.Errorf("disabled: %s", msg)
	}
}

func TestRefuseNonPublic(t *testing.T) {
	for addr, ok := range map[string]bool{
		"127.0.0.1:443": false, "10.1.2.3:443": false, "192.168.1.20:443": false, "169.254.169.254:80": false,
		"[::1]:443": false, "[fd00::1]:443": false, "0.0.0.0:443": false, "52.108.0.1:443": true, "[2603:1026::1]:443": true,
	} {
		if err := refuseNonPublic("tcp", addr, nil); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}
