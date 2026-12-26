package tools

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Attachments can be given as a url, which the server downloads itself: a file on
// SharePoint or OneDrive no longer has to pass through the model as base64. Only https
// URLs on hosts in CRUNCH_ATTACHMENT_URL_HOSTS are fetched, every redirect is checked
// against the same list, addresses that aren't public are refused (so an allowed name
// can't be pointed at the local network), and downloads are capped in time and size.

const (
	attachmentURLTimeout   = 30 * time.Second
	maxAttachmentRedirects = 5
)

// attachmentTransport is the transport attachment downloads use; tests replace it.
var attachmentTransport http.RoundTripper = &http.Transport{
	Proxy:                 nil, // the address checks below must see the real destination
	DialContext:           (&net.Dialer{Timeout: 10 * time.Second, Control: refuseNonPublic}).DialContext,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 20 * time.Second,
	ForceAttemptHTTP2:     true,
	MaxIdleConns:          4,
	IdleConnTimeout:       30 * time.Second,
}

// refuseNonPublic refuses connections to loopback, private, link-local and other
// addresses that aren't on the public internet.
func refuseNonPublic(_, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
		return fmt.Errorf("refusing to connect to %s: not a public address", host)
	}
	return nil
}

// checkAttachmentURL checks that u may be downloaded: https, the default port, no user
// info, and a host in CRUNCH_ATTACHMENT_URL_HOSTS.
func (c *Context) checkAttachmentURL(u *url.URL) error {
	if len(c.AttachmentURLHosts) == 0 {
		return errors.New("attachment URLs are disabled (CRUNCH_ATTACHMENT_URL_HOSTS=none); send content_base64 instead")
	}
	if u.Scheme != "https" {
		return fmt.Errorf("attachment URLs must use https, not %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("attachment URLs must not contain a user name or password")
	}
	if p := u.Port(); p != "" && p != "443" {
		return fmt.Errorf("attachment URLs must use the default https port, not %s", p)
	}
	if !c.AttachmentURLHostAllowed(u.Hostname()) {
		return fmt.Errorf("%s is not an allowed host for attachment URLs (allowed: %s; see CRUNCH_ATTACHMENT_URL_HOSTS)", u.Hostname(), strings.Join(c.AttachmentURLHosts, ", "))
	}
	return nil
}

// withoutURL drops the URL from an error about it: it can carry a sharing token.
func withoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	if strings.Contains(err.Error(), "Location header") { // net/http quotes the whole link
		return errors.New("the server sent a redirect that can't be followed")
	}
	return err
}

// fetchAttachmentURL downloads an attachment and returns its content and the MIME type
// the server gave (without parameters, "" when it didn't say or said octet-stream).
func (c *Context) fetchAttachmentURL(ctx context.Context, raw string) ([]byte, string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, "", fmt.Errorf("attachment url: %w", withoutURL(err))
	}
	if err := c.checkAttachmentURL(u); err != nil {
		return nil, "", err
	}
	client := &http.Client{
		Transport: attachmentTransport,
		Timeout:   attachmentURLTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxAttachmentRedirects {
				return fmt.Errorf("too many redirects")
			}
			if err := c.checkAttachmentURL(req.URL); err != nil {
				return fmt.Errorf("refusing redirect to %s://%s: %w", req.URL.Scheme, req.URL.Host, err)
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("downloading the attachment from %s: %w", u.Hostname(), withoutURL(err))
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("downloading the attachment from %s: HTTP %d", u.Hostname(), res.StatusCode)
	}
	if res.ContentLength > maxUploadBytes {
		return nil, "", fmt.Errorf("the attachment at %s is larger than 10 MB", u.Hostname())
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxUploadBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("downloading the attachment from %s: %w", u.Hostname(), err)
	}
	if len(data) > maxUploadBytes {
		return nil, "", fmt.Errorf("the attachment at %s is larger than 10 MB", u.Hostname())
	}
	mimeType, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if mimeType == "text/html" {
		return nil, "", fmt.Errorf("%s returned a web page, not the file: use a direct download link (for SharePoint and OneDrive, add download=1 to the sharing link)", u.Hostname())
	}
	if mimeType == "application/octet-stream" {
		mimeType = ""
	}
	return data, mimeType, nil
}
