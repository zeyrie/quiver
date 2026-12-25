package api

import (
	"context"
	"net/http"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/domain/library"
	"github.com/zeyrie/quiver/internal/manifest"
)

type profileResponse struct {
	ID        uuid.UUID `json:"id"`
	Slug      string    `json:"slug"`
	Name      string    `json:"name"`
	Parent    *string   `json:"parent" doc:"Slug of the parent profile, or null"`
	Targets   []string  `json:"targets" doc:"Agent targets this profile writes"`
	Revision  int64     `json:"revision" doc:"Increases whenever anything resolved into this profile changes"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type profileItemResponse struct {
	ID        uuid.UUID      `json:"id"`
	Kind      string         `json:"kind" doc:"skill or instruction_fragment"`
	RefID     uuid.UUID      `json:"ref_id"`
	RefSlug   string         `json:"ref_slug" doc:"Slug of the referenced skill or fragment"`
	RefLabel  string         `json:"ref_label" doc:"Skill description or fragment title"`
	Mode      string         `json:"mode" doc:"include or exclude"`
	Pin       *manifest.Pin  `json:"pin" doc:"Pinned version, or null for the current version"`
	Settings  map[string]any `json:"settings"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
}

func profileToResponse(p library.Profile) profileResponse {
	return profileResponse{
		ID:        p.ID,
		Slug:      p.Slug,
		Name:      p.Name,
		Parent:    p.ParentSlug,
		Targets:   p.Targets,
		Revision:  p.Revision,
		CreatedAt: p.CreatedAt,
		UpdatedAt: p.UpdatedAt,
	}
}

func profileItemToResponse(it library.ProfileItem) profileItemResponse {
	settings := it.Settings
	if settings == nil {
		settings = map[string]any{}
	}
	return profileItemResponse{
		ID:        it.ID,
		Kind:      it.Kind,
		RefID:     it.RefID,
		RefSlug:   it.RefSlug,
		RefLabel:  it.RefLabel,
		Mode:      it.Mode,
		Pin:       it.Pin,
		Settings:  settings,
		CreatedAt: it.CreatedAt,
		UpdatedAt: it.UpdatedAt,
	}
}

func profileItemsToResponse(p library.ProfileItems) (int64, []profileItemResponse) {
	items := make([]profileItemResponse, 0, len(p.Items))
	for _, it := range p.Items {
		items = append(items, profileItemToResponse(it))
	}
	return p.Revision, items
}

func (h apiHandlers) registerProfiles(api huma.API) {
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "list-profiles",
		Method:      http.MethodGet,
		Path:        "/profiles",
		Summary:     "List profiles",
		Description: "Sorted by slug.",
		Tags:        []string{"Profiles"},
	}), h.listProfiles)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "create-profile",
		Method:        http.MethodPost,
		Path:          "/profiles",
		Summary:       "Create a profile",
		Description:   "Creates a profile at revision 1. A parent must not have a parent itself (one level of inheritance). Without targets, a child takes its parent's targets and a root profile takes all targets.",
		Tags:          []string{"Profiles"},
		DefaultStatus: http.StatusCreated,
	}), h.createProfile)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "get-profile",
		Method:      http.MethodGet,
		Path:        "/profiles/{slug}",
		Summary:     "Get a profile",
		Tags:        []string{"Profiles"},
	}), h.getProfile)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "update-profile",
		Method:      http.MethodPatch,
		Path:        "/profiles/{slug}",
		Summary:     "Change a profile",
		Description: "Changes name, targets or parent. Send parent as \"\" to remove the parent. Any change bumps the revision.",
		Tags:        []string{"Profiles"},
	}), h.updateProfile)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "delete-profile",
		Method:        http.MethodDelete,
		Path:          "/profiles/{slug}",
		Summary:       "Delete a profile",
		Description:   "Deletes a profile and its items. A profile with child profiles can't be deleted (409 has_children).",
		Tags:          []string{"Profiles"},
		DefaultStatus: http.StatusNoContent,
	}), h.deleteProfile)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "get-profile-items",
		Method:      http.MethodGet,
		Path:        "/profiles/{slug}/items",
		Summary:     "Get a profile's items and revision",
		Tags:        []string{"Profiles"},
	}), h.getProfileItems)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "replace-profile-items",
		Method:      http.MethodPut,
		Path:        "/profiles/{slug}/items",
		Summary:     "Replace a profile's items",
		Description: "Full replace with optimistic concurrency: base_revision must equal the current revision or the answer is 409 stale_revision. The profile's revision increases, and so does every child profile's.",
		Tags:        []string{"Profiles"},
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity},
	}), h.replaceProfileItems)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "get-profile-manifest",
		Method:      http.MethodGet,
		Path:        "/profiles/{slug}/manifest",
		Summary:     "Preview a profile's manifest",
		Description: "What a machine on this profile would get: parent inheritance, excludes and pins resolved, current versions filled in.",
		Tags:        []string{"Profiles"},
	}), h.getProfileManifest)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "render-profile-instructions",
		Method:      http.MethodGet,
		Path:        "/profiles/{slug}/instructions/{target}",
		Summary:     "Preview a profile's rendered instructions file",
		Description: "Renders the instructions file for one of the profile's targets: a generated header, then the selected fragment bodies in position order. A target the profile doesn't have is 422.",
		Tags:        []string{"Profiles"},
	}), h.renderInstructions)
}

type listProfilesOutput struct {
	Body struct {
		Profiles []profileResponse `json:"profiles"`
	}
}

func (h apiHandlers) listProfiles(ctx context.Context, _ *struct{}) (*listProfilesOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	profiles, err := h.svc.ListProfiles(ctx, a)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listProfilesOutput{}
	out.Body.Profiles = make([]profileResponse, 0, len(profiles))
	for _, p := range profiles {
		out.Body.Profiles = append(out.Body.Profiles, profileToResponse(p))
	}
	return out, nil
}

type createProfileInput struct {
	Body struct {
		Slug    string   `json:"slug" doc:"Profile ID: lowercase letters, digits and single hyphens, at most 64 characters"`
		Name    string   `json:"name" doc:"Display name"`
		Parent  string   `json:"parent,omitempty" doc:"Slug of the parent profile (optional; one level only)"`
		Targets []string `json:"targets,omitempty" doc:"Agent targets; omit to inherit the parent's, or all for a root profile"`
	}
}

type createProfileOutput struct {
	Body struct {
		Profile profileResponse `json:"profile"`
	}
}

func (h apiHandlers) createProfile(ctx context.Context, in *createProfileInput) (*createProfileOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := h.svc.CreateProfile(ctx, a, library.CreateProfileInput{
		Slug:       in.Body.Slug,
		Name:       in.Body.Name,
		ParentSlug: in.Body.Parent,
		Targets:    in.Body.Targets,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &createProfileOutput{}
	out.Body.Profile = profileToResponse(profile)
	return out, nil
}

type profileSlugInput struct {
	Slug string `path:"slug" doc:"Profile slug"`
}

type getProfileOutput struct {
	Body struct {
		Profile profileResponse `json:"profile"`
	}
}

func (h apiHandlers) getProfile(ctx context.Context, in *profileSlugInput) (*getProfileOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := h.svc.GetProfile(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &getProfileOutput{}
	out.Body.Profile = profileToResponse(profile)
	return out, nil
}

type updateProfileInput struct {
	Slug string `path:"slug" doc:"Profile slug"`
	Body struct {
		Name    *string   `json:"name,omitempty" doc:"New display name"`
		Targets *[]string `json:"targets,omitempty" doc:"New targets (subset of opencode, claude-code, codex, agents)"`
		Parent  *string   `json:"parent,omitempty" doc:"New parent slug; \"\" removes the parent"`
	}
}

type updateProfileOutput struct {
	Body struct {
		Profile profileResponse `json:"profile"`
	}
}

func (h apiHandlers) updateProfile(ctx context.Context, in *updateProfileInput) (*updateProfileOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	profile, err := h.svc.UpdateProfile(ctx, a, in.Slug, library.UpdateProfileInput{
		Name:       in.Body.Name,
		Targets:    in.Body.Targets,
		ParentSlug: in.Body.Parent,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &updateProfileOutput{}
	out.Body.Profile = profileToResponse(profile)
	return out, nil
}

type deleteProfileOutput struct{}

func (h apiHandlers) deleteProfile(ctx context.Context, in *profileSlugInput) (*deleteProfileOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	if err := h.svc.DeleteProfile(ctx, a, in.Slug); err != nil {
		return nil, h.fail(ctx, err)
	}
	return &deleteProfileOutput{}, nil
}

type profileItemsOutput struct {
	Body struct {
		Revision int64                 `json:"revision" doc:"Current profile revision"`
		Items    []profileItemResponse `json:"items"`
	}
}

func (h apiHandlers) getProfileItems(ctx context.Context, in *profileSlugInput) (*profileItemsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	items, err := h.svc.GetProfileItems(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	revision, list := profileItemsToResponse(items)
	out := &profileItemsOutput{}
	out.Body.Revision = revision
	out.Body.Items = list
	return out, nil
}

type profileItemInput struct {
	Kind     string         `json:"kind" doc:"skill or instruction_fragment"`
	RefID    uuid.UUID      `json:"ref_id" doc:"ID of the referenced skill or fragment"`
	Mode     string         `json:"mode" doc:"include or exclude (exclude removes something inherited from the parent)"`
	Pin      *manifest.Pin  `json:"pin,omitempty" doc:"Pin a version, e.g. {\"version\": 2}; omit for the current version"`
	Settings map[string]any `json:"settings,omitempty" doc:"Per-item options; {} for now"`
}

type replaceProfileItemsInput struct {
	Slug string `path:"slug" doc:"Profile slug"`
	Body struct {
		BaseRevision int64              `json:"base_revision" doc:"The revision the edit is based on; 409 stale_revision if not current"`
		Items        []profileItemInput `json:"items" doc:"The complete new list of items"`
	}
}

type replaceProfileItemsOutput struct {
	Body struct {
		Revision int64                 `json:"revision" doc:"New profile revision"`
		Items    []profileItemResponse `json:"items"`
	}
}

func (h apiHandlers) replaceProfileItems(ctx context.Context, in *replaceProfileItemsInput) (*replaceProfileItemsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	items := make([]library.ItemInput, 0, len(in.Body.Items))
	for _, it := range in.Body.Items {
		items = append(items, library.ItemInput{
			Kind:     it.Kind,
			RefID:    it.RefID,
			Mode:     it.Mode,
			Pin:      it.Pin,
			Settings: it.Settings,
		})
	}
	result, err := h.svc.ReplaceProfileItems(ctx, a, in.Slug, in.Body.BaseRevision, items)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	revision, list := profileItemsToResponse(result)
	out := &replaceProfileItemsOutput{}
	out.Body.Revision = revision
	out.Body.Items = list
	return out, nil
}

type getProfileManifestOutput struct {
	Body manifest.Manifest
}

func (h apiHandlers) getProfileManifest(ctx context.Context, in *profileSlugInput) (*getProfileManifestOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	m, err := h.svc.ResolveManifest(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return &getProfileManifestOutput{Body: m}, nil
}
