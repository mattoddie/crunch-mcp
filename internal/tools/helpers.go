package tools

import (
	"context"
	"encoding/base64"
	"fmt"
	"mime"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mattoddie/crunch-mcp/internal/crunch"
)

// ---------------------------------------------------------------- paging

// PageArgs are the paging arguments of list tools over Spring-style paged endpoints.
type PageArgs struct {
	Page     *int   `json:"page,omitempty" jsonschema:"Page to fetch, starting at 0 (default 0). Ignored when every page is fetched"`
	PageSize *int   `json:"page_size,omitempty" jsonschema:"Results per page, up to 200 (default 50)"`
	Sort     string `json:"sort,omitempty" jsonschema:"Sort order as field,asc or field,desc, for example date,desc"`
	All      bool   `json:"all,omitempty" jsonschema:"Fetch every page (up to limit results, default 1000) instead of a single page"`
	// MaxItems caps how many results All fetches (default 1000, at most maxPagedItems).
	// It isn't an argument: list tools set it from limit (see fetchCap).
	MaxItems *int `json:"-"`
}

const (
	// defaultPagedItems is how many results all=true fetches when limit doesn't say.
	defaultPagedItems = 1000
	// maxPagedItems caps limit with all=true, so one call can't page through an unbounded number of results.
	maxPagedItems = 10000
)

// fetchCap is how many results all=true fetches for a list's limit. Without a local
// filter (search, or a filter applied here such as invoice status) it stops at limit;
// with one, limit counts matches, so it fetches at least the default and filters those.
func fetchCap(limit *int, filtering bool) *int {
	n := defaultPagedItems
	if limit != nil && *limit > 0 && (!filtering || *limit > n) {
		n = *limit
	}
	n = min(n, maxPagedItems)
	return &n
}

// fetchPaged fetches one page, or every page with All, maps the items and narrows
// them with the list arguments. Without search, total is Crunch's count of every
// match; with search, it counts the matches among the items fetched (searched).
func fetchPaged(ctx context.Context, c *crunch.Client, path string, q crunch.Query, a PageArgs, l ListArgs, defaultSort string, mapFn func(Obj) Obj) (Obj, error) {
	if a.MaxItems == nil {
		a.MaxItems = fetchCap(l.Limit, strings.TrimSpace(l.Search) != "")
	}
	res, items, err := fetchPages(ctx, c, path, q, a, defaultSort)
	if err != nil {
		return nil, err
	}
	if mapFn != nil {
		items = mapItems(items, mapFn)
	}
	if l.Search != "" {
		res["searched"] = len(items)
		items = l.filter(items)
		res["total"] = len(items)
	}
	kept := l.limit(items)
	if !a.All && len(kept) < len(items) {
		// The next page starts after everything fetched here, so it would skip what limit cut.
		delete(res, "next_page")
		res["note"] = fmt.Sprintf("limit left out %d of this page's %d results. To go through every result, leave limit out and use page_size with page, or all=true.", len(items)-len(kept), len(items))
	}
	return l.project(res, kept), nil
}

// fetchPages fetches one page, or every page with All, and returns the paging
// details ({page, total, pages, next_page} or {total, truncated, note}) and the items.
// All starts at the first page whatever Page says, so it never misses the ones before.
func fetchPages(ctx context.Context, c *crunch.Client, path string, q crunch.Query, a PageArgs, defaultSort string) (Obj, []Obj, error) {
	if q == nil {
		q = crunch.Query{}
	}
	sort := a.Sort
	if sort == "" {
		sort = defaultSort
	}
	q["sort"] = sort
	page := 0
	if a.Page != nil {
		page = max(*a.Page, 0)
	}
	if !a.All {
		size := 50
		if a.PageSize != nil {
			size = min(max(*a.PageSize, 1), 200)
		}
		q["page"], q["size"] = page, size
		var res Obj
		if err := c.Get(ctx, path, q, &res); err != nil {
			return nil, nil, err
		}
		items := crunch.List(res, "content")
		out := Obj{"page": page}
		if n := crunch.ID(res, "totalElements"); n != nil {
			out["total"] = n
		} else {
			out["total"] = len(items)
		}
		if n := crunch.ID(res, "totalPages"); n != nil {
			out["pages"] = n
		}
		if last, ok := res["last"].(bool); ok && !last {
			out["next_page"] = page + 1
		}
		return out, items, nil
	}
	maxItems := defaultPagedItems
	if a.MaxItems != nil && *a.MaxItems > 0 {
		maxItems = min(*a.MaxItems, maxPagedItems)
	}
	page = 0
	var items []Obj
	var total any
	last := false
	for !last && len(items) < maxItems {
		q["page"], q["size"] = page, 200
		var res Obj
		if err := c.Get(ctx, path, q, &res); err != nil {
			return nil, nil, err
		}
		content := crunch.List(res, "content")
		items = append(items, content...)
		if n := crunch.ID(res, "totalElements"); n != nil {
			total = n
		}
		l, ok := res["last"].(bool)
		last = !ok || l || len(content) == 0
		page++
	}
	if total == nil {
		total = len(items)
	}
	out := Obj{"total": total}
	if len(items) > maxItems || !last {
		out["truncated"] = true
		out["note"] = fmt.Sprintf("Stopped after fetching %d results; raise limit (up to 10000) or narrow the filters to see the rest.", maxItems)
	}
	if len(items) > maxItems {
		items = items[:maxItems]
	}
	return out, items, nil
}

func mapItems(items []Obj, f func(Obj) Obj) []Obj {
	out := make([]Obj, len(items))
	for i, it := range items {
		out[i] = f(it)
	}
	return out
}

// ---------------------------------------------------------------- objects

// deepMerge applies a partial update to an object fetched from the API:
// nested objects merge, while arrays and plain values replace what was there.
func deepMerge(base, patch Obj) Obj {
	out := Obj{}
	for k, v := range base {
		out[k] = v
	}
	for k, v := range patch {
		if pm, ok := v.(Obj); ok {
			if bm, ok := out[k].(Obj); ok {
				out[k] = deepMerge(bm, pm)
				continue
			}
		}
		out[k] = v
	}
	return out
}

// set copies only non-empty values into an object (zero strings and nil pointers are skipped).
func set(o Obj, kv ...any) Obj {
	for i := 0; i+1 < len(kv); i += 2 {
		k := kv[i].(string)
		switch v := kv[i+1].(type) {
		case nil:
		case string:
			if v != "" {
				o[k] = v
			}
		case Money:
			if v != "" {
				o[k] = v
			}
		case *int64:
			if v != nil {
				o[k] = *v
			}
		case *int:
			if v != nil {
				o[k] = *v
			}
		case *bool:
			if v != nil {
				o[k] = *v
			}
		case Obj:
			if v != nil {
				o[k] = v
			}
		case []Obj:
			if v != nil {
				o[k] = v
			}
		default:
			o[k] = v
		}
	}
	return o
}

func ref(id *int64) Obj {
	if id == nil {
		return nil
	}
	return Obj{"id": *id}
}

func merge(base Obj, extra map[string]any) Obj {
	for k, v := range extra {
		base[k] = v
	}
	return base
}

func path(format string, args ...any) string { return fmt.Sprintf(format, args...) }

// ---------------------------------------------------------------- files

var mimeTypes = map[string]string{
	".pdf": "application/pdf", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".heic": "image/heic", ".tif": "image/tiff", ".tiff": "image/tiff", ".csv": "text/csv", ".txt": "text/plain",
	".doc": "application/msword", ".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xls": "application/vnd.ms-excel", ".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
}

func mimeTypeFor(name string) string {
	if t, ok := mimeTypes[strings.ToLower(filepath.Ext(name))]; ok {
		return t
	}
	if t := mime.TypeByExtension(filepath.Ext(name)); t != "" {
		t, _, _ = strings.Cut(t, ";")
		return t
	}
	return "application/octet-stream"
}

const (
	maxUploadBytes = 10 << 20
	maxEmbedBytes  = 8 << 20 // larger downloads are saved or described, not embedded in the result
)

// Attachment is a file to upload.
type Attachment struct {
	FileName      string `json:"filename" jsonschema:"File name including its extension, for example receipt.jpg"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"The file as base64, or as a data URI (data:image/jpeg;base64,...)"`
	FilePath      string `json:"file_path,omitempty" jsonschema:"Instead of content_base64: path to a file in the server's CRUNCH_FILES_DIR (absolute, or relative to it). Only works when the server sets CRUNCH_FILES_DIR"`
	URL           string `json:"url,omitempty" jsonschema:"Instead of content_base64: an https link the server downloads the file from (a direct download link, for example a SharePoint or OneDrive link with download=1). Only hosts in the server's CRUNCH_ATTACHMENT_URL_HOSTS are allowed; up to 10 MB"`
	MimeType      string `json:"mime_type,omitempty" jsonschema:"MIME type, for example image/jpeg (from the download's Content-Type for url, otherwise guessed from the file name, when omitted)"`
}

var (
	dataURIRe = regexp.MustCompile(`(?s)^data:([^;,]+)?(?:;[^,]*)?,(.*)$`)
	spaceRe   = regexp.MustCompile(`\s+`)
)

// dataURI builds the data URI Crunch expects in fileContents. Raw base64
// without the data: prefix is accepted by the API but saves an empty file.
func (a Attachment) dataURI(ctx context.Context, c *Context) (string, error) {
	mimeType := a.MimeType
	var b64 string
	sources := 0
	for _, s := range []string{a.ContentBase64, a.FilePath, a.URL} {
		if s != "" {
			sources++
		}
	}
	if sources > 1 {
		return "", fmt.Errorf("give only one of content_base64, file_path and url for %s", a.FileName)
	}
	switch {
	case a.URL != "":
		data, served, err := c.fetchAttachmentURL(ctx, a.URL)
		if err != nil {
			return "", err
		}
		if mimeType == "" {
			mimeType = served
		}
		b64 = base64.StdEncoding.EncodeToString(data)
	case a.FilePath != "":
		data, err := c.readLocalFile(a.FilePath)
		if err != nil {
			return "", err
		}
		b64 = base64.StdEncoding.EncodeToString(data)
	case a.ContentBase64 != "":
		b64 = a.ContentBase64
		if m := dataURIRe.FindStringSubmatch(b64); m != nil {
			if mimeType == "" {
				mimeType = m[1]
			}
			b64 = m[2]
		}
		b64 = spaceRe.ReplaceAllString(b64, "")
		if _, err := base64.StdEncoding.DecodeString(b64); err != nil {
			if _, err2 := base64.RawStdEncoding.DecodeString(b64); err2 != nil {
				return "", fmt.Errorf("the content of %s is not valid base64", a.FileName)
			}
		}
		if len(b64)*3/4 > maxUploadBytes {
			return "", fmt.Errorf("%s is larger than 10 MB", a.FileName)
		}
	default:
		return "", fmt.Errorf("give content_base64, file_path or url for %s", a.FileName)
	}
	if mimeType == "" {
		mimeType = mimeTypeFor(a.FileName)
	}
	return "data:" + mimeType + ";base64," + b64, nil
}

// attachmentsBody numbers attachments from firstID, as Crunch expects (0, 1, 2...).
func attachmentsBody(ctx context.Context, c *Context, files []Attachment, firstID int64) ([]Obj, error) {
	out := make([]Obj, 0, len(files))
	for i, f := range files {
		uri, err := f.dataURI(ctx, c)
		if err != nil {
			return nil, err
		}
		out = append(out, Obj{"id": firstID + int64(i), "fileName": f.FileName, "fileContents": uri})
	}
	return out, nil
}

// fileResult returns a downloaded file: images inline, other files (PDFs) as an embedded resource.
func fileResult(c *Context, f *crunch.File, fallbackName, uri, saveTo string) (Result, error) {
	name := f.Filename
	if name == "" {
		name = fallbackName
	}
	mimeType := f.ContentType
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = mimeTypeFor(name)
	}
	meta := Obj{"filename": name, "mime_type": mimeType, "bytes": len(f.Data)}
	if saveTo != "" {
		saved, err := c.saveLocalFile(saveTo, name, f.Data)
		if err != nil {
			return Result{}, err
		}
		meta["saved_to"] = saved
	}
	var content []mcp.Content
	switch {
	case len(f.Data) > maxEmbedBytes:
		note := fmt.Sprintf("Too large to return inline (over %d MB)", maxEmbedBytes>>20)
		if saveTo == "" {
			note += "; use save_to to save it"
		}
		meta["note"] = note + "."
	case strings.HasPrefix(mimeType, "image/"):
		content = append(content, &mcp.ImageContent{Data: f.Data, MIMEType: mimeType})
	default:
		content = append(content, &mcp.EmbeddedResource{Resource: &mcp.ResourceContents{URI: uri, MIMEType: mimeType, Blob: f.Data}})
	}
	text := textResult(meta)
	text.Content = append(text.Content, content...)
	return Result{text}, nil
}

// pinID makes an update body name the record at the path being updated. The body
// starts from the record fetched at that path, but `changes` and `extra` come from
// the model and could set another id, so Crunch might update a different record
// from the one the access checks looked at.
func pinID(body Obj, id int64) Obj {
	for k := range body {
		if strings.EqualFold(k, "id") {
			delete(body, k)
		}
	}
	body["id"] = id
	return body
}

// pinNestedID keeps the id of an object owned by the record (such as a recurring
// expense's recurringEvent) as it is in current, the record fetched from the API.
func pinNestedID(body, current Obj, key string) {
	cur, _ := current[key].(Obj)
	if cur == nil || cur["id"] == nil {
		return
	}
	nested, ok := body[key].(Obj)
	if !ok {
		return
	}
	nested = deepMerge(nested, nil)
	for k := range nested {
		if strings.EqualFold(k, "id") {
			delete(nested, k)
		}
	}
	nested["id"] = cur["id"]
	body[key] = nested
}

// downloadReadOnly is the readOnlyHint of the download tools. With CRUNCH_FILES_DIR set,
// their save_to writes files on the server, so they aren't read-only (though never
// destructive: existing files are not overwritten).
func (c *Context) downloadReadOnly() *bool {
	return boolPtr(c.FilesDir == "")
}
