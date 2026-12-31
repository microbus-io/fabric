/*
Copyright (c) 2023-2026 Microbus LLC and various contributors

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

	http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"net/http"
	"os"
	"strconv"
	"strings"

	htmltemplate "html/template"
	texttemplate "text/template"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/frame"
	"github.com/microbus-io/fabric/internal/utils"
	"go.yaml.in/yaml/v3"
)

// SetResFS sets the file system from which the microservice loads its resource files. The generated code of a
// microservice sets it to the embedded resources directory. If it is not set, it is the working directory. SetResFS must
// be called before the microservice starts up. A file system with a malformed text.yaml is an error.
func (c *Connector) SetResFS(resFileSys fs.FS) error {
	if !c.isPhase(notStarted) {
		return c.captureInitErr(errors.New("already started"))
	}
	c.resourcesFS = resFileSys
	err := c.initStringBundle()
	if err != nil {
		return c.captureInitErr(errors.Trace(err))
	}
	return nil
}

// SetResFSDir sets the directory from which the microservice loads its resource files, in place of the resources directory
// that the generated code of a microservice embeds. It must be called before the microservice starts up. A directory with
// a malformed text.yaml is an error.
func (c *Connector) SetResFSDir(directoryPath string) error {
	err := c.SetResFS(os.DirFS(directoryPath))
	return errors.Trace(err)
}

// ResFS returns the file system from which the microservice loads its resource files.
func (c *Connector) ResFS() fs.FS {
	return c.resourcesFS
}

// ReadResFile returns the content of a resource file. If there is no such file, the error matches [fs.ErrNotExist].
func (c *Connector) ReadResFile(name string) ([]byte, error) {
	b, err := fs.ReadFile(c.resourcesFS, name)
	return b, errors.Trace(err)
}

// MustReadResFile returns the content of a resource file. It panics if the file cannot be read.
func (c *Connector) MustReadResFile(name string) []byte {
	b, err := fs.ReadFile(c.resourcesFS, name)
	if err != nil {
		panic(err)
	}
	return b
}

// ReadResTextFile returns the content of a resource file as a string. If there is no such file, the error matches
// [fs.ErrNotExist].
func (c *Connector) ReadResTextFile(name string) (string, error) {
	b, err := fs.ReadFile(c.resourcesFS, name)
	return string(b), errors.Trace(err)
}

// MustReadResTextFile returns the content of a resource file as a string. It panics if the file cannot be read.
func (c *Connector) MustReadResTextFile(name string) string {
	b, err := fs.ReadFile(c.resourcesFS, name)
	if err != nil {
		panic(err)
	}
	return string(b)
}

/*
ServeResFile serves the content of a resource file as a response to a web request. If the file cannot be read, it
returns an error with the status code 404.

The Content-Type is detected from the content of the file unless you set the header first. Set it for formats that
are not detected, such as CSS, JavaScript, JSON and SVG. The browser may cache the response for an hour,
and for another hour while it revalidates it, unless you set the Cache-Control header first. It carries an ETag, and a
request whose If-None-Match header matches it gets a 304 without the content, or a 412 if its method is not GET or HEAD.
*/
func (c *Connector) ServeResFile(name string, w http.ResponseWriter, r *http.Request) error {
	b, err := fs.ReadFile(c.resourcesFS, name)
	if err != nil {
		return errors.New("", http.StatusNotFound)
	}
	hash := sha256.New()
	hash.Write(b)
	eTag := `"` + hex.EncodeToString(hash.Sum(nil)) + `"`
	w.Header().Set("Etag", eTag)
	cacheControl := w.Header().Get("Cache-Control")
	if cacheControl == "" {
		w.Header().Set("Cache-Control", "max-age=3600, private, stale-while-revalidate=3600")
	}
	contentType := w.Header().Get("Content-Type")
	if contentType == "" {
		contentType = http.DetectContentType(b)
		w.Header().Set("Content-Type", contentType)
	}
	if matchesETag(r.Header.Values("If-None-Match"), eTag) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			w.WriteHeader(http.StatusNotModified)
		} else {
			w.WriteHeader(http.StatusPreconditionFailed)
		}
		return nil
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_, err = w.Write(b)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

// matchesETag reports whether the values of an If-None-Match header name the entity tag, which has no comma in it. Weak tags
// match too, as HTTP requires of this header. The wildcard counts only by itself, since a quoted tag can contain ", *,".
func matchesETag(ifNoneMatch []string, eTag string) bool {
	for _, value := range ifNoneMatch {
		if strings.TrimSpace(value) == "*" {
			return true
		}
		for candidate := range strings.SplitSeq(value, ",") {
			if strings.TrimPrefix(strings.TrimSpace(candidate), "W/") == eTag {
				return true
			}
		}
	}
	return false
}

/*
WriteResTemplate parses the resource file as a template, and executes it given the data, writing the result to the
writer.

The template is assumed to be a text template unless the file name ends in .html, in which case it is processed as an
HTML template. In an HTML template, {{ .Var | attr }}, {{ .Var | url }}, {{ .Var | css }} or {{ .Var | safe }} prevents
the escaping of Var, a string field or map key of the data. These map to [html/template.HTMLAttr], [html/template.URL],
[html/template.CSS] and [html/template.HTML] respectively. Their use presents a security risk, so use them only for
content that you trust.

This method does not support customizing execution with a func map or changing the delimiters. If either is required,
use the standard library pattern instead.
*/
func (c *Connector) WriteResTemplate(w io.Writer, name string, data any) (err error) {
	templateFile, err := fs.ReadFile(c.resourcesFS, name)
	if err != nil {
		return errors.Trace(err)
	}
	if strings.HasSuffix(strings.ToLower(name), ".html") {
		funcMap := htmltemplate.FuncMap{
			"attr": func(s string) htmltemplate.HTMLAttr {
				return htmltemplate.HTMLAttr(s)
			},
			"url": func(s string) htmltemplate.URL {
				return htmltemplate.URL(s)
			},
			"css": func(s string) htmltemplate.CSS {
				return htmltemplate.CSS(s)
			},
			"safe": func(s string) htmltemplate.HTML {
				return htmltemplate.HTML(s)
			},
		}
		htmlTmpl, err := htmltemplate.New(name).
			Funcs(funcMap).
			Parse(utils.UnsafeBytesToString(templateFile))
		if err != nil {
			return errors.Trace(err)
		}
		err = htmlTmpl.ExecuteTemplate(w, name, data)
		if err != nil {
			return errors.Trace(err)
		}
	} else {
		textTmpl, err := texttemplate.New(name).
			Parse(utils.UnsafeBytesToString(templateFile))
		if err != nil {
			return errors.Trace(err)
		}
		err = textTmpl.ExecuteTemplate(w, name, data)
		if err != nil {
			return errors.Trace(err)
		}
	}
	return nil
}

// initStringBundle reads text.yaml from the FS into an in-memory map.
func (c *Connector) initStringBundle() error {
	c.stringBundle = nil
	b, err := c.ReadResFile("text.yaml")
	if errors.Is(err, os.ErrNotExist) {
		b, err = c.ReadResFile("strings.yaml") // Backward compatibility
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return errors.Trace(err)
	}
	if len(b) == 0 {
		return nil
	}
	err = yaml.NewDecoder(bytes.NewReader(b)).Decode(&c.stringBundle)
	if err != nil {
		return errors.Trace(err)
	}
	return nil
}

/*
LoadResString returns a localized string from the string bundle, best matched to the locale of the context, which is
that of the Accept-Language header of the request. The string bundle is a YAML file that must be loadable from the
resource files of the microservice with the name text.yaml. The YAML should map a string key to its localized values on
a per language basis:

	Localized:
	  en: Localized
	  en-GB: Localised
	  fr: Localisée
	  it: Localizzato
	  default: Localized

If no language matches, the default is used, or if there is none, English: en, or else en-US. A string that has none of
these is returned empty, without an error. A string key that is not in the bundle is an error, and so is a missing
bundle. String keys and ISO 639 language codes are case sensitive.
*/
func (c *Connector) LoadResString(ctx context.Context, stringKey string) (value string, err error) {
	if c.stringBundle == nil {
		return "", errors.New("string bundle text.yaml not found in resource FS")
	}
	txl := c.stringBundle[stringKey]
	if txl == nil {
		return "", errors.New("no string matches the key '%s'", stringKey)
	}
	// da, en-gb;q=0.8, en;q=0.7
	full := frame.Of(ctx).Header().Get("Accept-Language")
	var qMax float64
	segments := strings.Split(full, ",")
	var result string
	for _, seg := range segments {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		var q float64
		lang, after, found := strings.Cut(seg, ";")
		if !found {
			// da
			q = 1.0
		} else {
			// en-gb;q=0.8
			qStr := strings.TrimLeft(after, " q=")
			q, _ = strconv.ParseFloat(qStr, 64)
		}
		if q <= qMax {
			continue
		}
		for {
			v, ok := txl[lang]
			if ok {
				result = v
				qMax = q
				break
			}
			lang, _, found = strings.Cut(lang, "-")
			if !found {
				break
			}
		}
	}
	if qMax == 0 && result == "" {
		var ok bool
		result, ok = txl["default"]
		if !ok {
			result, ok = txl["en"]
		}
		if !ok {
			result = txl["en-US"]
		}
	}
	return result, nil
}

// MustLoadResString returns a string from the string bundle text.yaml, best matched to the locale of the context. It
// panics if the string key or the string bundle is not found.
func (c *Connector) MustLoadResString(ctx context.Context, stringKey string) string {
	s, err := c.LoadResString(ctx, stringKey)
	if err != nil {
		panic(err)
	}
	return s
}

// LoadResStrings returns all strings from the string bundle text.yaml by their keys, best matched to the locale of the
// context. It returns an error if the string bundle is not found.
func (c *Connector) LoadResStrings(ctx context.Context) (valuesByStringKey map[string]string, err error) {
	if c.stringBundle == nil {
		return nil, errors.New("string bundle text.yaml not found in resource FS")
	}
	valuesByStringKey = map[string]string{}
	for key := range c.stringBundle {
		valuesByStringKey[key], err = c.LoadResString(ctx, key)
		if err != nil {
			return nil, errors.Trace(err)
		}
	}
	return valuesByStringKey, nil
}

// MustLoadResStrings returns all strings from the string bundle text.yaml by their keys, best matched to the locale of
// the context. It panics if the string bundle is not found.
func (c *Connector) MustLoadResStrings(ctx context.Context) (valuesByStringKey map[string]string) {
	m, err := c.LoadResStrings(ctx)
	if err != nil {
		panic(err)
	}
	return m
}
