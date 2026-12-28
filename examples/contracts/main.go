// Command contracts serves typed JSON, form and multipart HTTP endpoints.
package main

import (
	"context"
	"log/slog"
	"mime/multipart"
	"os"
	"os/signal"
	"syscall"

	"github.com/go-hypercube/go-hypercube/app"
	"github.com/go-hypercube/go-hypercube/web"
	openapi "github.com/go-hypercube/hypercube-openapi"
)

// contact describes the serialized input and output.
type contact struct {
	// Name is required in every supported request format.
	Name string `json:"name" schema:"name" validate:"required"`
}

// createInput accepts JSON or URL-encoded form data.
type createInput struct {
	// Body contains the contact details.
	Body contact
}

// uploadInput accepts contact fields and one multipart upload.
type uploadInput struct {
	// Body contains the contact details.
	Body contact
	// Attachment is available only for this request's lifetime.
	Attachment *multipart.FileHeader `file:"attachment" validate:"required"`
}

// main owns the application server until process cancellation.
func main() {
	if err := run(); err != nil {
		slog.Error("contracts example stopped", "error", err)
		os.Exit(1)
	}
}

// run configures contracts before serving requests.
func run() error {
	application, err := app.New(&app.Options{Logger: slog.Default()})
	if err != nil {
		return err
	}
	server := web.New(application)
	api, err := openapi.New(server, openapi.Options{Title: "Contacts", Version: "1", DocumentPath: "/openapi.json"})
	if err != nil {
		return err
	}
	server.API("/api", func(r *web.Router) {
		openapi.Handle(api, r, "POST", "/contacts", openapi.Operation{OperationID: "contacts.create", SuccessStatus: 201, ContentTypes: []string{"application/json", "application/x-www-form-urlencoded"}}, func(_ *web.Context, in *createInput) (contact, error) { return in.Body, nil })
		openapi.Handle(api, r, "POST", "/attachments", openapi.Operation{OperationID: "attachments.create"}, func(_ *web.Context, in *uploadInput) (contact, error) { return in.Body, nil })
	})
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return server.Run(ctx)
}
