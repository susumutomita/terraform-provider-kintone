package kintone

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"mime"
	"mime/multipart"
	"net/textproto"
	"net/url"
	"strings"
	"unicode/utf8"
)

// This file holds everything about the JavaScript of a managed app. The list
// of scripts is the app's complete customization: shown to everybody on
// desktop, no CSS, nothing for mobile.

const maxScriptBytes = 512 << 10

// Script is one JavaScript file, loaded in the order of the list.
type Script struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}

func validateScripts(scripts []Script) error {
	if len(scripts) > 30 {
		return errors.New("at most 30 JavaScript files")
	}
	seen := map[string]bool{}
	for _, f := range scripts {
		if !validFixtureText(f.Name) || !strings.HasSuffix(f.Name, ".js") || strings.ContainsAny(f.Name, "/\\\"\r\n") || seen[f.Name] {
			return errors.New("JavaScript files need different plain names ending in .js")
		}
		if f.Content == "" || len(f.Content) > maxScriptBytes || !utf8.ValidString(f.Content) {
			return errors.New("JavaScript content must be UTF-8 text of at most 512 KiB")
		}
		seen[f.Name] = true
	}
	return nil
}

// Customization describes what an app loads by name and content. File keys are
// left out: kintone gives new ones for the same file.
type Customization struct {
	Scope     string       `json:"scope"`
	DesktopJS []LoadedFile `json:"desktop_js"`
	Others    []LoadedFile `json:"others"`
}
type LoadedFile struct {
	Name   string `json:"name,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	URL    string `json:"url,omitempty"`
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}
func desiredCustomization(scripts []Script) Customization {
	out := Customization{Scope: "ALL"}
	for _, f := range scripts {
		out.DesktopJS = append(out.DesktopJS, LoadedFile{Name: f.Name, SHA256: digest([]byte(f.Content))})
	}
	return out
}

// sameCustomization ignores the scope of an app that loads nothing.
func sameCustomization(a, b Customization) bool {
	empty := func(c Customization) bool { return len(c.DesktopJS)+len(c.Others) == 0 }
	if empty(a) && empty(b) {
		return true
	}
	equal := func(x, y []LoadedFile) bool {
		if len(x) != len(y) {
			return false
		}
		for i := range x {
			if x[i] != y[i] {
				return false
			}
		}
		return true
	}
	return a.Scope == b.Scope && equal(a.DesktopJS, b.DesktopJS) && equal(a.Others, b.Others)
}

// readCustomization returns what the app loads and the revision it was read at.
func (c *Client) readCustomization(ctx context.Context, id string, preview bool) (Customization, string, error) {
	type list []struct {
		Type string `json:"type"`
		URL  string `json:"url"`
		File struct {
			FileKey string `json:"fileKey"`
			Name    string `json:"name"`
		} `json:"file"`
	}
	type side struct {
		JS  list `json:"js"`
		CSS list `json:"css"`
	}
	var r struct {
		Scope    string       `json:"scope"`
		Desktop  side         `json:"desktop"`
		Mobile   side         `json:"mobile"`
		Revision numberString `json:"revision"`
	}
	path := "/k/v1/app/customize.json"
	if preview {
		path = "/k/v1/preview/app/customize.json"
	}
	out := Customization{}
	if err := c.do(ctx, "GET", path, url.Values{"app": {id}}, nil, &r); err != nil {
		return out, "", err
	}
	if r.Scope == "" {
		return out, "", errors.New("customization response omitted its scope")
	}
	out.Scope = r.Scope
	describe := func(files list) ([]LoadedFile, error) {
		var loaded []LoadedFile
		for _, f := range files {
			if f.Type == "URL" {
				loaded = append(loaded, LoadedFile{URL: f.URL})
				continue
			}
			if f.Type != "FILE" || f.File.FileKey == "" {
				return nil, errors.New("unrecognized customization entry")
			}
			content, err := c.send(ctx, "GET", "/k/v1/file.json", url.Values{"fileKey": {f.File.FileKey}}, "", nil)
			if err != nil {
				return nil, err
			}
			loaded = append(loaded, LoadedFile{Name: f.File.Name, SHA256: digest(content)})
		}
		return loaded, nil
	}
	var err error
	if out.DesktopJS, err = describe(r.Desktop.JS); err != nil {
		return out, "", err
	}
	for _, files := range []list{r.Desktop.CSS, r.Mobile.JS, r.Mobile.CSS} {
		loaded, err := describe(files)
		if err != nil {
			return out, "", err
		}
		out.Others = append(out.Others, loaded...)
	}
	return out, string(r.Revision), nil
}

// writeScripts replaces the preview's customization. It needs the rights of a
// kintone administrator besides the management of the app.
func (c *Client) writeScripts(ctx context.Context, id, revision string, scripts []Script) (string, error) {
	if !revisionPattern.MatchString(revision) {
		return "", errors.New("expected revision missing")
	}
	files := []any{}
	for _, f := range scripts {
		key, err := c.uploadScript(ctx, f)
		if err != nil {
			return "", err
		}
		files = append(files, map[string]any{"type": "FILE", "file": map[string]string{"fileKey": key}})
	}
	none := []any{}
	var r struct {
		Revision numberString `json:"revision"`
	}
	if err := c.do(ctx, "PUT", "/k/v1/preview/app/customize.json", nil, map[string]any{
		"app": id, "revision": revision, "scope": "ALL",
		"desktop": map[string]any{"js": files, "css": none},
		"mobile":  map[string]any{"js": none, "css": none},
	}, &r); err != nil {
		return "", err
	}
	if !revisionPattern.MatchString(string(r.Revision)) {
		return "", errors.New("customization response omitted revision; inspect before retry")
	}
	return string(r.Revision), nil
}

// uploadScript stores a file that belongs to no app until a customization
// names it. kintone drops unused ones by itself.
func (c *Client) uploadScript(ctx context.Context, f Script) (string, error) {
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreatePart(textproto.MIMEHeader{
		"Content-Disposition": {mime.FormatMediaType("form-data", map[string]string{"name": "file", "filename": f.Name})},
		"Content-Type":        {"text/javascript"},
	})
	if err != nil {
		return "", errors.New("could not prepare the JavaScript upload")
	}
	_, _ = part.Write([]byte(f.Content)) // a bytes.Buffer does not fail
	if err = form.Close(); err != nil {
		return "", errors.New("could not prepare the JavaScript upload")
	}
	data, err := c.send(ctx, "POST", "/k/v1/file.json", nil, form.FormDataContentType(), &body)
	if err != nil {
		return "", err
	}
	var r struct {
		FileKey string `json:"fileKey"`
	}
	if json.Unmarshal(data, &r) != nil || r.FileKey == "" {
		return "", errors.New("upload response omitted the file key")
	}
	return r.FileKey, nil
}
