package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
)

type metaHandlers struct {
	build BuildInfo
}

// Meta describes the server. It needs no sign-in and holds nothing sensitive.
type Meta struct {
	Version string `json:"version" example:"0.1.0" doc:"Release version of the server, \"dev\" for local builds"`
	Commit  string `json:"commit" example:"808c652" doc:"Git commit the server was built from"`
}

type metaOutput struct {
	Body Meta
}

func (h metaHandlers) register(api huma.API) {
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-meta",
		Method:      http.MethodGet,
		Path:        "/meta",
		Summary:     "Describe the server",
		Description: "The server's version and build. Needs no sign-in.",
		Tags:        []string{"Meta"},
	}, AccessPublic), h.get)
}

func (h metaHandlers) get(context.Context, *struct{}) (*metaOutput, error) {
	return &metaOutput{Body: Meta{Version: h.build.Version, Commit: h.build.Commit}}, nil
}
