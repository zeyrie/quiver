package api

import (
	"context"
	"net/http"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/domain/library"
)

type instructionResponse struct {
	ID             uuid.UUID  `json:"id"`
	Slug           string     `json:"slug"`
	Title          string     `json:"title"`
	Targets        []string   `json:"targets" doc:"Targets this fragment applies to; null means all"`
	Position       int        `json:"position" doc:"Order within the rendered document"`
	CurrentVersion int        `json:"current_version"`
	ArchivedAt     *time.Time `json:"archived_at,omitempty" doc:"When the fragment was archived"`
	Size           int64      `json:"size" doc:"Bytes of the current version's body"`
	BodySHA256     string     `json:"body_sha256" doc:"Content hash of the current version's body"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type instructionVersionResponse struct {
	ID         uuid.UUID  `json:"id"`
	Version    int        `json:"version"`
	BodySHA256 string     `json:"body_sha256" doc:"Content hash of the body, sha256:<hex>"`
	Message    string     `json:"message"`
	AuthorID   *uuid.UUID `json:"author_id,omitempty"`
	CreatedAt  time.Time  `json:"created_at"`
}

func instructionToResponse(i library.Instruction) instructionResponse {
	return instructionResponse{
		ID:             i.ID,
		Slug:           i.Slug,
		Title:          i.Title,
		Targets:        i.Targets,
		Position:       i.Position,
		CurrentVersion: i.CurrentVersion,
		ArchivedAt:     i.ArchivedAt,
		Size:           i.Size,
		BodySHA256:     i.BodySHA256.Prefixed(),
		CreatedAt:      i.CreatedAt,
		UpdatedAt:      i.UpdatedAt,
	}
}

func instructionVersionToResponse(v library.InstructionVersion) instructionVersionResponse {
	return instructionVersionResponse{
		ID:         v.ID,
		Version:    v.Version,
		BodySHA256: v.BodySHA256.Prefixed(),
		Message:    v.Message,
		AuthorID:   v.AuthorID,
		CreatedAt:  v.CreatedAt,
	}
}

func (h apiHandlers) registerInstructions(api huma.API) {
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "list-instructions",
		Method:      http.MethodGet,
		Path:        "/instructions",
		Summary:     "List instruction fragments",
		Description: "In position order, then slug. Archived fragments are left out unless include_archived=true.",
		Tags:        []string{"Library"},
	}), h.listInstructions)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "create-instruction",
		Method:        http.MethodPost,
		Path:          "/instructions",
		Summary:       "Create an instruction fragment",
		Description:   "Creates a fragment with its first version.",
		Tags:          []string{"Library"},
		DefaultStatus: http.StatusCreated,
	}), h.createInstruction)
	// The static path /instructions/order sits next to /instructions/{slug}: chi tries the static segment first and
	// falls back to {slug} for the other methods, so a fragment called "order" still works with GET, PATCH and
	// DELETE. A future PUT /instructions/{slug} would collide with this route; reserve the slug "order" first.
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "reorder-instructions",
		Method:      http.MethodPut,
		Path:        "/instructions/order",
		Summary:     "Reorder instruction fragments",
		Description: "slugs is the full new order of the active (non-archived) fragments, each exactly once. Applied in one transaction: one event, and one new revision for each profile whose rendered instructions change. A list already in the current order changes nothing. A list that isn't exactly the active fragments (one missing, or an archived or unknown slug) answers 409 stale_order; a malformed or repeated slug answers 422. Answers the active fragments in their new order.",
		Tags:        []string{"Library"},
		Errors:      []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusConflict, http.StatusUnprocessableEntity},
	}), h.reorderInstructions)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "get-instruction",
		Method:      http.MethodGet,
		Path:        "/instructions/{slug}",
		Summary:     "Get an instruction fragment",
		Description: "The fragment, its current version and body.",
		Tags:        []string{"Library"},
	}), h.getInstruction)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "update-instruction",
		Method:      http.MethodPatch,
		Path:        "/instructions/{slug}",
		Summary:     "Change an instruction fragment's title, targets or position",
		Description: "Changing targets or position bumps the revision of profiles that include the fragment. Send targets: [] to apply it to all targets.",
		Tags:        []string{"Library"},
	}), h.updateInstruction)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "create-instruction-version",
		Method:        http.MethodPost,
		Path:          "/instructions/{slug}/versions",
		Summary:       "Add a new instruction version",
		Description:   "base_version must be the current version, otherwise the server answers 409 with code stale_version. A new version bumps the revision of profiles that include the fragment. An archived fragment answers 409 instruction_archived.",
		Tags:          []string{"Library"},
		DefaultStatus: http.StatusCreated,
		Errors:        []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}), h.addInstructionVersion)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "archive-instruction",
		Method:      http.MethodDelete,
		Path:        "/instructions/{slug}",
		Summary:     "Archive an instruction fragment",
		Description: "Soft-deletes the fragment: it leaves manifests, renders and the default list, but its versions stay readable. Profiles that include it get a new revision. Archiving twice is a no-op.",
		Tags:        []string{"Library"},
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound},
	}), h.archiveInstruction)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "unarchive-instruction",
		Method:      http.MethodPost,
		Path:        "/instructions/{slug}/unarchive",
		Summary:     "Restore an archived instruction fragment",
		Description: "Clears archived_at: the fragment comes back into manifests, renders and the default list. Profiles that include it get a new revision. Unarchiving one that isn't archived is a no-op.",
		Tags:        []string{"Library"},
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound},
	}), h.unarchiveInstruction)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "list-instruction-versions",
		Method:      http.MethodGet,
		Path:        "/instructions/{slug}/versions",
		Summary:     "List an instruction fragment's versions",
		Description: "Newest first.",
		Tags:        []string{"Library"},
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound},
	}), h.listInstructionVersions)
}

type listInstructionsInput struct {
	IncludeArchived bool `query:"include_archived" doc:"Include archived instruction fragments"`
}

type listInstructionsOutput struct {
	Body struct {
		Instructions []instructionResponse `json:"instructions"`
	}
}

func (h apiHandlers) listInstructions(ctx context.Context, in *listInstructionsInput) (*listInstructionsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	list, err := h.svc.ListInstructions(ctx, a, in.IncludeArchived)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listInstructionsOutput{}
	out.Body.Instructions = make([]instructionResponse, 0, len(list))
	for _, i := range list {
		out.Body.Instructions = append(out.Body.Instructions, instructionToResponse(i))
	}
	return out, nil
}

type reorderInstructionsInput struct {
	Body struct {
		Slugs []string `json:"slugs" maxItems:"10000" doc:"Every active fragment's slug, once each, in the new order"`
	}
}

func (h apiHandlers) reorderInstructions(ctx context.Context, in *reorderInstructionsInput) (*listInstructionsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	list, err := h.svc.ReorderInstructions(ctx, a, in.Body.Slugs)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listInstructionsOutput{}
	out.Body.Instructions = make([]instructionResponse, 0, len(list))
	for _, i := range list {
		out.Body.Instructions = append(out.Body.Instructions, instructionToResponse(i))
	}
	return out, nil
}

type createInstructionInput struct {
	Body struct {
		Slug     string   `json:"slug" doc:"Fragment ID: lowercase letters, digits and single hyphens, at most 64 characters"`
		Title    string   `json:"title" doc:"What the fragment is about"`
		Targets  []string `json:"targets,omitempty" doc:"Targets it applies to; omit or send null for all"`
		Position int      `json:"position,omitempty" minimum:"-1000000" maximum:"1000000" doc:"Order within the rendered document (lower first)"`
		Body     string   `json:"body" doc:"Markdown body"`
		Message  string   `json:"message,omitempty" doc:"A short note about this version"`
	}
}

type createInstructionOutput struct {
	Body struct {
		Instruction instructionResponse        `json:"instruction"`
		Version     instructionVersionResponse `json:"version"`
	}
}

func (h apiHandlers) createInstruction(ctx context.Context, in *createInstructionInput) (*createInstructionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	frag, version, err := h.svc.CreateInstruction(ctx, a, library.CreateInstructionInput{
		Slug:     in.Body.Slug,
		Title:    in.Body.Title,
		Targets:  in.Body.Targets,
		Position: in.Body.Position,
		Body:     []byte(in.Body.Body),
		Message:  in.Body.Message,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &createInstructionOutput{}
	out.Body.Instruction = instructionToResponse(frag)
	out.Body.Version = instructionVersionToResponse(version)
	return out, nil
}

type instructionSlugInput struct {
	Slug string `path:"slug" doc:"Fragment ID"`
}

type getInstructionOutput struct {
	Body struct {
		Instruction instructionResponse        `json:"instruction"`
		Current     instructionVersionResponse `json:"current"`
		Body        string                     `json:"body" doc:"Current version's body"`
	}
}

func (h apiHandlers) getInstruction(ctx context.Context, in *instructionSlugInput) (*getInstructionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	detail, err := h.svc.GetInstruction(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &getInstructionOutput{}
	out.Body.Instruction = instructionToResponse(detail.Instruction)
	out.Body.Current = instructionVersionToResponse(detail.Version)
	out.Body.Body = string(detail.Body)
	return out, nil
}

type updateInstructionInput struct {
	Slug string `path:"slug" doc:"Fragment ID"`
	Body struct {
		Title    *string   `json:"title,omitempty" doc:"New title"`
		Targets  *[]string `json:"targets,omitempty" doc:"New targets; [] means all targets"`
		Position *int      `json:"position,omitempty" minimum:"-1000000" maximum:"1000000" doc:"New position"`
	}
}

type updateInstructionOutput struct {
	Body struct {
		Instruction instructionResponse `json:"instruction"`
	}
}

func (h apiHandlers) updateInstruction(ctx context.Context, in *updateInstructionInput) (*updateInstructionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	frag, err := h.svc.UpdateInstruction(ctx, a, in.Slug, library.UpdateInstructionInput{
		Title:    in.Body.Title,
		Targets:  in.Body.Targets,
		Position: in.Body.Position,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &updateInstructionOutput{}
	out.Body.Instruction = instructionToResponse(frag)
	return out, nil
}

type addInstructionVersionInput struct {
	Slug string `path:"slug" doc:"Fragment ID"`
	Body struct {
		Body        string `json:"body" doc:"Markdown body"`
		Message     string `json:"message,omitempty" doc:"A short note about this version"`
		BaseVersion int    `json:"base_version" minimum:"1" doc:"The version this edit is based on; must be current or the answer is 409 stale_version"`
	}
}

type addInstructionVersionOutput struct {
	Body struct {
		Version instructionVersionResponse `json:"version"`
	}
}

func (h apiHandlers) addInstructionVersion(ctx context.Context, in *addInstructionVersionInput) (*addInstructionVersionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	version, err := h.svc.AddInstructionVersion(ctx, a, in.Slug, library.AddInstructionVersionInput{
		Body:        []byte(in.Body.Body),
		Message:     in.Body.Message,
		BaseVersion: in.Body.BaseVersion,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &addInstructionVersionOutput{}
	out.Body.Version = instructionVersionToResponse(version)
	return out, nil
}

type archiveInstructionOutput struct {
	Body struct {
		Instruction instructionResponse `json:"instruction"`
	}
}

func (h apiHandlers) archiveInstruction(ctx context.Context, in *instructionSlugInput) (*archiveInstructionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	frag, err := h.svc.ArchiveInstruction(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &archiveInstructionOutput{}
	out.Body.Instruction = instructionToResponse(frag)
	return out, nil
}

func (h apiHandlers) unarchiveInstruction(ctx context.Context, in *instructionSlugInput) (*archiveInstructionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	frag, err := h.svc.UnarchiveInstruction(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &archiveInstructionOutput{}
	out.Body.Instruction = instructionToResponse(frag)
	return out, nil
}

type listInstructionVersionsOutput struct {
	Body struct {
		Versions []instructionVersionResponse `json:"versions"`
	}
}

func (h apiHandlers) listInstructionVersions(ctx context.Context, in *instructionSlugInput) (*listInstructionVersionsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := h.svc.ListInstructionVersions(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listInstructionVersionsOutput{}
	out.Body.Versions = make([]instructionVersionResponse, 0, len(versions))
	for _, v := range versions {
		out.Body.Versions = append(out.Body.Versions, instructionVersionToResponse(v))
	}
	return out, nil
}

type renderInstructionsInput struct {
	Slug   string `path:"slug" doc:"Profile slug"`
	Target string `path:"target" doc:"Target name: opencode, claude-code, codex or agents"`
}

type renderInstructionsOutput struct {
	Body struct {
		Profile  string `json:"profile"`
		Target   string `json:"target"`
		Revision int64  `json:"revision"`
		Content  string `json:"content"`
		SHA256   string `json:"sha256" doc:"Content hash of the rendered file, sha256:<hex>"`
	}
}

func (h apiHandlers) renderInstructions(ctx context.Context, in *renderInstructionsInput) (*renderInstructionsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	rendered, err := h.svc.RenderInstructions(ctx, a, in.Slug, in.Target)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &renderInstructionsOutput{}
	out.Body.Profile = rendered.Profile
	out.Body.Target = rendered.Target
	out.Body.Revision = rendered.Revision
	out.Body.Content = string(rendered.Content)
	out.Body.SHA256 = rendered.SHA256.Prefixed()
	return out, nil
}
