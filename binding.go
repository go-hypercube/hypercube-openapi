package openapi

import (
	"encoding"
	"errors"
	"fmt"
	"mime"
	"mime/multipart"
	"net/http"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-hypercube/go-hypercube/i18n"
	"github.com/go-hypercube/go-hypercube/web"
)

// binding connects an input field to its wire representation.
type binding struct {
	// index is the direct struct field index.
	index int
	// source selects path, query, header, cookie, body or file.
	source string
	// name is the wire name.
	name string
	// field carries validation and serialization tags.
	field reflect.StructField
}

// inspect constructs an immutable plan and rejects ambiguous input declarations.
func (r *registration) inspect() error {
	if r.input.Kind() != reflect.Struct {
		return errors.New("input must be a struct")
	}
	names := map[string]bool{}
	for i := 0; i < r.input.NumField(); i++ {
		f := r.input.Field(i)
		if !f.IsExported() {
			continue
		}
		b := binding{index: i, field: f}
		count := 0
		for _, source := range []string{"path", "query", "header", "cookie", "file"} {
			if name := f.Tag.Get(source); name != "" {
				b.source = source
				b.name = name
				count++
			}
		}
		if f.Name == "Body" {
			b.source = "body"
			b.name = "body"
			count++
		}
		if count != 1 {
			return fmt.Errorf("field %s must have one source tag or be Body", f.Name)
		}
		key := b.source + ":" + b.name
		if b.source == "header" {
			key = strings.ToLower(key)
		}
		if names[key] {
			return fmt.Errorf("duplicate parameter %s", key)
		}
		names[key] = true
		t := f.Type
		if b.source == "file" {
			if t != reflect.TypeFor[*multipart.FileHeader]() && t != reflect.TypeFor[[]*multipart.FileHeader]() {
				return fmt.Errorf("file %s must use file headers", f.Name)
			}
		} else if b.source != "body" {
			if t.Kind() == reflect.Slice {
				if b.source != "query" && b.source != "header" {
					return errors.New("only query and header parameters support lists")
				}
				t = t.Elem()
			}
			if !scalarType(t) {
				return fmt.Errorf("unsupported parameter type %s", t)
			}
		}
		r.fields = append(r.fields, b)
	}
	return nil
}

// scalarType reports supported scalar conversion targets.
func scalarType(t reflect.Type) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if reflect.PointerTo(t).Implements(reflect.TypeFor[encoding.TextUnmarshaler]()) {
		return true
	}
	switch t.Kind() {
	case reflect.String, reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
		return true
	}
	return false
}

// bind populates a fresh input using the prepared plan, then delegates validation to web.
func (r *registration) bind(c *web.Context, input reflect.Value) error {
	hasBody := false
	for _, b := range r.fields {
		if b.source == "body" || b.source == "file" {
			hasBody = true
		}
	}
	if hasBody {
		kind, _, err := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
		if err != nil || !contains(r.contentTypes(), kind) {
			return web.AbortLocalized(415, i18n.Message{ID: "web.unsupported_content_type"})
		}
		bodyFound := false
		for _, b := range r.fields {
			if b.source != "body" {
				continue
			}
			bodyFound = true
			field := input.Field(b.index)
			if kind == "application/json" {
				target := reflect.New(reflect.PointerTo(field.Type()))
				if err := c.Bind(target.Interface()); err != nil {
					return err
				}
				if target.Elem().IsNil() {
					return invalidInput()
				}
				field.Set(target.Elem().Elem())
			} else if err := c.Bind(field.Addr().Interface()); err != nil {
				return err
			}
		}
		if !bodyFound {
			var empty struct{}
			if err := c.Bind(&empty); err != nil {
				return err
			}
		}
	}
	for _, b := range r.fields {
		field := input.Field(b.index)
		var values []string
		switch b.source {
		case "body":
			continue
		case "path":
			values = []string{c.Param(b.name)}
		case "query":
			values = c.Request.URL.Query()[b.name]
		case "header":
			values = c.Request.Header.Values(b.name)
			if field.Kind() == reflect.Slice {
				var split []string
				for _, v := range values {
					for _, part := range strings.Split(v, ",") {
						split = append(split, strings.TrimSpace(part))
					}
				}
				values = split
			}
		case "cookie":
			cookie, err := c.Request.Cookie(b.name)
			if err == nil {
				values = []string{cookie.Value}
			} else if !errors.Is(err, http.ErrNoCookie) {
				return invalidInput()
			}
		case "file":
			if c.Request.MultipartForm != nil {
				files := c.Request.MultipartForm.File[b.name]
				if field.Kind() == reflect.Slice {
					field.Set(reflect.ValueOf(files))
				} else if len(files) > 0 {
					field.Set(reflect.ValueOf(files[0]))
				}
			}
			continue
		}
		if len(values) == 0 {
			continue
		}
		if field.Kind() == reflect.Slice {
			for _, raw := range values {
				v := reflect.New(field.Type().Elem()).Elem()
				if err := setScalar(v, raw); err != nil {
					return invalidInput()
				}
				field.Set(reflect.Append(field, v))
			}
		} else if err := setScalar(field, values[0]); err != nil {
			return invalidInput()
		}
	}
	if c.Request.MultipartForm != nil {
		for name := range c.Request.MultipartForm.File {
			found := false
			for _, b := range r.fields {
				found = found || (b.source == "file" && b.name == name)
			}
			if !found {
				return invalidInput()
			}
		}
	}
	err := c.Validate(input.Addr().Interface())
	var validation *web.ValidationError
	if !errors.As(err, &validation) {
		return err
	}
	out := &web.ValidationError{Fields: map[string][]web.Violation{}}
	for path, violations := range validation.Fields {
		for _, b := range r.fields {
			name := wireField(b.field, "json")
			if name == "-" {
				name = b.field.Name
			}
			if path != name && !strings.HasPrefix(path, name+".") && !strings.HasPrefix(path, name+"[") {
				continue
			}
			tail := strings.TrimPrefix(path, name)
			if b.source == "body" {
				path = strings.TrimPrefix(tail, ".")
				if path == "" {
					path = "body"
				}
				kind, _, _ := mime.ParseMediaType(c.Request.Header.Get("Content-Type"))
				if kind != "application/json" {
					t := b.field.Type
					for t.Kind() == reflect.Pointer {
						t = t.Elem()
					}
					if t.Kind() == reflect.Struct {
						for i := 0; i < t.NumField(); i++ {
							f := t.Field(i)
							if path == wireField(f, "json") {
								path = wireField(f, "schema")
								break
							}
						}
					}
				}
			} else {
				path = b.name + tail
			}
			break
		}
		out.Fields[path] = append(out.Fields[path], violations...)
	}
	return out
}

// invalidInput supplies a localized error without retaining user input.
func invalidInput() error {
	return web.AbortLocalized(400, i18n.Message{ID: "web.invalid_request_body"})
}

// setScalar converts with overflow checks and custom text unmarshaling support.
func setScalar(v reflect.Value, raw string) error {
	if v.Kind() == reflect.Pointer {
		v.Set(reflect.New(v.Type().Elem()))
		return setScalar(v.Elem(), raw)
	}
	if u, ok := v.Addr().Interface().(encoding.TextUnmarshaler); ok {
		return u.UnmarshalText([]byte(raw))
	}
	switch v.Kind() {
	case reflect.String:
		v.SetString(raw)
	case reflect.Bool:
		x, e := strconv.ParseBool(raw)
		if e != nil {
			return e
		}
		v.SetBool(x)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		x, e := strconv.ParseInt(raw, 10, v.Type().Bits())
		if e != nil {
			return e
		}
		v.SetInt(x)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		x, e := strconv.ParseUint(raw, 10, v.Type().Bits())
		if e != nil {
			return e
		}
		v.SetUint(x)
	case reflect.Float32, reflect.Float64:
		x, e := strconv.ParseFloat(raw, v.Type().Bits())
		if e != nil {
			return e
		}
		v.SetFloat(x)
	default:
		return errors.New("unsupported scalar")
	}
	return nil
}

// contentTypes returns explicitly selected or inferred request formats.
func (r *registration) contentTypes() []string {
	if len(r.operation.ContentTypes) > 0 {
		return r.operation.ContentTypes
	}
	for _, b := range r.fields {
		if b.source == "file" {
			return []string{"multipart/form-data"}
		}
	}
	return []string{"application/json"}
}

// contains reports exact membership in a small format list.
func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

// wireField resolves the standard serialization name for a field.
func wireField(f reflect.StructField, tag string) string {
	v := strings.Split(f.Tag.Get(tag), ",")[0]
	if v == "" {
		return f.Name
	}
	return v
}
