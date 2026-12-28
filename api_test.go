package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/web"
	"github.com/go-hypercube/go-hypercube/web/webtest"
	memorycache "github.com/go-hypercube/hypercube-cache-memory"
)

// fixture constructs an API without external services.
func fixture(t *testing.T, options ...web.Option) (*web.Server, *API) {
	t.Helper()
	application, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := application.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	server := web.New(application, options...)
	api, err := New(server, Options{Title: "Test", Version: "1", DocumentPath: "/openapi.json"})
	if err != nil {
		t.Fatal(err)
	}
	return server, api
}

// payload exercises JSON and form wire names with localized validation.
type payload struct {
	// Name must be present.
	Name string `json:"name" schema:"full_name" validate:"required"`
}

// TestTypedJSON exercises parameter binding, validation, response serialization and generation.
func TestTypedJSON(t *testing.T) {
	server, api := fixture(t)
	type input struct {
		ID    int  `path:"id"`
		Limit *int `query:"limit"`
		Body  payload
	}
	calls := 0
	server.API("/api", func(r *web.Router) {
		Handle(api, r, "POST", "/users/{id}", Operation{OperationID: "users.create", SuccessStatus: 201}, func(_ *web.Context, in *input) (payload, error) {
			calls++
			if in.ID != 42 || in.Limit == nil || *in.Limit != 0 {
				t.Error("incorrect parameter binding")
			}
			return in.Body, nil
		})
	})
	h := webtest.Prepare(t.Context(), t, server)
	request := webtest.JSONRequest(t, "POST", "/api/users/42?limit=0", payload{Name: "Ada"})
	w := webtest.Do(t, h, request)
	if w.Code != 201 || !strings.Contains(w.Body.String(), "Ada") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	for _, locale := range []string{"en", "ar"} {
		request = webtest.JSONRequest(t, "POST", "/api/users/42?limit=0", map[string]any{})
		request.Header.Set("Accept-Language", locale)
		w = webtest.Do(t, h, request)
		if w.Code != 422 || !strings.Contains(w.Body.String(), `"name"`) || strings.Contains(w.Body.String(), "Body.") {
			t.Fatalf("%d %s", w.Code, w.Body)
		}
	}
	request = webtest.JSONRequest(t, "POST", "/api/users/overflow", payload{Name: "Ada"})
	if w = webtest.Do(t, h, request); w.Code != 400 {
		t.Fatal(w.Code)
	}
	if calls != 1 {
		t.Fatal(calls)
	}
	b, err := api.Document()
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if doc["openapi"] != "3.1.0" {
		t.Fatal(doc)
	}
	b[0] = 'x'
	b2, _ := api.Document()
	if b2[0] != '{' {
		t.Fatal("document mutated")
	}
	w = webtest.Do(t, h, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
}

// TestMultipart exercises form decoding, uploaded content and validation field aliases.
func TestMultipart(t *testing.T) {
	server, api := fixture(t)
	type input struct {
		Body   payload
		Upload *multipart.FileHeader `file:"upload" validate:"required"`
	}
	server.API("/api", func(r *web.Router) {
		Handle(api, r, "POST", "/upload", Operation{OperationID: "upload", ContentTypes: []string{"multipart/form-data"}}, func(_ *web.Context, in *input) (payload, error) {
			file, err := in.Upload.Open()
			if err != nil {
				return payload{}, err
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Error(err)
				}
			}()
			b, err := io.ReadAll(file)
			if string(b) != "contents" {
				t.Error(string(b))
			}
			return in.Body, err
		})
	})
	h := webtest.Prepare(t.Context(), t, server)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("full_name", "Ada"); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("upload", "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write([]byte("contents")); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/upload", &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	w := webtest.Do(t, h, request)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// TestInvalidContracts verifies construction failures rather than request-time surprises.
func TestInvalidContracts(t *testing.T) {
	for _, name := range []string{"duplicate", "missing-path", "bad-input", "foreign", "nil-handler", "catch-all"} {
		t.Run(name, func(t *testing.T) {
			server, api := fixture(t)
			server.API("/api", func(r *web.Router) {
				switch name {
				case "duplicate":
					route := r.Get("/x", func(c *web.Context) error { return c.JSON(200, nil) })
					api.Describe(route, Operation{OperationID: "same"})
					api.Describe(route, Operation{OperationID: "same"})
				case "missing-path":
					Handle(api, r, "GET", "/x/{id}", Operation{OperationID: "x"}, func(*web.Context, *struct{}) (string, error) { return "", nil })
				case "bad-input":
					Handle(api, r, "GET", "/x", Operation{OperationID: "x"}, func(*web.Context, *int) (string, error) { return "", nil })
				case "foreign":
					other := web.New(nil)
					api.Describe(other.Get("/x", func(*web.Context) error { return nil }), Operation{OperationID: "x"})
				case "nil-handler":
					Handle[struct{}, string](api, r, "GET", "/x", Operation{OperationID: "x"}, nil)
				case "catch-all":
					Handle(api, r, "GET", "/x/{rest...}", Operation{OperationID: "x"}, func(*web.Context, *struct{}) (string, error) { return "", nil })
				}
			})
			if _, err := server.Handler(t.Context()); err == nil {
				t.Fatal("expected failure")
			}
			if _, err := api.Document(); err != ErrNotPrepared {
				t.Fatal(err)
			}
		})
	}
}

// TestScalarConversions checks overflow and pointer/list conversion without request values in errors.
func TestScalarConversions(t *testing.T) {
	var n int8
	if err := setScalar(reflect.ValueOf(&n).Elem(), "128"); err == nil {
		t.Fatal("expected overflow")
	}
	var p *bool
	if err := setScalar(reflect.ValueOf(&p).Elem(), "false"); err != nil || p == nil || *p {
		t.Fatal(p, err)
	}
}

// TestNoContent verifies status/type consistency and bodyless output.
func TestNoContent(t *testing.T) {
	server, api := fixture(t)
	server.API("", func(r *web.Router) {
		Handle(api, r, http.MethodDelete, "/item", Operation{OperationID: "delete", SuccessStatus: 204}, func(*web.Context, *struct{}) (NoContent, error) { return NoContent{}, nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	w := webtest.Do(t, h, httptest.NewRequest(http.MethodDelete, "/item", nil))
	if w.Code != 204 || w.Body.Len() != 0 {
		t.Fatal(w.Code, w.Body)
	}
}

// TestNullAndFrozenFormats catches runtime/schema drift after document preparation.
func TestNullAndFrozenFormats(t *testing.T) {
	server, api := fixture(t)
	formats := []string{"application/json"}
	type in struct {
		Body struct {
			Value string `json:"value"`
		}
	}
	called := false
	server.API("/api", func(r *web.Router) {
		Handle(api, r, "POST", "/null", Operation{OperationID: "null", ContentTypes: formats}, func(*web.Context, *in) (string, error) { called = true; return "ok", nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	formats[0] = "text/plain"
	request := webtest.JSONRequest(t, "POST", "/api/null", json.RawMessage("null"))
	w := webtest.Do(t, h, request)
	if w.Code != 400 || called {
		t.Fatalf("%d called=%v", w.Code, called)
	}
	request = webtest.JSONRequest(t, "POST", "/api/null", map[string]any{})
	w = webtest.Do(t, h, request)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
}

// TestNullableOutput validates actual zero-valued JSON against the generated response schema.
func TestNullableOutput(t *testing.T) {
	server, api := fixture(t)
	type child struct {
		Value string `json:"value"`
	}
	type output struct {
		Child *child   `json:"child"`
		Items []string `json:"items"`
	}
	server.API("", func(r *web.Router) {
		Handle(api, r, "GET", "/nullable", Operation{OperationID: "nullable"}, func(*web.Context, *struct{}) (output, error) { return output{}, nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	w := webtest.Do(t, h, httptest.NewRequest(http.MethodGet, "/nullable", nil))
	if w.Code != 200 {
		t.Fatal(w.Code)
	}
	b, _ := api.Document()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(b)
	if err != nil {
		t.Fatal(err)
	}
	schema := doc.Paths.Value("/nullable").Get.Responses.Value("200").Value.Content["application/json"].Schema.Value
	var value any
	if err = json.Unmarshal(w.Body.Bytes(), &value); err != nil {
		t.Fatal(err)
	}
	if err = schema.VisitJSON(value, openapi3.EnableJSONSchema2020()); err != nil {
		t.Fatal(err)
	}
}

// TestFormNames verifies that schema-only names and exclusions match the form decoder.
func TestFormNames(t *testing.T) {
	server, api := fixture(t)
	type body struct {
		Visible string `json:"-" schema:"visible"`
		Hidden  string `schema:"-"`
	}
	type input struct{ Body body }
	server.API("", func(r *web.Router) {
		Handle(api, r, "POST", "/form", Operation{OperationID: "form", ContentTypes: []string{"application/x-www-form-urlencoded"}}, func(_ *web.Context, in *input) (string, error) { return in.Body.Visible, nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("visible=hello"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := webtest.Do(t, h, req)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "hello") {
		t.Fatal(w.Code, w.Body)
	}
	b, _ := api.Document()
	if !bytes.Contains(b, []byte(`"visible"`)) || bytes.Contains(b, []byte(`"-":`)) {
		t.Fatal(string(b))
	}
}

// TestSecurityAndDocumentProtection verifies documentation never replaces middleware enforcement.
func TestSecurityAndDocumentProtection(t *testing.T) {
	application, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := application.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	server := web.New(application)
	protect := func(next web.Handler) web.Handler {
		return func(c *web.Context) error {
			if c.Request.Header.Get("Authorization") != "Bearer test-only" {
				return web.Abort(401, "Authentication required")
			}
			return next(c)
		}
	}
	api, err := New(server, Options{Title: "Protected", Version: "1", DocumentPath: "/schema", DocumentMiddleware: []web.Middleware{protect}, SecuritySchemes: openapi3.SecuritySchemes{"bearer": {Value: &openapi3.SecurityScheme{Type: "http", Scheme: "bearer"}}}})
	if err != nil {
		t.Fatal(err)
	}
	requirements := openapi3.SecurityRequirements{{"bearer": {}}}
	called := false
	server.Stateless(func(r *web.Router) {
		Handle(api, r, http.MethodGet, "/private", Operation{OperationID: "private", Security: &requirements}, func(*web.Context, *struct{}) (string, error) { called = true; return "private", nil }).Middleware(protect)
	})
	h := webtest.Prepare(t.Context(), t, server)
	for _, path := range []string{"/private", "/schema"} {
		w := webtest.Do(t, h, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != 401 {
			t.Fatal(path, w.Code)
		}
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer test-only")
		w = webtest.Do(t, h, req)
		if w.Code != 200 {
			t.Fatal(path, w.Code)
		}
	}
	if !called {
		t.Fatal("authenticated handler did not run")
	}
	w := webtest.Do(t, h, httptest.NewRequest(http.MethodGet, "/missing", nil))
	if !strings.Contains(w.Header().Get("Content-Type"), "text/html") {
		t.Fatal("document endpoint changed fallback errors")
	}
}

// TestBodyFailures verifies strict body parsing and prevents handler execution on failure.
func TestBodyFailures(t *testing.T) {
	server, api := fixture(t)
	server.BeforeRouting(func(next web.Handler) web.Handler { return next })
	type input struct{ Body payload }
	called := false
	server.Stateless(func(r *web.Router) {
		Handle(api, r, http.MethodPost, "/body", Operation{OperationID: "body"}, func(*web.Context, *input) (string, error) { called = true; return "", nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	for _, test := range []struct {
		body, kind string
		status     int
	}{{"", "application/json", 400}, {`{"extra":1}`, "application/json", 400}, {"{} {}", "application/json", 400}, {"name=Ada", "application/x-www-form-urlencoded", 415}, {`{"name":"` + strings.Repeat("a", (1<<20)+1) + `"}`, "application/json", 413}} {
		request := httptest.NewRequest(http.MethodPost, "/body", strings.NewReader(test.body))
		request.Header.Set("Content-Type", test.kind)
		w := webtest.Do(t, h, request)
		if w.Code != test.status {
			t.Fatalf("expected %d, got %d: %s", test.status, w.Code, w.Body)
		}
	}
	if called {
		t.Fatal("handler ran on invalid input")
	}
}

// TestUploadCleanup verifies files spilled to disk are owned by the request lifecycle.
func TestUploadCleanup(t *testing.T) {
	options := web.DefaultOptions()
	options.MaxBodyBytes = 4 << 20
	server, api := fixture(t, web.WithOptions(options))
	type input struct {
		Upload *multipart.FileHeader `file:"upload" validate:"required"`
	}
	tempName := ""
	server.Stateless(func(r *web.Router) {
		Handle(api, r, http.MethodPost, "/spill", Operation{OperationID: "spill"}, func(_ *web.Context, in *input) (string, error) {
			file, err := in.Upload.Open()
			if err != nil {
				return "", err
			}
			defer func() {
				if err := file.Close(); err != nil {
					t.Error(err)
				}
			}()
			disk, ok := file.(*os.File)
			if !ok {
				t.Error("upload did not spill to disk")
			} else {
				tempName = disk.Name()
			}
			return "uploaded", nil
		})
	})
	h := webtest.Prepare(t.Context(), t, server)
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	file, err := writer.CreateFormFile("upload", "large.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = file.Write(bytes.Repeat([]byte("a"), 2<<20)); err != nil {
		t.Fatal(err)
	}
	if err = writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/spill", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	w := webtest.Do(t, h, req)
	if w.Code != 200 || tempName == "" {
		t.Fatal(w.Code, w.Body)
	}
	if _, err = os.Stat(tempName); !os.IsNotExist(err) {
		t.Fatalf("temporary file survives: %v", err)
	}
}

// TestBrowserValidation preserves CSRF enforcement and redirect-style validation contracts.
func TestBrowserValidation(t *testing.T) {
	application, err := app.New(&app.Options{Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Cache: memorycache.New()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := application.Shutdown(ctx); err != nil {
			t.Error(err)
		}
	})
	server := web.New(application, web.WithDevelopment(true), web.WithCSRFKey([]byte(strings.Repeat("c", 32))))
	api, err := New(server, Options{Title: "Browser", Version: "1"})
	if err != nil {
		t.Fatal(err)
	}
	type input struct{ Body payload }
	called := false
	server.Web(func(r *web.Router) {
		r.Get("/token", func(c *web.Context) error { return c.Text(200, c.CSRFToken()) })
		Handle(api, r, http.MethodPost, "/form", Operation{OperationID: "browser.form", ContentTypes: []string{"application/x-www-form-urlencoded"}}, func(*web.Context, *input) (string, error) { called = true; return "ok", nil })
	})
	h := webtest.Prepare(t.Context(), t, server)
	token := webtest.Do(t, h, httptest.NewRequest(http.MethodGet, "/token", nil))
	req := httptest.NewRequest(http.MethodPost, "/form", strings.NewReader("full_name="))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-CSRF-Token", token.Body.String())
	for _, cookie := range token.Result().Cookies() {
		req.AddCookie(cookie)
	}
	w := webtest.Do(t, h, req)
	if w.Code != 303 || called {
		t.Fatal(w.Code, w.Body, called)
	}
	b, _ := api.Document()
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromData(b)
	if err != nil {
		t.Fatal(err)
	}
	responses := doc.Paths.Value("/form").Post.Responses
	if responses.Value("303") == nil || responses.Value("422") != nil {
		t.Fatal("wrong browser validation contract")
	}
}
