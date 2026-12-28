# Authenticated contracts and localized validation

Install and configure `hypercube-auth` on the application using its normal plugin
setup and explicit migrations. Register a contract alongside real authentication
middleware:

```go
import (
    "net/http"

    "github.com/getkin/kin-openapi/openapi3"
    "github.com/go-hypercube/go-hypercube/web"
    auth "github.com/go-hypercube/hypercube-auth"
    openapi "github.com/go-hypercube/hypercube-openapi"
)

type UpdateProfile struct {
    Body struct {
        Name string `json:"name" validate:"required,min=2"`
    }
}

type Profile struct {
    Name string `json:"name"`
}

// Call after installing the authentication plugin, before site.Handler/site.Run.
func RegisterProfile(site *web.Server) error {
    api, err := openapi.New(site, openapi.Options{
        Title: "Profiles", Version: "1", DocumentPath: "/openapi.json",
        SecuritySchemes: openapi3.SecuritySchemes{
            "bearer": &openapi3.SecuritySchemeRef{Value: &openapi3.SecurityScheme{
                Type: "http", Scheme: "bearer",
            }},
        },
    })
    if err != nil { return err }
    requirements := openapi3.SecurityRequirements{{"bearer": []string{}}}
    site.API("/api", func(r *web.Router) {
        openapi.Handle(api, r, http.MethodPut, "/profile", openapi.Operation{
            OperationID: "profile.update",
            Security: &requirements,
            Responses: openapi3.NewResponses(
                openapi3.WithStatus(http.StatusUnauthorized,
                    &openapi3.ResponseRef{Value: openapi3.NewResponse().WithDescription("Authentication required")}),
            ),
        }, func(c *web.Context, in *UpdateProfile) (Profile, error) {
            // The existing auth middleware has authenticated this request.
            return Profile{Name: in.Body.Name}, nil
        }).Middleware(auth.RequireAuth(auth.BearerGuard))
    })
    return nil
}
```

Use a real access token obtained through the application's authentication flow.
No token is embedded in this example. Without a token, the auth middleware rejects
the request before the typed handler. With a valid token and invalid input, the
framework produces localized validation errors:

```sh
curl -X PUT http://localhost:8080/api/profile \
  -H "Authorization: Bearer $ACCESS_TOKEN" \
  -H 'Content-Type: application/json' -H 'Accept-Language: en' -d '{}'
curl -X PUT http://localhost:8080/api/profile \
  -H "Authorization: Bearer $ACCESS_TOKEN" \
  -H 'Content-Type: application/json' -H 'Accept-Language: ar' -d '{}'
```

Both responses have status 422 and `errors.name[0].code == "required"`; their
messages and `Content-Language` differ. The OpenAPI document remains independent
of the request language. Additional authorization checks can declare 403 using
an explicit response and the corresponding application middleware.

For cookie authentication, declare an `apiKey` security scheme with `In: "cookie"`
and the configured session cookie name. Register mutations in `site.Web` scopes
and provide valid CSRF tokens. Browser validation failures redirect with flashed
errors rather than returning the API 422 representation. Custom error renderers
must supply matching response metadata.
