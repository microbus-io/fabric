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

package httpx

import (
	"bytes"
	"cmp"
	"encoding"
	jsonv1 "encoding/json"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/microbus-io/errors"
)

/*
EncodeDeepObject encodes a struct or a map as query arguments, with the names of nested fields in brackets, as in
color[R]=100&color[G]=200&color[B]=150. The elements of a list are named by their index, as in tags[0]=a&tags[1]=b.
[DecodeDeepObject] reads the arguments back. A nil obj has no arguments, and one that is not an object in JSON, such as a
list or a number, is an error.

A nil pointer or interface is written as null. A list, map or struct that is nil or empty is left out, unless it is an
element of a list, where it is written as [] or {}. The text "null" is written in double quotes, to tell it from a nil,
and so are the texts "[]" and "{}" in a list.

A nested name, such as the key of a map, can include a dot, as in hosts[www.example.com]=1. A name with a bracket is an error,
and so is one with a dot at the top level, since they could not be read back.
*/
func EncodeDeepObject(obj any) (url.Values, error) {
	buf, err := json.Marshal(obj, payloadOptions)
	if err != nil {
		return nil, errors.Trace(err)
	}
	result := make(url.Values)
	dec := jsontext.NewDecoder(bytes.NewReader(buf))
	switch dec.PeekKind() {
	case '{':
		_, err = encodeDeepValue(dec, "", false, result)
	case 'n':
	default:
		err = errors.New("cannot encode %T as a deep object", obj)
	}
	if err != nil {
		return nil, errors.Trace(err)
	}
	return result, nil
}

// encodeDeepValue sets the arguments of the next value that dec reads, and returns its kind. Numbers keep the text
// they are written with, since a float64 does not hold every int64. Element marks an element of a list.
func encodeDeepValue(dec *jsontext.Decoder, prefix string, element bool, values url.Values) (jsontext.Kind, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return 0, err
	}
	switch kind := tok.Kind(); kind {
	case '{':
		for dec.PeekKind() != '}' {
			name, err := dec.ReadToken()
			if err != nil {
				return 0, err
			}
			child := name.String()
			if strings.ContainsAny(child, "[]") || prefix == "" && strings.Contains(child, ".") {
				return 0, errors.New("cannot encode name '%s' in a deep object", child)
			}
			if prefix != "" {
				child = prefix + "[" + child + "]"
			}
			_, err = encodeDeepValue(dec, child, false, values)
			if err != nil {
				return 0, err
			}
		}
		_, err = dec.ReadToken()
		return kind, err
	case '[':
		for i := 0; dec.PeekKind() != ']'; i++ {
			name := prefix + "[" + strconv.Itoa(i) + "]"
			before := len(values)
			childKind, err := encodeDeepValue(dec, name, true, values)
			if err != nil {
				return 0, err
			}
			if len(values) == before {
				// The decoder refuses a list with a gap, so an empty element is written as a JSON literal
				switch childKind {
				case '[':
					values.Set(name, "[]")
				case '{':
					values.Set(name, "{}")
				}
			}
		}
		_, err = dec.ReadToken()
		return kind, err
	case '"':
		v := tok.String()
		if isDeepWord(v, element) {
			v = `"` + v + `"`
		}
		values.Set(prefix, v)
	case '0':
		values.Set(prefix, tok.String())
	case 't', 'f':
		values.Set(prefix, strconv.FormatBool(tok.Bool()))
	case 'n':
		values.Set(prefix, "null")
	}
	return tok.Kind(), nil
}

// isDeepWord reports whether s is a word that has a meaning of its own as a value, in any number of pairs of double
// quotes: null, and in an element of a list also [] and {}.
func isDeepWord(s string, element bool) bool {
	for len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		s = s[1 : len(s)-1]
	}
	return s == "null" || (element && (s == "[]" || s == "{}"))
}

// unquoteDeepWord strips one pair of double quotes from a quoted word, and returns any other value as it is.
func unquoteDeepWord(val string, element bool) string {
	if strings.HasPrefix(val, `"`) && isDeepWord(val, element) {
		return val[1 : len(val)-1]
	}
	return val
}

// deepSep separates the segments of a normalized key. It is a byte that is not in any valid UTF-8, so no name includes it.
const (
	deepSep       = '\xff'
	deepSepString = "\xff"
)

// maxDeepNesting is the most segments that the name of an argument may have.
const maxDeepNesting = 64

// deepEntry is one argument of a deep object, with its name normalized to segments separated by deepSep.
type deepEntry struct {
	key string
	val string
}

/*
DecodeDeepObject decodes query arguments into the object that obj points to. The names of nested fields are in brackets
or in dot notation, as in color[R]=100&color[G]=200&color[B]=150 or color.R=100&color.G=200. A dot inside brackets is part
of the name: hosts[www.example.com]=1 sets the key www.example.com of hosts.

Each argument sets only the value at its path, and leaves the rest of the object as it was: a map keeps its other keys
and a slice its other elements. Struct fields are matched by their json tag or name exactly, or for a field with the
case:ignore option, regardless of case, dashes and underscores. An argument that matches no field is ignored. A slice
grows one element at a time, so a new index must equal the slice's length. An empty interface becomes a slice when its
keys are the indexes 0 to n-1, and a map otherwise. For example, x[0]=a&x[1]=b&x[2]=c decodes into an empty interface as
[]any{"a", "b", "c"}.

The destination type determines how each value is decoded. Strings, numbers and booleans without a custom decoder
are parsed directly. Other types are decoded with encoding/json/v2, which tries a boolean or number as a JSON
literal before trying it as a string. Use nested keys to populate nonempty objects and lists. For a repeated
argument, the last value wins.

Unquoted null sets a pointer, map, slice or interface to nil and other values to zero. A string field instead gets
the literal text null. Use "null" (with quotes) to pass that text to a text decoder or interface. The literals []
and {} can set empty collections. An interface field receives them as strings unless it is a list element. Use
"[]" or "{}" (with quotes) for the corresponding text in a list element.

These are errors with status 400: a value that does not fit its type, an index that leaves a gap in a slice, keys that
name the same field in different notations, a key for a field that another key nests into, a key of more than 64 levels,
and a key or a value that is not valid UTF-8. After an error, the object may be partly set.
*/
func DecodeDeepObject(values url.Values, obj any) error {
	if len(values) == 0 {
		return nil
	}
	v := reflect.ValueOf(obj)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return errors.New("cannot decode into %T", obj)
	}
	entries := make([]deepEntry, 0, len(values))
	for k, vv := range values {
		var val string
		if len(vv) > 0 {
			val = vv[len(vv)-1]
		}
		if !utf8.ValidString(k) || !utf8.ValidString(val) {
			return errors.New("invalid UTF-8 in argument '%s'", strings.ToValidUTF8(k, string(utf8.RuneError)), http.StatusBadRequest)
		}
		key := normalizeDeepKey(k)
		if strings.Count(key, deepSepString) >= maxDeepNesting {
			return errors.New("argument nested more than %d levels deep", maxDeepNesting, http.StatusBadRequest)
		}
		entries = append(entries, deepEntry{key: key, val: val})
	}
	slices.SortFunc(entries, func(a, b deepEntry) int {
		return compareDeepKeys(a.key, b.key)
	})
	// A key and its extensions sort next to each other
	for i := 1; i < len(entries); i++ {
		prev, cur := entries[i-1].key, entries[i].key
		if cur == prev || (len(cur) > len(prev) && cur[len(prev)] == deepSep && cur[:len(prev)] == prev) {
			return errors.New("conflicting values for argument '%s'", displayDeepKey(prev), http.StatusBadRequest)
		}
	}
	return setDeepLevel(v.Elem(), entries, 0)
}

// setDeepLevel sets the entries, which share the path before pos, in v.
func setDeepLevel(v reflect.Value, entries []deepEntry, pos int) error {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	if hasOwnDecoder(v.Type()) {
		// A type that decodes itself takes the arguments under it as one JSON document
		err := json.Unmarshal(appendDeepLevel(nil, entries, pos), v.Addr().Interface(), payloadOptions)
		if err != nil {
			return deepValueError(entries[0].key[:max(pos-1, 0)], v.Type())
		}
		return nil
	}
	switch v.Kind() {
	case reflect.Struct:
		fields := deepFieldsOf(v.Type())
		for i := 0; i < len(entries); {
			seg, end := deepSegment(entries[i].key, pos)
			j := deepGroupEnd(entries, i, pos, seg)
			f := fields.lookup(seg)
			if f != nil {
				fv, ok := deepFieldValue(v, f.index)
				if !ok {
					return deepValueError(entries[i].key[:end], v.Type())
				}
				err := setDeepChild(fv, entries[i:j], end, false)
				if err != nil {
					return err
				}
			}
			i = j
		}
	case reflect.Map:
		if v.IsNil() {
			v.Set(reflect.MakeMap(v.Type()))
		}
		for i := 0; i < len(entries); {
			seg, end := deepSegment(entries[i].key, pos)
			j := deepGroupEnd(entries, i, pos, seg)
			key, ok := deepMapKey(v.Type().Key(), seg)
			if !ok {
				return deepValueError(entries[i].key[:end], v.Type().Key())
			}
			// A map value is not addressable, so it is updated in a copy that is stored back. A null replaces the
			// element with its zero value, as in a JSON body.
			elem := reflect.New(v.Type().Elem()).Elem()
			cur := v.MapIndex(key)
			nulled := end == len(entries[i].key) && entries[i].val == "null"
			if cur.IsValid() && !nulled {
				elem.Set(cur)
			}
			err := setDeepChild(elem, entries[i:j], end, false)
			if err != nil {
				return err
			}
			v.SetMapIndex(key, elem)
			i = j
		}
	case reflect.Slice, reflect.Array:
		for i := 0; i < len(entries); {
			seg, end := deepSegment(entries[i].key, pos)
			j := deepGroupEnd(entries, i, pos, seg)
			index, ok := parseDeepIndex(seg)
			if !ok || (v.Kind() == reflect.Slice && index > v.Len()) {
				return errors.New("invalid index in argument '%s'", displayDeepKey(entries[i].key[:end]), http.StatusBadRequest)
			}
			if v.Kind() == reflect.Slice && index == v.Len() {
				v.Set(reflect.Append(v, reflect.Zero(v.Type().Elem())))
			}
			// Like encoding/json, an array ignores the elements beyond its length
			if index < v.Len() {
				err := setDeepChild(v.Index(index), entries[i:j], end, true)
				if err != nil {
					return err
				}
			}
			i = j
		}
	case reflect.Interface:
		if !v.IsNil() {
			cur := v.Elem()
			if cur.Kind() == reflect.Pointer && !cur.IsNil() {
				return setDeepLevel(cur, entries, pos)
			}
			if cur.Kind() == reflect.Map || cur.Kind() == reflect.Slice {
				c := reflect.New(cur.Type()).Elem()
				c.Set(cur)
				err := setDeepLevel(c, entries, pos)
				v.Set(c)
				return err
			}
		}
		if v.NumMethod() != 0 {
			return deepValueError(entries[0].key[:max(pos-1, 0)], v.Type())
		}
		c := reflect.New(deepAnyMapType).Elem()
		if deepIsArray(entries, pos) {
			c = reflect.New(deepAnySliceType).Elem()
		}
		err := setDeepLevel(c, entries, pos)
		v.Set(c)
		return err
	default:
		return deepValueError(entries[0].key[:max(pos-1, 0)], v.Type())
	}
	return nil
}

// setDeepChild sets the entries whose segment ending at end leads to v: a single value, or the entries under it.
// Element marks an element of a list.
func setDeepChild(v reflect.Value, entries []deepEntry, end int, element bool) error {
	if end == len(entries[0].key) {
		return setDeepValue(v, &entries[0], element)
	}
	return setDeepLevel(v, entries, end+1)
}

// setDeepValue parses the value of an entry into v by the type of v. Element marks an element of a list.
func setDeepValue(v reflect.Value, e *deepEntry, element bool) error {
	if e.val == "null" && (v.Kind() != reflect.String || v.Type() == jsonNumberType) {
		// As in a JSON body: null sets a pointer, map, slice or interface to nil, and any other value to zero
		err := json.Unmarshal([]byte("null"), v.Addr().Interface(), payloadOptions)
		if err != nil {
			return deepValueError(e.key, v.Type())
		}
		return nil
	}
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	text := unquoteDeepWord(e.val, element)
	if !hasOwnDecoder(v.Type()) {
		switch v.Kind() {
		case reflect.String:
			if v.Type() == jsonNumberType && !isJSONNumber(text) {
				return deepValueError(e.key, v.Type())
			}
			v.SetString(text)
			return nil
		case reflect.Bool:
			if e.val == "true" || e.val == "false" {
				v.SetBool(e.val == "true")
				return nil
			}
			return deepValueError(e.key, v.Type())
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			n, err := strconv.ParseInt(e.val, 10, v.Type().Bits())
			if err != nil || !isJSONNumber(e.val) {
				return deepValueError(e.key, v.Type())
			}
			v.SetInt(n)
			return nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			n, err := strconv.ParseUint(e.val, 10, v.Type().Bits())
			if err != nil || !isJSONNumber(e.val) {
				return deepValueError(e.key, v.Type())
			}
			v.SetUint(n)
			return nil
		case reflect.Float32, reflect.Float64:
			f, err := strconv.ParseFloat(e.val, v.Type().Bits())
			if err != nil || !isJSONNumber(e.val) {
				return deepValueError(e.key, v.Type())
			}
			v.SetFloat(f)
			return nil
		}
	}
	if v.Kind() == reflect.Interface && !v.IsNil() && v.Elem().Kind() != reflect.Pointer {
		// encoding/json decodes into the value that an interface holds, by its type, rather than replace it
		v.SetZero()
	}
	// encoding/json decodes any other type, from a fresh buffer that its unmarshalers may keep
	target := v.Addr().Interface()
	holdsText := v.Kind() == reflect.Interface || hasOwnDecoder(v.Type())
	if isDeepLiteral(e.val, element || !holdsText) {
		before := reflect.New(v.Type()).Elem()
		before.Set(v)
		err := json.Unmarshal([]byte(e.val), target, payloadOptions)
		if err == nil {
			return nil
		}
		// A failed decode can leave part of a value, such as a zero number in an interface
		v.Set(before)
	}
	err := json.Unmarshal(appendJSONString(nil, text), target, payloadOptions)
	if err != nil {
		return deepValueError(e.key, v.Type())
	}
	return nil
}

// deepValueError reports a value that the type at the path of an argument does not accept.
func deepValueError(name string, t reflect.Type) error {
	return errors.New("invalid value for argument '%s' of type %s", displayDeepKey(name), t, http.StatusBadRequest)
}

// normalizeDeepKey converts the bracket notation a[b][c] and the dot notation a.b.c to segments separated by deepSep. A dot
// inside brackets is part of its segment.
func normalizeDeepKey(k string) string {
	if !strings.ContainsAny(k, "[].") {
		return k
	}
	b := make([]byte, 0, len(k))
	bracketed := false
	for i := range len(k) {
		switch {
		case k[i] == '[':
			b = append(b, deepSep)
			bracketed = true
		case k[i] == ']':
			bracketed = false
		case k[i] == '.' && !bracketed:
			b = append(b, deepSep)
		default:
			b = append(b, k[i])
		}
	}
	return string(b)
}

// displayDeepKey returns a normalized key in dot notation, for an error.
func displayDeepKey(key string) string {
	return strings.ReplaceAll(key, deepSepString, ".")
}

// compareDeepKeys orders normalized keys segment by segment, a key before its extensions.
func compareDeepKeys(a, b string) int {
	for {
		segA, restA, moreA := strings.Cut(a, deepSepString)
		segB, restB, moreB := strings.Cut(b, deepSepString)
		c := compareDeepSegments(segA, segB)
		if c != 0 {
			return c
		}
		if !moreA || !moreB {
			switch {
			case moreA == moreB:
				return 0
			case !moreA:
				return -1
			default:
				return 1
			}
		}
		a, b = restA, restB
	}
}

// compareDeepSegments orders segments of digits first, by numeric value, then all others lexically.
func compareDeepSegments(a, b string) int {
	digitsA, digitsB := isDigits(a), isDigits(b)
	switch {
	case digitsA && digitsB:
		if len(a) != len(b) {
			return cmp.Compare(len(a), len(b))
		}
		return strings.Compare(a, b)
	case digitsA:
		return -1
	case digitsB:
		return 1
	}
	return strings.Compare(a, b)
}

// isDigits reports whether s is a non-empty string of ASCII digits.
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// parseDeepIndex returns the index that seg names, if it is the canonical decimal form of a non-negative int.
func parseDeepIndex(seg string) (index int, ok bool) {
	if !isDigits(seg) || (len(seg) > 1 && seg[0] == '0') {
		return 0, false
	}
	index, err := strconv.Atoi(seg)
	return index, err == nil
}

// deepSegment returns the segment of key that starts at pos, and the position where it ends.
func deepSegment(key string, pos int) (seg string, end int) {
	end = strings.IndexByte(key[pos:], deepSep)
	if end < 0 {
		return key[pos:], len(key)
	}
	return key[pos : pos+end], pos + end
}

// deepGroupEnd returns the index after the run of entries, starting at i, whose segment at pos is seg.
func deepGroupEnd(entries []deepEntry, i int, pos int, seg string) int {
	j := i + 1
	for j < len(entries) {
		s, _ := deepSegment(entries[j].key, pos)
		if s != seg {
			break
		}
		j++
	}
	return j
}

// deepIsArray reports whether the segments at pos of the entries are the indexes 0 to n-1.
func deepIsArray(entries []deepEntry, pos int) bool {
	for i, n := 0, 0; i < len(entries); n++ {
		seg, _ := deepSegment(entries[i].key, pos)
		index, ok := parseDeepIndex(seg)
		if !ok || index != n {
			return false
		}
		i = deepGroupEnd(entries, i, pos, seg)
	}
	return true
}

// appendDeepLevel writes the entries that share the prefix before pos as a JSON object, or as an array when their
// segments at pos are the indexes 0 to n-1.
func appendDeepLevel(buf []byte, entries []deepEntry, pos int) []byte {
	array := deepIsArray(entries, pos)
	if array {
		buf = append(buf, '[')
	} else {
		buf = append(buf, '{')
	}
	for i, n := 0, 0; i < len(entries); n++ {
		seg, end := deepSegment(entries[i].key, pos)
		j := deepGroupEnd(entries, i, pos, seg)
		if n > 0 {
			buf = append(buf, ',')
		}
		if !array {
			buf = appendJSONString(buf, seg)
			buf = append(buf, ':')
		}
		if end == len(entries[i].key) {
			buf = appendDeepValue(buf, &entries[i], array)
		} else {
			buf = appendDeepLevel(buf, entries[i:j], end+1)
		}
		i = j
	}
	if array {
		return append(buf, ']')
	}
	return append(buf, '}')
}

// appendDeepValue writes a leaf value: one that can be a JSON literal as it is, and any other value as a JSON string.
// Element marks an element of a list.
func appendDeepValue(buf []byte, e *deepEntry, element bool) []byte {
	if e.val == "null" || isDeepLiteral(e.val, element) {
		return append(buf, e.val...)
	}
	return appendJSONString(buf, unquoteDeepWord(e.val, element))
}

// isDeepLiteral reports whether v can be written as a JSON true, false or number, or, if empties is set, as an empty
// array or object.
func isDeepLiteral(v string, empties bool) bool {
	return v == "true" || v == "false" || (empties && (v == "[]" || v == "{}")) || isJSONNumber(v)
}

var (
	jsonUnmarshalerType     = reflect.TypeFor[json.Unmarshaler]()
	jsonUnmarshalerFromType = reflect.TypeFor[json.UnmarshalerFrom]()
	jsonNumberType          = reflect.TypeFor[jsonv1.Number]()
	textUnmarshalerType     = reflect.TypeFor[encoding.TextUnmarshaler]()
	deepAnyMapType          = reflect.TypeFor[map[string]any]()
	deepAnySliceType        = reflect.TypeFor[[]any]()
)

// hasOwnDecoder reports whether a pointer to t implements json.Unmarshaler, json.UnmarshalerFrom or
// encoding.TextUnmarshaler.
func hasOwnDecoder(t reflect.Type) bool {
	pt := reflect.PointerTo(t)
	return pt.Implements(jsonUnmarshalerType) || pt.Implements(jsonUnmarshalerFromType) || pt.Implements(textUnmarshalerType)
}

// deepMapKey converts a segment to a key of type kt, as encoding/json converts the name of a JSON object member.
func deepMapKey(kt reflect.Type, seg string) (reflect.Value, bool) {
	if reflect.PointerTo(kt).Implements(textUnmarshalerType) {
		k := reflect.New(kt)
		err := k.Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(seg))
		return k.Elem(), err == nil
	}
	k := reflect.New(kt).Elem()
	switch kt.Kind() {
	case reflect.String:
		k.SetString(seg)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, err := strconv.ParseInt(seg, 10, kt.Bits())
		if err != nil {
			return k, false
		}
		k.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		n, err := strconv.ParseUint(seg, 10, kt.Bits())
		if err != nil {
			return k, false
		}
		k.SetUint(n)
	default:
		return k, false
	}
	return k, true
}

// deepField is a struct field that a JSON object member decodes into.
type deepField struct {
	name   string
	index  []int
	tagged bool
	folded string // The name without case, dashes and underscores, for a field with the case:ignore option
	order  int
}

// deepFields are the fields of a struct type, in breadth-first order.
type deepFields struct {
	fields []deepField
	exact  map[string]*deepField
}

var deepFieldsCache sync.Map // reflect.Type -> *deepFields

// lookup finds the field that a JSON member name decodes into: an exact match, else the first field with the
// case:ignore option whose name matches regardless of case, dashes and underscores.
func (df *deepFields) lookup(name string) *deepField {
	f := df.exact[name]
	if f != nil {
		return f
	}
	folded := ""
	for i := range df.fields {
		if df.fields[i].folded == "" {
			continue
		}
		if folded == "" {
			folded = foldDeepName(name)
		}
		if df.fields[i].folded == folded {
			return &df.fields[i]
		}
	}
	return nil
}

// foldDeepName returns name without dashes and underscores, and each letter as the smallest of those that are the same
// regardless of case, as the case:ignore option of encoding/json/v2 compares names.
func foldDeepName(name string) string {
	return strings.Map(func(r rune) rune {
		if r == '-' || r == '_' {
			return -1
		}
		for {
			folded := unicode.SimpleFold(r)
			if folded <= r {
				return folded
			}
			r = folded
		}
	}, name)
}

// deepFieldsOf resolves the fields of struct type t by json tag name, including the fields promoted from embedded
// structs, as encoding/json does. Of the fields that share a name, only the shallowest survives, or the one tagged
// among the shallowest. A field promoted from a struct embedded more than once at the same depth is ambiguous and
// does not survive.
func deepFieldsOf(t reflect.Type) *deepFields {
	cached, ok := deepFieldsCache.Load(t)
	if ok {
		return cached.(*deepFields)
	}
	type embedded struct {
		typ   reflect.Type
		index []int
		count int // How many times the type is embedded at its depth
	}
	var fields []deepField
	visited := map[reflect.Type]bool{}
	next := []embedded{{typ: t, count: 1}}
	for len(next) > 0 {
		current := next
		next = nil
		queued := map[reflect.Type]int{} // Position in next
		for _, st := range current {
			if visited[st.typ] {
				continue
			}
			visited[st.typ] = true
			for i := range st.typ.NumField() {
				sf := st.typ.Field(i)
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, opts, _ := strings.Cut(tag, ",")
				ft := sf.Type
				if ft.Kind() == reflect.Pointer && ft.Name() == "" {
					ft = ft.Elem()
				}
				index := append(slices.Clip(st.index), i)
				embed := slices.Contains(strings.Split(opts, ","), "embed")
				if ft.Kind() == reflect.Struct && ((sf.Anonymous && name == "") || embed) {
					k, ok := queued[ft]
					if ok {
						next[k].count++
					} else {
						queued[ft] = len(next)
						next = append(next, embedded{typ: ft, index: index, count: 1})
					}
					continue
				}
				if !sf.IsExported() || embed {
					// A field with the embed option that is not a struct holds the members that no field names
					continue
				}
				f := deepField{name: name, index: index, tagged: name != "", order: len(fields)}
				if f.name == "" {
					f.name = sf.Name
				}
				if slices.Contains(strings.Split(opts, ","), "case:ignore") {
					f.folded = foldDeepName(f.name)
				}
				fields = append(fields, f)
				if st.count > 1 {
					// A second copy makes the shallowest-field rule below drop the ambiguous field
					fields = append(fields, f)
				}
			}
		}
	}
	slices.SortFunc(fields, func(a, b deepField) int {
		c := strings.Compare(a.name, b.name)
		if c != 0 {
			return c
		}
		c = cmp.Compare(len(a.index), len(b.index))
		if c != 0 {
			return c
		}
		if a.tagged != b.tagged {
			if a.tagged {
				return -1
			}
			return 1
		}
		return cmp.Compare(a.order, b.order)
	})
	out := fields[:0]
	for i := 0; i < len(fields); {
		j := i + 1
		for j < len(fields) && fields[j].name == fields[i].name {
			j++
		}
		if j-i == 1 || len(fields[i].index) != len(fields[i+1].index) || fields[i].tagged != fields[i+1].tagged {
			out = append(out, fields[i])
		}
		i = j
	}
	fields = out
	slices.SortFunc(fields, func(a, b deepField) int {
		return cmp.Compare(a.order, b.order)
	})
	df := &deepFields{fields: fields, exact: make(map[string]*deepField, len(fields))}
	for i := range df.fields {
		df.exact[df.fields[i].name] = &df.fields[i]
	}
	actual, _ := deepFieldsCache.LoadOrStore(t, df)
	return actual.(*deepFields)
}

// deepFieldValue returns the field of struct v at index, allocating the embedded struct pointers on the way. It
// reports false for a nil pointer to an unexported embedded struct, which cannot be allocated.
func deepFieldValue(v reflect.Value, index []int) (reflect.Value, bool) {
	for i, x := range index {
		if i > 0 && v.Kind() == reflect.Pointer {
			if v.IsNil() {
				if !v.CanSet() {
					return v, false
				}
				v.Set(reflect.New(v.Type().Elem()))
			}
			v = v.Elem()
		}
		v = v.Field(x)
	}
	return v, true
}

// isJSONNumber reports whether s is a number in JSON syntax.
func isJSONNumber(s string) bool {
	i := 0
	if i < len(s) && s[i] == '-' {
		i++
	}
	if i >= len(s) {
		return false
	}
	switch {
	case s[i] == '0':
		i++
	case s[i] >= '1' && s[i] <= '9':
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
	default:
		return false
	}
	if i < len(s) && s[i] == '.' {
		i++
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			return false
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		i++
		if i < len(s) && (s[i] == '+' || s[i] == '-') {
			i++
		}
		start := i
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == start {
			return false
		}
	}
	return i == len(s)
}

// appendJSONString writes s as a quoted JSON string.
func appendJSONString(buf []byte, s string) []byte {
	const hex = "0123456789abcdef"
	buf = append(buf, '"')
	start := 0
	for i := range len(s) {
		c := s[i]
		if c >= 0x20 && c != '"' && c != '\\' {
			continue
		}
		buf = append(buf, s[start:i]...)
		switch c {
		case '"', '\\':
			buf = append(buf, '\\', c)
		case '\n':
			buf = append(buf, '\\', 'n')
		case '\r':
			buf = append(buf, '\\', 'r')
		case '\t':
			buf = append(buf, '\\', 't')
		default:
			buf = append(buf, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xF])
		}
		start = i + 1
	}
	buf = append(buf, s[start:]...)
	return append(buf, '"')
}
