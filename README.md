# Hypercube OpenAPI

Optional typed HTTP handlers and OpenAPI 3.1 contracts for Hypercube. The framework
never imports this module. Register contracts before preparing the server.

```go
site := web.New(application)
api, err := openapi.New(site, openapi.Options{
    Title: "Contacts", Version: "1", DocumentPath: "/openapi.json",
})
// Handle err before using api.
site.API("/api", func(r *web.Router) {
    openapi.Handle(api, r, "POST", "/contacts", openapi.Operation{
        OperationID: "contacts.create", SuccessStatus: 201,
    }, func(c *web.Context, in *CreateContact) (Contact, error) {
        return Contact{Name: in.Body.Name}, nil
    })
})
```

`CreateContact` is a struct with a `Body` DTO field. JSON uses `json` tags; forms use
`schema` tags. Apply standard `validate` tags to input fields. Parameter fields use
`path:"id"`, `query:"limit"`, `header:"X-Request-ID"`, or `cookie:"preference"`.
Optional scalar parameters use pointers; query/header lists use slices. Header
lists use comma separation. Scalar conversion checks overflow and supports
`encoding.TextUnmarshaler`. Missing required values use validator semantics:
use a pointer with `validate:"required"` when zero or false is a valid value.

Declare accepted formats with `Operation.ContentTypes`. The default is JSON,
or multipart when upload fields exist. URL-encoded and multipart body DTOs are
flat structs with scalar/pointer/slice fields. Uploads are separate input fields:
`Upload *multipart.FileHeader` with `file:"upload" validate:"required"`, or
`[]*multipart.FileHeader` for multiple files. Open files inside the handler, close
those streams, and finish using uploads before the request returns. Hypercube
owns body limits and temporary-file cleanup.

Handlers receive the real request context and run inside ordinary framework
middleware. Return a DTO and error; set headers if needed, but do not write the
response yourself. Responses use the server's JSON codec. Success defaults to
200; `NoContent` requires `SuccessStatus: 204`. Validation failures reuse the
framework's localized error renderer: API 422 responses contain stable codes and
translated messages; browser failures redirect with flashed errors. Try the same
invalid request with `Accept-Language: en` and `Accept-Language: ar`.

Only typed and explicitly described routes are documented. `api.Describe(route,
operation)` describes an untyped handler using explicit OpenAPI parameters, body
and responses. It never changes handler behavior. Operation IDs are required and
unique. Errors during schema/operation construction fail `Handler`/`Run`, before
traffic is accepted. `errors.Is(err, openapi.ErrInvalidOperation)` identifies
contract failures. `Document()` returns an independent JSON copy after successful
preparation, even when serving is disabled (`DocumentPath: ""`).

Authentication remains explicit: register `auth.RequireAuth(auth.BearerGuard)`
on the returned route and declare the matching `Operation.Security` and
`Options.SecuritySchemes`. Security metadata does not enforce authentication or
infer middleware. Document cookies using an OpenAPI apiKey scheme with `in:
cookie`. Use browser scopes for cookie-authenticated mutations so CSRF applies.
Document serving is stateless and inherits global middleware; use
`Options.DocumentMiddleware` to protect it independently. No UI is bundled.

## Inference limitations

Schemas describe serialization tags, common scalar/container types and portable
unconditional validator constraints. Conditional/custom rules remain runtime
validation and are exposed as `x-hypercube-validate`; they are not fully expressed
as JSON Schema. Custom JSON codecs/marshalers and text scalar representations
need `Options.SchemaOverrides` keyed by Go type. Explicit request-body and response
overrides describe custom encodings/error handlers; they do not install runtime
schema validation. Authentication and arbitrary handler errors require explicit
metadata. Custom error renderers must override the default error responses.

Catch-all routes and nonstandard methods cannot be represented by this integration;
leave those routes undescribed. GET implies HEAD at runtime but does not create a
second documented operation. A trailing `{$}` becomes a trailing slash. Nested
form objects are unsupported; nested and recursive JSON DTOs are supported.

## Development

This initial checkout uses a sibling framework replacement. The framework must
include `Server.AfterRoutes` and `Route.Info` from issue #32. Publishing and CI
pinning require publishing that core revision first; never substitute current
sibling branches for declared compatibility checks.

Run `go mod tidy`, `make fmt`, `make test`, `make lint`, `make race`,
`make ci-check` and `make ci-test`. See [local CI](docs/local-ci.md).

See [authenticated contracts](docs/authenticated.md) for a complete route
registration example using `hypercube-auth` and localized request commands.
Run `go run ./examples/contracts` for SQL-free JSON, form and multipart endpoints.
