package openapi

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/getkin/kin-openapi/openapi3gen"
	"github.com/go-hypercube/go-hypercube/web"
)

// componentCharacters replaces characters not allowed in component identifiers.
var componentCharacters = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

// schema generates a format-specific schema and normalizes 3.1 nullability.
func schema(t reflect.Type, mode string, options Options, components openapi3.Schemas) (*openapi3.SchemaRef, error) {
	if custom := options.SchemaOverrides[t]; custom != nil {
		b, err := json.Marshal(custom)
		if err != nil {
			return nil, err
		}
		var copy openapi3.SchemaRef
		err = json.Unmarshal(b, &copy)
		return &copy, err
	}
	if mode == "form" {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() == reflect.Struct {
			var fields []reflect.StructField
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if !f.IsExported() || wireField(f, "schema") == "-" {
					continue
				}
				f.Anonymous = false
				f.Tag = reflect.StructTag(string(f.Tag) + " json:" + strconv.Quote(wireField(f, "schema")))
				// Replace JSON tags rather than appending duplicate tag keys.
				f.Tag = reflect.StructTag("json:" + strconv.Quote(wireField(f, "schema")) + " schema:" + strconv.Quote(wireField(f, "schema")) + " validate:" + strconv.Quote(f.Tag.Get("validate")))
				fields = append(fields, f)
			}
			t = reflect.StructOf(fields)
		}
	}
	if err := checkType(t, options, map[reflect.Type]bool{}); err != nil {
		return nil, err
	}
	generator := openapi3gen.NewGenerator(openapi3gen.UseAllExportedFields(), openapi3gen.CreateComponentSchemas(openapi3gen.ExportComponentSchemasOptions{ExportComponentSchemas: true, ExportTopLevelSchema: true, ExportGenerics: true}), openapi3gen.CreateTypeNameGenerator(func(t reflect.Type) string {
		return mode + "_" + componentCharacters.ReplaceAllString(t.Name(), "_") + fmt.Sprintf("_%x", sha256.Sum256([]byte(t.PkgPath()+"_"+t.String())))
	}), openapi3gen.CreateFieldNameGenerator(func(f reflect.StructField, name string) string {
		if mode == "form" {
			return wireField(f, "schema")
		}
		return name
	}), openapi3gen.SchemaCustomizer(func(_ string, t reflect.Type, tag reflect.StructTag, s *openapi3.Schema) error {
		if custom := options.SchemaOverrides[t]; custom != nil && custom.Value != nil {
			*s = *custom.Value
			return nil
		}
		if t.Kind() == reflect.Func || t.Kind() == reflect.Chan || t.Kind() == reflect.UnsafePointer || t.Kind() == reflect.Complex64 || t.Kind() == reflect.Complex128 {
			return fmt.Errorf("unsupported schema type %s", t)
		}
		applyRules(s, t, tag, mode)
		return nil
	}))
	ref, err := generator.NewSchemaRefForValue(reflect.New(t).Interface(), components)
	if err != nil {
		return nil, err
	}
	visited := map[*openapi3.Schema]bool{}
	var normalize func(*openapi3.SchemaRef)
	normalize = func(r *openapi3.SchemaRef) {
		if r == nil || r.Value == nil || visited[r.Value] {
			return
		}
		s := r.Value
		visited[s] = true
		if s.Nullable {
			s.Nullable = false
			if s.Type != nil {
				types := append(openapi3.Types{}, (*s.Type)...)
				types = append(types, "null")
				s.Type = &types
			} else {
				s.AnyOf = append(s.AnyOf, &openapi3.SchemaRef{Value: &openapi3.Schema{Type: &openapi3.Types{"null"}}})
			}
		}
		for _, p := range s.Properties {
			normalize(p)
		}
		normalize(s.Items)
		normalize(s.AdditionalProperties.Schema)
		for _, v := range s.AllOf {
			normalize(v)
		}
		for _, v := range s.AnyOf {
			normalize(v)
		}
		for _, v := range s.OneOf {
			normalize(v)
		}
	}
	normalize(ref)
	for _, r := range components {
		normalize(r)
	}
	return annotateNulls(t, ref, components, map[reflect.Type]bool{}, mode == "response"), nil
}

// compile builds one complete operation and its immutable runtime plan.
func (r *registration) compile(options Options, components openapi3.Schemas, info web.RouteInfo) (*openapi3.Operation, error) {
	o := r.operation
	if o.Security != nil {
		for _, requirement := range *o.Security {
			for name := range requirement {
				if options.SecuritySchemes[name] == nil {
					return nil, fmt.Errorf("undefined security scheme %q", name)
				}
			}
		}
	}
	op := &openapi3.Operation{OperationID: o.OperationID, Summary: o.Summary, Description: o.Description, Tags: append([]string(nil), o.Tags...), Deprecated: o.Deprecated, Security: o.Security, Parameters: append(openapi3.Parameters(nil), o.Parameters...), RequestBody: o.RequestBody, Responses: openapi3.NewResponses()}
	if r.input != nil {
		if err := r.inspect(); err != nil {
			return nil, err
		}
		status := o.SuccessStatus
		if status == 0 {
			status = 200
		}
		if status < 200 || status > 299 {
			return nil, errors.New("success status must be 2xx")
		}
		empty := r.output == reflect.TypeFor[NoContent]()
		if empty != (status == 204) {
			return nil, errors.New("NoContent requires status 204 and 204 requires NoContent")
		}
		response := openapi3.NewResponse().WithDescription("Success")
		if !empty {
			ref, err := schema(r.output, "response", options, components)
			if err != nil {
				return nil, err
			}
			response.Content = openapi3.Content{"application/json": &openapi3.MediaType{Schema: ref}}
		}
		op.Responses.Set(fmt.Sprint(status), &openapi3.ResponseRef{Value: response})
		var body *binding
		files := []binding{}
		for i := range r.fields {
			b := &r.fields[i]
			switch b.source {
			case "body":
				body = b
			case "file":
				files = append(files, *b)
			default:
				ref, err := schema(b.field.Type, "parameter", options, components)
				if err != nil {
					return nil, err
				}
				if ref.Value != nil {
					applyRules(ref.Value, b.field.Type, b.field.Tag, "parameter")
				}
				required := b.source == "path" || contains(strings.Split(b.field.Tag.Get("validate"), ","), "required")
				p := &openapi3.Parameter{Name: b.name, In: b.source, Required: required, Schema: ref}
				if b.source == "query" {
					p.Style = "form"
					x := true
					p.Explode = &x
				}
				op.Parameters = append(op.Parameters, &openapi3.ParameterRef{Value: p})
			}
		}
		if body == nil && len(files) == 0 && len(o.ContentTypes) > 0 {
			return nil, errors.New("content types require a body or file field")
		}
		if body != nil || len(files) > 0 {
			request := &openapi3.RequestBody{Required: true, Content: openapi3.Content{}}
			for _, kind := range r.contentTypes() {
				if kind != "application/json" && kind != "application/x-www-form-urlencoded" && kind != "multipart/form-data" {
					return nil, errors.New("unsupported request content type")
				}
				if len(files) > 0 && kind != "multipart/form-data" {
					return nil, errors.New("upload fields require multipart content")
				}
				ref := &openapi3.SchemaRef{Value: openapi3.NewObjectSchema()}
				if body != nil {
					mode := "request"
					if kind != "application/json" {
						mode = "form"
						t := body.field.Type
						for t.Kind() == reflect.Pointer {
							t = t.Elem()
						}
						if t.Kind() != reflect.Struct {
							return nil, errors.New("form body must be a flat struct")
						}
						for i := 0; i < t.NumField(); i++ {
							f := t.Field(i)
							if !f.IsExported() || wireField(f, "schema") == "-" {
								continue
							}
							ft := f.Type
							if ft.Kind() == reflect.Slice {
								ft = ft.Elem()
							}
							if !scalarType(ft) {
								return nil, errors.New("nested form bodies are unsupported")
							}
						}
					}
					var err error
					ref, err = schema(body.field.Type, mode, options, components)
					if err != nil {
						return nil, err
					}
				}
				if len(files) > 0 {
					// Use a separate object so adding upload fields never mutates shared components.
					object := openapi3.NewObjectSchema()
					if ref.Ref != "" {
						object.AllOf = []*openapi3.SchemaRef{ref}
					} else if ref.Value != nil {
						for name, p := range ref.Value.Properties {
							object.Properties[name] = p
						}
					}
					for _, file := range files {
						if body != nil {
							t := body.field.Type
							for t.Kind() == reflect.Pointer {
								t = t.Elem()
							}
							for i := 0; i < t.NumField(); i++ {
								if wireField(t.Field(i), "schema") == file.name {
									return nil, errors.New("file and form field names collide")
								}
							}
						}
						s := openapi3.NewStringSchema().WithFormat("binary")
						if file.field.Type.Kind() == reflect.Slice {
							s = openapi3.NewArraySchema().WithItems(s)
						}
						object.Properties[file.name] = &openapi3.SchemaRef{Value: s}
						if contains(strings.Split(file.field.Tag.Get("validate"), ","), "required") {
							object.Required = append(object.Required, file.name)
						}
					}
					ref = &openapi3.SchemaRef{Value: object}
				}
				request.Content[kind] = &openapi3.MediaType{Schema: ref}
			}
			if op.RequestBody == nil {
				op.RequestBody = &openapi3.RequestBodyRef{Value: request}
			}
		}
		for _, status := range []int{400, 413, 415, 500} {
			op.Responses.Set(fmt.Sprint(status), errorResponse(info.API, false))
		}
		if info.API {
			op.Responses.Set("422", errorResponse(true, true))
		} else {
			op.Responses.Set("303", &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription("Validation failure redirects to the form; messages use the destination locale")})
			op.Responses.Set("403", errorResponse(false, false))
			op.Description += "\nBrowser requests require a CSRF token through X-CSRF-Token or the _token form field."
		}
	}
	if o.Responses != nil {
		for status, response := range o.Responses.Map() {
			op.Responses.Set(status, response)
		}
	}
	paths := map[string]bool{}
	for _, part := range strings.Split(strings.TrimSuffix(info.Path, "{$}"), "/") {
		if strings.HasPrefix(part, "{") {
			paths[strings.TrimSuffix(strings.TrimPrefix(part, "{"), "}")] = true
		}
	}
	seen := map[string]bool{}
	for _, ref := range op.Parameters {
		if ref == nil || ref.Value == nil {
			return nil, errors.New("parameters must be inline definitions")
		}
		p := ref.Value
		key := p.In + ":" + p.Name
		if p.In == "header" {
			key = strings.ToLower(key)
		}
		if seen[key] {
			return nil, errors.New("duplicate parameter")
		}
		seen[key] = true
		if p.In == "path" {
			if !paths[p.Name] || !p.Required {
				return nil, errors.New("path parameter does not match route")
			}
			delete(paths, p.Name)
		}
	}
	if len(paths) > 0 {
		return nil, errors.New("missing path parameter definitions")
	}
	return op, nil
}

// errorResponse describes the framework default renderer without fixing translated text.
func errorResponse(api, validation bool) *openapi3.ResponseRef {
	response := openapi3.NewResponse().WithDescription("Request failed; messages are localized")
	if !api {
		response.Content = openapi3.Content{"text/html": &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: openapi3.NewStringSchema()}}}
		return &openapi3.ResponseRef{Value: response}
	}
	s := openapi3.NewObjectSchema().WithProperty("message", openapi3.NewStringSchema())
	s.Required = []string{"message"}
	if validation {
		field := openapi3.NewObjectSchema().WithProperty("code", openapi3.NewStringSchema()).WithProperty("message", openapi3.NewStringSchema())
		field.Required = []string{"code", "message"}
		entries := openapi3.NewArraySchema().WithItems(field)
		fields := openapi3.NewObjectSchema()
		fields.AdditionalProperties.Schema = &openapi3.SchemaRef{Value: entries}
		s.Properties["errors"] = &openapi3.SchemaRef{Value: fields}
		s.Required = append(s.Required, "errors")
	}
	response.Content = openapi3.Content{"application/json": &openapi3.MediaType{Schema: &openapi3.SchemaRef{Value: s}}}
	return &openapi3.ResponseRef{Value: response}
}

// applyRules adds unconditional portable validation constraints to generated schemas.
func applyRules(s *openapi3.Schema, t reflect.Type, tag reflect.StructTag, mode string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Struct && mode != "response" {
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			name := wireField(f, "json")
			if mode == "form" {
				name = wireField(f, "schema")
			}
			if _, ok := s.Properties[name]; ok && contains(strings.Split(f.Tag.Get("validate"), ","), "required") {
				s.Required = append(s.Required, name)
			}
		}
	}
	if mode == "response" {
		return
	}
	rules := strings.Split(tag.Get("validate"), ",")
	if len(rules) > 0 && rules[0] != "" {
		if s.Extensions == nil {
			s.Extensions = map[string]any{}
		}
		s.Extensions["x-hypercube-validate"] = tag.Get("validate")
	}
	if contains(rules, "omitempty") || contains(rules, "omitnil") {
		return
	}
	for _, rule := range rules {
		key, value, ok := strings.Cut(rule, "=")
		if !ok {
			continue
		}
		if key == "oneof" && t.Kind() == reflect.String && !strings.Contains(value, "'") {
			for _, v := range strings.Fields(value) {
				s.Enum = append(s.Enum, v)
			}
			continue
		}
		n, err := strconv.ParseFloat(value, 64)
		if err != nil || n < 0 {
			continue
		}
		switch t.Kind() {
		case reflect.String:
			if key == "min" || key == "len" {
				s.MinLength = uint64(n)
			}
			if key == "max" || key == "len" {
				v := uint64(n)
				s.MaxLength = &v
			}
		case reflect.Slice, reflect.Array:
			if key == "min" || key == "len" {
				s.MinItems = uint64(n)
			}
			if key == "max" || key == "len" {
				v := uint64(n)
				s.MaxItems = &v
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Float32, reflect.Float64:
			if key == "min" {
				s.Min = &n
			}
			if key == "max" {
				s.Max = &n
			}
		}
	}
}

// checkType rejects non-serializable kinds before schema generators can omit them.
func checkType(t reflect.Type, options Options, seen map[reflect.Type]bool) error {
	if seen[t] || options.SchemaOverrides[t] != nil {
		return nil
	}
	seen[t] = true
	switch t.Kind() {
	case reflect.Func, reflect.Chan, reflect.UnsafePointer, reflect.Complex64, reflect.Complex128:
		return fmt.Errorf("unsupported schema type %s", t)
	case reflect.Pointer, reflect.Slice, reflect.Array:
		return checkType(t.Elem(), options, seen)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			return fmt.Errorf("map keys require an explicit schema: %s", t)
		}
		return checkType(t.Elem(), options, seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() || wireField(f, "json") == "-" {
				continue
			}
			if err := checkType(f.Type, options, seen); err != nil {
				return err
			}
		}
	}
	return nil
}

// annotateNulls preserves JSON null for pointer fields and nil collections.
func annotateNulls(t reflect.Type, ref *openapi3.SchemaRef, components openapi3.Schemas, seen map[reflect.Type]bool, nullable bool) *openapi3.SchemaRef {
	if ref == nil {
		return ref
	}
	if t.Kind() == reflect.Pointer {
		base := annotateNulls(t.Elem(), ref, components, seen, true)
		if nullable {
			return nullableRef(base)
		}
		return base
	}
	if seen[t] {
		if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
			return nullableRef(ref)
		}
		return ref
	}
	seen[t] = true
	defer delete(seen, t)
	resolved := ref
	if ref.Ref != "" {
		resolved = components[strings.TrimPrefix(ref.Ref, "#/components/schemas/")]
	}
	if resolved != nil && resolved.Value != nil {
		s := resolved.Value
		switch t.Kind() {
		case reflect.Struct:
			for i := 0; i < t.NumField(); i++ {
				f := t.Field(i)
				if !f.IsExported() {
					continue
				}
				name := wireField(f, "json")
				if property := s.Properties[name]; property != nil {
					s.Properties[name] = annotateNulls(f.Type, property, components, seen, true)
				}
			}
		case reflect.Slice, reflect.Array:
			s.Items = annotateNulls(t.Elem(), s.Items, components, seen, true)
		case reflect.Map:
			s.AdditionalProperties.Schema = annotateNulls(t.Elem(), s.AdditionalProperties.Schema, components, seen, true)
		}
	}
	if nullable && (t.Kind() == reflect.Slice || t.Kind() == reflect.Map) {
		return nullableRef(ref)
	}
	return ref
}

// nullableRef wraps a reference without making the referenced component nullable.
func nullableRef(ref *openapi3.SchemaRef) *openapi3.SchemaRef {
	return &openapi3.SchemaRef{Value: &openapi3.Schema{AnyOf: []*openapi3.SchemaRef{ref, {Value: &openapi3.Schema{Type: &openapi3.Types{"null"}}}}}}
}
