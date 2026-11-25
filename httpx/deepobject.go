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
	"cmp"
	"encoding"
	"encoding/json"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/microbus-io/errors"
	"github.com/microbus-io/fabric/internal/mem"
	"github.com/microbus-io/fabric/internal/utils"
)

// EncodeDeepObject encodes an object into string representation with bracketed nested fields names.
// For example, color[R]=100&color[G]=200&color[B]=150 .
func EncodeDeepObject(obj any) (url.Values, error) {
	buf, err := json.Marshal(obj)
	if err != nil {
		return nil, errors.Trace(err)
	}
	var m map[string]any
	err = json.Unmarshal(buf, &m)
	if err != nil {
		return nil, errors.Trace(err)
	}
	result := make(url.Values)
	encodeOne("", m, result)
	return result, nil
}

func encodeOne(prefix string, obj any, values url.Values) {
	var val string
	switch fieldObj := obj.(type) {
	case map[string]any:
		for k, v := range fieldObj {
			if prefix == "" {
				encodeOne(k, v, values)
			} else {
				encodeOne(prefix+"["+k+"]", v, values)
			}
		}
		return
	case string:
		val = fieldObj
	case bool:
		val = strconv.FormatBool(fieldObj)
	case int64:
		val = strconv.FormatInt(fieldObj, 10)
	case int:
		val = strconv.FormatInt(int64(fieldObj), 10)
	case float64:
		if fieldObj == float64(int64(fieldObj)) {
			val = strconv.FormatInt(int64(fieldObj), 10)
		} else {
			val = strconv.FormatFloat(fieldObj, 'g', -1, 64)
		}
	case float32:
		if float64(fieldObj) == float64(int64(fieldObj)) {
			val = strconv.FormatInt(int64(fieldObj), 10)
		} else {
			val = strconv.FormatFloat(float64(fieldObj), 'g', -1, 64)
		}
	default:
		if obj == nil {
			val = "null"
		} else {
			val = utils.AnyToString(fieldObj)
		}
	}
	values.Set(prefix, val)
}

// deepEntry is one argument of a deep object, with its name normalized to dot notation.
type deepEntry struct {
	key      string
	val      string
	mode     int8 // How a true, false or number value is written
	asString bool // Whether the value was last written as a JSON string
}

// Modes of writing a true, false or number value
const (
	deepByTarget int8 = iota
	deepAsString
	deepAsLiteral
)

/*
DecodeDeepObject decodes an object from a string representation with bracketed or dot-notation
nested field names. For example, color[R]=100&color[G]=200&color[B]=150 or color.R=100&color.G=200.
Maps whose keys are sequential integers starting from 0 are decoded as arrays. For example,
x[0]=a&x[1]=b&x[2]=c is decoded as {"x":["a","b","c"]}.

A value is decoded by the type of the field it targets: true, false and numbers decode as strings into string
fields and as literals elsewhere, and null decodes as null. Only the last value of a repeated argument is used.
Keys that name the same field in different notations, or a field that another key nests into, are rejected
with a Bad Request error.
*/
func DecodeDeepObject(values url.Values, obj any) error {
	if len(values) == 0 {
		return nil
	}
	entries := make([]deepEntry, 0, len(values))
	size := 2
	for k, vv := range values {
		var v string
		if len(vv) > 0 {
			v = vv[len(vv)-1]
		}
		key, seps := normalizeDeepKey(k)
		entries = append(entries, deepEntry{key: key, val: v})
		size += len(key) + len(v) + 8 + 4*seps
	}
	slices.SortFunc(entries, func(a, b deepEntry) int {
		return compareDeepKeys(a.key, b.key)
	})
	// A key and its extensions sort next to each other
	for i := 1; i < len(entries); i++ {
		prev, cur := entries[i-1].key, entries[i].key
		if cur == prev || (len(cur) > len(prev) && cur[len(prev)] == '.' && cur[:len(prev)] == prev) {
			return errors.New("conflicting values for argument '%s'", prev, http.StatusBadRequest)
		}
	}
	root := reflect.TypeOf(obj)
	// Each retry rewrites at least one value whose JSON type the target rejected
	for retries := 0; ; retries++ {
		buf := mem.Alloc(size)
		buf = appendDeepLevel(buf, entries, 0, root)
		err := json.Unmarshal(buf, obj)
		mem.Free(buf)
		if err == nil {
			return nil
		}
		var typeErr *json.UnmarshalTypeError
		if retries >= len(entries) || !errors.As(err, &typeErr) || !retypeDeepEntries(entries, typeErr) {
			return errors.Trace(err)
		}
	}
}

// retypeDeepEntries switches the true, false and number values at the path of a type error between a JSON string
// and a literal, to match the Go type the error names. It reports whether any value changed.
func retypeDeepEntries(entries []deepEntry, typeErr *json.UnmarshalTypeError) bool {
	asString := takesString(typeErr.Type)
	changed := false
	for i := range entries {
		e := &entries[i]
		if e.asString == asString || !isDeepLiteral(e.val) || !deepPathMatches(e.key, typeErr.Field) {
			continue
		}
		e.mode = deepAsLiteral
		if asString {
			e.mode = deepAsString
		}
		changed = true
	}
	return changed
}

// deepPathMatches reports whether the field path of a type error refers to key, or to an object or array that
// contains it, regardless of case.
func deepPathMatches(key string, path string) bool {
	if len(key) < len(path) || !strings.EqualFold(key[:len(path)], path) {
		return false
	}
	return len(key) == len(path) || key[len(path)] == '.'
}

// normalizeDeepKey converts bracket notation a[b][c] to dot notation a.b.c and counts the separators.
func normalizeDeepKey(k string) (key string, seps int) {
	brackets := false
	for i := range len(k) {
		switch k[i] {
		case '.':
			seps++
		case '[':
			seps++
			brackets = true
		case ']':
			brackets = true
		}
	}
	if !brackets {
		return k, seps
	}
	var b strings.Builder
	b.Grow(len(k))
	for i := range len(k) {
		switch k[i] {
		case ']':
		case '[':
			b.WriteByte('.')
		default:
			b.WriteByte(k[i])
		}
	}
	return b.String(), seps
}

// compareDeepKeys orders dot-notation keys segment by segment, a key before its extensions.
func compareDeepKeys(a, b string) int {
	for {
		segA, restA, moreA := strings.Cut(a, ".")
		segB, restB, moreB := strings.Cut(b, ".")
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

// isDeepIndex reports whether seg is the canonical decimal form of n.
func isDeepIndex(seg string, n int) bool {
	if !isDigits(seg) || (len(seg) > 1 && seg[0] == '0') {
		return false
	}
	i, err := strconv.Atoi(seg)
	return err == nil && i == n
}

// deepSegment returns the segment of key that starts at pos, and the position where it ends.
func deepSegment(key string, pos int) (seg string, end int) {
	end = strings.IndexByte(key[pos:], '.')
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

// appendDeepLevel writes the entries that share the prefix before pos as a JSON object, or as an array when their
// segments at pos are the indexes 0 to n-1. The target type t directs how leaf values are written.
func appendDeepLevel(buf []byte, entries []deepEntry, pos int, t reflect.Type) []byte {
	t = derefType(t)
	array := true
	for i, n := 0, 0; i < len(entries); n++ {
		seg, _ := deepSegment(entries[i].key, pos)
		if !isDeepIndex(seg, n) {
			array = false
			break
		}
		i = deepGroupEnd(entries, i, pos, seg)
	}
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
		childType, quoted := deepChildType(t, seg, array)
		if end == len(entries[i].key) {
			buf = appendDeepValue(buf, &entries[i], childType, quoted)
		} else {
			buf = appendDeepLevel(buf, entries[i:j], end+1, childType)
		}
		i = j
	}
	if array {
		return append(buf, ']')
	}
	return append(buf, '}')
}

// appendDeepValue writes a leaf value as a JSON literal, or as a JSON string when the target type takes a string.
// A value that is not true, false, null or a number is always a JSON string.
func appendDeepValue(buf []byte, e *deepEntry, t reflect.Type, quoted bool) []byte {
	if e.val == "null" {
		e.asString = false
		return append(buf, "null"...)
	}
	e.asString = true
	if isDeepLiteral(e.val) {
		switch e.mode {
		case deepAsLiteral:
			e.asString = false
		case deepByTarget:
			e.asString = quoted || takesString(t)
		}
	}
	if e.asString {
		return appendJSONString(buf, e.val)
	}
	return append(buf, e.val...)
}

// isDeepLiteral reports whether v can be written as a JSON true, false or number.
func isDeepLiteral(v string) bool {
	return v == "true" || v == "false" || isJSONNumber(v)
}

var (
	jsonUnmarshalerType = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
)

// derefType strips pointers from t.
func derefType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// takesString reports whether encoding/json decodes a value of type t only from a JSON string.
func takesString(t reflect.Type) bool {
	t = derefType(t)
	if t == nil {
		return false
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(jsonUnmarshalerType) {
		return false
	}
	if pt.Implements(textUnmarshalerType) {
		return true
	}
	switch t.Kind() {
	case reflect.String:
		return true
	case reflect.Slice:
		return t.Elem().Kind() == reflect.Uint8
	}
	return false
}

// deepChildType returns the type that a member named seg of a value of type t decodes into, and whether its field
// has the string option. It returns nil when the type is unknown.
func deepChildType(t reflect.Type, seg string, array bool) (reflect.Type, bool) {
	if t == nil {
		return nil, false
	}
	pt := reflect.PointerTo(t)
	if pt.Implements(jsonUnmarshalerType) || pt.Implements(textUnmarshalerType) {
		return nil, false
	}
	switch t.Kind() {
	case reflect.Struct:
		f := deepFieldsOf(t).lookup(seg)
		if f == nil {
			return nil, false
		}
		return f.typ, f.quoted
	case reflect.Map:
		return t.Elem(), false
	case reflect.Slice, reflect.Array:
		if array {
			return t.Elem(), false
		}
	}
	return nil, false
}

// deepField is a struct field that a JSON object member decodes into.
type deepField struct {
	name   string
	typ    reflect.Type
	quoted bool
	tagged bool
	depth  int
	order  int
}

// deepFields are the fields of a struct type, in breadth-first order.
type deepFields struct {
	fields []deepField
	exact  map[string]*deepField
}

var deepFieldsCache sync.Map // reflect.Type -> *deepFields

// lookup finds the field that a JSON member name decodes into: an exact match, else the first field whose name
// matches regardless of case.
func (df *deepFields) lookup(name string) *deepField {
	f := df.exact[name]
	if f != nil {
		return f
	}
	for i := range df.fields {
		if strings.EqualFold(df.fields[i].name, name) {
			return &df.fields[i]
		}
	}
	return nil
}

// deepFieldsOf resolves the fields of struct type t by json tag name, including the fields promoted from embedded
// structs. Of the fields that share a name, only the shallowest survives, or the one tagged among the shallowest.
func deepFieldsOf(t reflect.Type) *deepFields {
	cached, ok := deepFieldsCache.Load(t)
	if ok {
		return cached.(*deepFields)
	}
	type embedded struct {
		typ   reflect.Type
		depth int
	}
	var fields []deepField
	queue := []embedded{{typ: t}}
	seen := map[reflect.Type]bool{t: true}
	for q := 0; q < len(queue); q++ {
		st := queue[q]
		for i := range st.typ.NumField() {
			sf := st.typ.Field(i)
			tag := sf.Tag.Get("json")
			if tag == "-" || (!sf.IsExported() && !sf.Anonymous) {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			ft := sf.Type
			if ft.Kind() == reflect.Pointer && ft.Name() == "" {
				ft = ft.Elem()
			}
			if sf.Anonymous && name == "" {
				if ft.Kind() == reflect.Struct && !seen[ft] {
					seen[ft] = true
					queue = append(queue, embedded{typ: ft, depth: st.depth + 1})
				}
				continue
			}
			if !sf.IsExported() {
				continue
			}
			f := deepField{name: name, typ: sf.Type, tagged: name != "", depth: st.depth, order: len(fields)}
			if f.name == "" {
				f.name = sf.Name
			}
			for opt := range strings.SplitSeq(opts, ",") {
				if opt == "string" {
					f.quoted = true
				}
			}
			fields = append(fields, f)
		}
	}
	slices.SortFunc(fields, func(a, b deepField) int {
		c := strings.Compare(a.name, b.name)
		if c != 0 {
			return c
		}
		c = cmp.Compare(a.depth, b.depth)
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
		if j-i == 1 || fields[i].depth != fields[i+1].depth || fields[i].tagged != fields[i+1].tagged {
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
