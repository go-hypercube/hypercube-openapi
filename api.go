// Package openapi integrates typed HTTP handlers and OpenAPI contracts with Hypercube.
package openapi

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"sync"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-hypercube/go-hypercube/web"
)

var (
	// ErrInvalidOperation identifies an invalid HTTP contract.
	ErrInvalidOperation = errors.New("invalid OpenAPI operation")
	// ErrNotPrepared identifies document access before successful preparation.
	ErrNotPrepared = errors.New("OpenAPI document is not prepared")
	// ErrResponseStarted identifies a typed handler that wrote its own response.
	ErrResponseStarted = errors.New("typed handler already started its response")
)

// Options configures one document and its optional HTTP endpoint.
type Options struct {
	// Title names the API.
	Title string
	// Version identifies the application API version.
	Version string
	// Servers lists deployment base URLs.
	Servers openapi3.Servers
	// SecuritySchemes declares authentication mechanisms, without enforcing them.
	SecuritySchemes openapi3.SecuritySchemes
	// SchemaOverrides describes custom representations by Go type.
	SchemaOverrides map[reflect.Type]*openapi3.SchemaRef
	// DocumentPath enables a stateless GET endpoint when nonempty.
	DocumentPath string
	// DocumentMiddleware protects the document endpoint.
	DocumentMiddleware []web.Middleware
}

// Operation describes a registered handler. Explicit error responses override defaults.
type Operation struct {
	// OperationID is required and unique within the document.
	OperationID string
	// Summary is a short description.
	Summary string
	// Description explains behavior and inference limitations.
	Description string
	// Tags groups operations for consumers.
	Tags []string
	// Deprecated marks an operation as deprecated.
	Deprecated bool
	// SuccessStatus is the typed response status; zero means 200.
	SuccessStatus int
	// ContentTypes selects accepted body formats; the default is JSON.
	ContentTypes []string
	// Security explicitly references configured schemes.
	Security *openapi3.SecurityRequirements
	// Parameters supplements inferred parameters, or describes an untyped handler.
	Parameters openapi3.Parameters
	// RequestBody explicitly describes an untyped body or overrides inferred documentation.
	RequestBody *openapi3.RequestBodyRef
	// Responses supplements inferred responses and replaces default error documentation.
	Responses *openapi3.Responses
}

// NoContent is the output type for typed operations returning status 204.
type NoContent struct{}

// API owns registration and one immutable prepared document. Use a separate API per server.
type API struct {
	// mu protects registration and document publication.
	mu sync.RWMutex
	// options is constructor configuration.
	options Options
	// operations preserves registration order, including duplicates for validation.
	operations []*registration
	// frozen prevents changes once preparation starts.
	frozen bool
	// document contains the successfully validated JSON snapshot.
	document []byte
}

// registration connects a contract and optional typed binding plan to its route.
type registration struct {
	// route is the core route identity.
	route *web.Route
	// operation is explicit metadata.
	operation Operation
	// input and output are nil for untyped handlers.
	input, output reflect.Type
	// fields describes the immutable input binding plan.
	fields []binding
}

// New attaches document preparation to server and optionally registers its endpoint.
func New(server *web.Server, options Options) (*API, error) {
	if server == nil || options.Title == "" || options.Version == "" {
		return nil, fmt.Errorf("%w: server, title and version are required", ErrInvalidOperation)
	}
	a := &API{options: options}
	server.AfterRoutes(a.prepare)
	if options.DocumentPath != "" {
		server.Stateless(func(r *web.Router) {
			r.Get(options.DocumentPath, func(c *web.Context) error {
				b, err := a.Document()
				if err != nil {
					return err
				}
				return c.Data(http.StatusOK, "application/json", b)
			}).Middleware(options.DocumentMiddleware...)
		})
	}
	return a, nil
}

// Describe documents an existing handler without changing its runtime behavior.
func (a *API) Describe(route *web.Route, operation Operation) *web.Route {
	a.add(&registration{route: route, operation: operation})
	return route
}

// add records a contract before preparation.
func (a *API) add(r *registration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.frozen {
		panic(web.ErrFrozen)
	}
	r.operation.ContentTypes = append([]string(nil), r.operation.ContentTypes...)
	a.operations = append(a.operations, r)
}

// Document returns an independent copy of the prepared document.
func (a *API) Document() ([]byte, error) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.document == nil {
		return nil, ErrNotPrepared
	}
	return append([]byte(nil), a.document...), nil
}

// Handle registers a typed handler. I must be a struct; O is a JSON response DTO or NoContent.
// Handlers may set headers but must return their response rather than write it.
func Handle[I, O any](a *API, router *web.Router, method, path string, operation Operation, handler func(*web.Context, *I) (O, error)) *web.Route {
	reg := &registration{operation: operation, input: reflect.TypeFor[I](), output: reflect.TypeFor[O]()}
	var h web.Handler
	if handler != nil {
		h = func(c *web.Context) error {
			var input I
			if err := reg.bind(c, reflect.ValueOf(&input).Elem()); err != nil {
				return err
			}
			output, err := handler(c, &input)
			if err != nil {
				return err
			}
			if c.ResponseStarted() {
				return ErrResponseStarted
			}
			status := operation.SuccessStatus
			if status == 0 {
				status = 200
			}
			if reg.output == reflect.TypeFor[NoContent]() {
				return c.NoContent()
			}
			return c.JSON(status, output)
		}
	}
	reg.route = router.Handle(method, path, h)
	a.add(reg)
	return reg.route
}

// prepare compiles contracts only after all framework routes have been validated.
func (a *API) prepare(ctx context.Context, routes []*web.Route) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.frozen = true
	known := map[*web.Route]bool{}
	for _, r := range routes {
		known[r] = true
	}
	doc := &openapi3.T{OpenAPI: "3.1.0", Info: &openapi3.Info{Title: a.options.Title, Version: a.options.Version}, Paths: openapi3.NewPaths(), Servers: a.options.Servers, Components: &openapi3.Components{Schemas: openapi3.Schemas{}, SecuritySchemes: a.options.SecuritySchemes}}
	ids := map[string]bool{}
	seen := map[*web.Route]bool{}
	shapes := map[string]string{}
	for _, reg := range a.operations {
		if err := ctx.Err(); err != nil {
			return err
		}
		if reg.route == nil || !known[reg.route] {
			return fmt.Errorf("%w: route belongs to another server", ErrInvalidOperation)
		}
		info := reg.route.Info()
		fail := func(err error) error {
			return fmt.Errorf("%w: %s %s (%s, operation %q): %w", ErrInvalidOperation, info.Method, info.Path, info.Source, reg.operation.OperationID, err)
		}
		if seen[reg.route] || reg.operation.OperationID == "" || ids[reg.operation.OperationID] {
			return fail(errors.New("duplicate description or missing/duplicate operation ID"))
		}
		seen[reg.route] = true
		ids[reg.operation.OperationID] = true
		path := strings.TrimSuffix(info.Path, "{$}")
		if strings.Contains(path, "...}") {
			return fail(errors.New("catch-all paths cannot be represented"))
		}
		shape := pathShape(path)
		if prior, ok := shapes[shape]; ok && prior != path {
			return fail(errors.New("inconsistent path parameter names"))
		}
		shapes[shape] = path
		if !strings.Contains(" GET POST PUT PATCH DELETE HEAD OPTIONS TRACE ", " "+info.Method+" ") {
			return fail(errors.New("unsupported HTTP method"))
		}
		op, err := reg.compile(a.options, doc.Components.Schemas, info)
		if err != nil {
			return fail(err)
		}
		item := doc.Paths.Value(path)
		if item == nil {
			item = &openapi3.PathItem{}
			doc.Paths.Set(path, item)
		}
		if item.GetOperation(info.Method) != nil {
			return fail(errors.New("duplicate path and method"))
		}
		item.SetOperation(info.Method, op)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("%w: encode document: %w", ErrInvalidOperation, err)
	}
	loader := openapi3.NewLoader()
	loader.Context = ctx
	validated, err := loader.LoadFromData(b)
	if err == nil {
		err = validated.Validate(ctx)
	}
	if err != nil {
		return fmt.Errorf("%w: validate document: %w", ErrInvalidOperation, err)
	}
	a.document = b
	return nil
}

// pathShape removes wildcard names for equivalent-path detection.
func pathShape(path string) string {
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if strings.HasPrefix(p, "{") {
			parts[i] = "{}"
		}
	}
	return strings.Join(parts, "/")
}
