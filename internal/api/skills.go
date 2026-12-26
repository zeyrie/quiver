package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"
	"uuid"

	"github.com/danielgtaylor/huma/v2"

	"github.com/zeyrie/quiver/internal/apperr"
	"github.com/zeyrie/quiver/internal/content"
	"github.com/zeyrie/quiver/internal/domain/library"
)

// maxSkillBodyBytes fits a 50 MB skill as base64 JSON (4/3 overhead) or as a multipart tar.gz with headroom.
const maxSkillBodyBytes = 72 << 20

// maxBlobBodyBytes fits a 5 MB file blob plus some, so domain limits answer with their own problem.
const maxBlobBodyBytes = 8 << 20

// uploadBody is a request body that can also arrive as multipart/form-data: a tar.gz in the "file" field plus
// optional text fields. unmarshalMultipart fills it directly, so the archive is copied once out of the request
// buffer and never goes through base64 or JSON.
type uploadBody interface {
	setUpload(fields map[string]string, tarGz []byte) error
}

// unmarshalMultipart decodes a multipart/form-data skill upload (a tar.gz in the "file" field, optional
// "message", "slug", "created_from" and "base_version" text fields) into the operation's body. Huma calls it because
// multipart/form-data is registered as a format; that keeps one operation for JSON and multipart. Huma's
// MaxBodyBytes has already bounded data.
func unmarshalMultipart(data []byte, v any) error {
	boundary := multipartBoundary(data)
	if boundary == "" {
		return errors.New("multipart body has no boundary")
	}
	target, wantsUpload := v.(uploadBody)
	reader := multipart.NewReader(bytes.NewReader(data), boundary)
	fields := map[string]string{}
	var file []byte
	haveFile := false
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("invalid multipart body: %w", err)
		}
		name := part.FormName()
		isFile := part.FileName() != "" || name == "file" || name == "tarball"
		if isFile {
			if haveFile {
				_ = part.Close()
				return errors.New("send one tar.gz file, not several")
			}
			if wantsUpload {
				file, err = io.ReadAll(part)
			} else {
				_, err = io.Copy(io.Discard, part)
			}
			_ = part.Close()
			if err != nil {
				return fmt.Errorf("read uploaded file: %w", err)
			}
			haveFile = true
			continue
		}
		switch name {
		case "message", "slug", "created_from", "base_version":
			b, err := io.ReadAll(io.LimitReader(part, maxFormFieldBytes+1))
			_ = part.Close()
			if err != nil {
				return fmt.Errorf("read form field %s: %w", name, err)
			}
			if len(b) > maxFormFieldBytes {
				return fmt.Errorf("form field %s is longer than %d bytes", name, maxFormFieldBytes)
			}
			fields[name] = string(b)
		default:
			_ = part.Close()
			return fmt.Errorf("unexpected form field %q", name)
		}
	}
	if !haveFile {
		return errors.New("no tar.gz file in the form field \"file\"")
	}
	if _, ok := fields["created_from"]; !ok {
		fields["created_from"] = library.FromCLIPush
	}
	if wantsUpload {
		return target.setUpload(fields, file)
	}
	if anyTarget, ok := v.(*any); ok {
		m := make(map[string]any, len(fields))
		for k, val := range fields {
			m[k] = val
		}
		*anyTarget = m
		return nil
	}
	return fmt.Errorf("multipart/form-data isn't accepted here")
}

// maxFormFieldBytes bounds each text field of a multipart upload.
const maxFormFieldBytes = 64 << 10

// multipartBoundary reads the boundary from the first line of a raw multipart body ("--<boundary>\r\n").
func multipartBoundary(data []byte) string {
	end := bytes.Index(data, []byte("\r\n"))
	if end < 0 {
		end = bytes.IndexByte(data, '\n')
	}
	if end < 0 {
		return ""
	}
	line := strings.TrimRight(string(data[:end]), "\r")
	if !strings.HasPrefix(line, "--") || len(line) <= 2 {
		return ""
	}
	if _, _, err := mime.ParseMediaType("multipart/form-data; boundary=" + line[2:]); err != nil {
		return ""
	}
	return line[2:]
}

// skillFileInput is one file in a JSON push.
type skillFileInput struct {
	Path          string `json:"path" doc:"Relative path in the skill, e.g. SKILL.md"`
	ContentBase64 string `json:"content_base64" doc:"File bytes, base64-encoded"`
	Mode          string `json:"mode,omitempty" doc:"0644 or 0755; default 0644"`
}

// skillFiles turns a push body into files or a tar.gz. tarGz is set when the body came as multipart.
func skillFiles(files []skillFileInput, tarGzBase64 string, tarGz []byte) ([]content.File, []byte, error) {
	if (len(files) > 0 && tarGzBase64 != "") || (tarGz != nil && (len(files) > 0 || tarGzBase64 != "")) {
		return nil, nil, apperr.Invalid("files", "send either files or tar_gz_base64, not both")
	}
	if tarGz != nil {
		return nil, tarGz, nil
	}
	if tarGzBase64 != "" {
		var err error
		tarGz, err = base64.StdEncoding.DecodeString(tarGzBase64)
		if err != nil {
			return nil, nil, apperr.Invalid("tar_gz_base64", "tar_gz_base64 is not valid base64")
		}
	}
	out := make([]content.File, 0, len(files))
	for _, f := range files {
		data, err := base64.StdEncoding.DecodeString(f.ContentBase64)
		if err != nil {
			return nil, nil, apperr.Invalid("files", fmt.Sprintf("file %q: content_base64 is not valid base64", f.Path))
		}
		out = append(out, content.File{Path: f.Path, Data: data, Mode: f.Mode})
	}
	return out, tarGz, nil
}

type skillResponse struct {
	ID             uuid.UUID  `json:"id"`
	Slug           string     `json:"slug" doc:"Skill ID; the directory name in every agent tool"`
	Origin         string     `json:"origin" doc:"own, source or local"`
	Description    string     `json:"description" doc:"Copied from SKILL.md frontmatter, for listing"`
	CurrentVersion int        `json:"current_version" doc:"Version number of the current version"`
	ArchivedAt     *time.Time `json:"archived_at,omitempty" doc:"When the skill was archived"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

type skillVersionResponse struct {
	ID          uuid.UUID      `json:"id"`
	Version     int            `json:"version"`
	TreeSHA256  string         `json:"tree_sha256" doc:"Content hash of the tree, sha256:<hex>"`
	Frontmatter map[string]any `json:"frontmatter" doc:"YAML frontmatter of SKILL.md as an object, for listing and warnings"`
	Message     string         `json:"message"`
	AuthorID    *uuid.UUID     `json:"author_id,omitempty"`
	CreatedFrom string         `json:"created_from" doc:"console, cli-push, import or source-sync"`
	CreatedAt   time.Time      `json:"created_at"`
}

type warningResponse struct {
	Code    string `json:"code" doc:"missing_description, description_too_long, frontmatter_invalid or name_mismatch"`
	Message string `json:"message"`
}

func skillToResponse(s library.Skill) skillResponse {
	return skillResponse{
		ID:             s.ID,
		Slug:           s.Slug,
		Origin:         s.Origin,
		Description:    s.Description,
		CurrentVersion: s.CurrentVersion,
		ArchivedAt:     s.ArchivedAt,
		CreatedAt:      s.CreatedAt,
		UpdatedAt:      s.UpdatedAt,
	}
}

func skillVersionToResponse(v library.SkillVersion) skillVersionResponse {
	fm := map[string]any{}
	if len(v.Frontmatter) > 0 {
		_ = json.Unmarshal(v.Frontmatter, &fm)
	}
	return skillVersionResponse{
		ID:          v.ID,
		Version:     v.Version,
		TreeSHA256:  v.TreeSHA256.Prefixed(),
		Frontmatter: fm,
		Message:     v.Message,
		AuthorID:    v.AuthorID,
		CreatedFrom: v.CreatedFrom,
		CreatedAt:   v.CreatedAt,
	}
}

func warningsToResponse(warnings []content.Warning) []warningResponse {
	out := make([]warningResponse, 0, len(warnings))
	for _, w := range warnings {
		out = append(out, warningResponse{Code: w.Code, Message: w.Message})
	}
	return out
}

func (h apiHandlers) registerSkills(api huma.API) {
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "list-skills",
		Method:      http.MethodGet,
		Path:        "/skills",
		Summary:     "List skills",
		Description: "The owner's skills sorted by slug. Archived skills are left out unless include_archived=true.",
		Tags:        []string{"Library"},
	}), h.listSkills)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "create-skill",
		Method:        http.MethodPost,
		Path:          "/skills",
		Summary:       "Create a skill",
		Description:   "Create a skill with its first version from files (JSON) or a tar.gz archive (multipart/form-data field \"file\", or tar_gz_base64). SKILL.md is stored byte-for-byte. Warnings in the response flag a missing or long description; they don't block the push.",
		Tags:          []string{"Library"},
		DefaultStatus: http.StatusCreated,
		MaxBodyBytes:  maxSkillBodyBytes,
		// The domain validates every field; skipping Huma's generic validation avoids decoding a large body
		// into a map just to check it.
		SkipValidateBody: true,
		Middlewares:      huma.Middlewares{h.uploads.middleware},
		Errors:           uploadErrors,
	}), h.createSkill)
	documentSkillUpload(api, "/skills", http.MethodPost, true, false)

	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "get-skill",
		Method:      http.MethodGet,
		Path:        "/skills/{slug}",
		Summary:     "Get a skill",
		Tags:        []string{"Library"},
	}), h.getSkill)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "update-skill",
		Method:      http.MethodPatch,
		Path:        "/skills/{slug}",
		Summary:     "Change a skill's listing description",
		Description: "Changes only the listing description; content changes go through a new version.",
		Tags:        []string{"Library"},
	}), h.updateSkill)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "archive-skill",
		Method:      http.MethodDelete,
		Path:        "/skills/{slug}",
		Summary:     "Archive a skill",
		Description: "Soft-deletes the skill: it leaves manifests and the default list, but its versions stay.",
		Tags:        []string{"Library"},
	}), h.archiveSkill)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "unarchive-skill",
		Method:      http.MethodPost,
		Path:        "/skills/{slug}/unarchive",
		Summary:     "Restore an archived skill",
		Description: "Clears archived_at: the skill comes back into manifests and the default list. Profiles that include it get a new revision. Unarchiving one that isn't archived is a no-op.",
		Tags:        []string{"Library"},
		Errors:      []int{http.StatusUnauthorized, http.StatusNotFound},
	}), h.unarchiveSkill)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "list-skill-versions",
		Method:      http.MethodGet,
		Path:        "/skills/{slug}/versions",
		Summary:     "List a skill's versions",
		Description: "Newest first.",
		Tags:        []string{"Library"},
	}), h.listSkillVersions)
	huma.Register(api, libraryOp(huma.Operation{
		OperationID:      "create-skill-version",
		Method:           http.MethodPost,
		Path:             "/skills/{slug}/versions",
		Summary:          "Push a new skill version",
		Description:      "Adds a version from files (JSON) or a tar.gz archive (multipart/form-data field \"file\", or tar_gz_base64) and makes it current. Profiles that include the skill get a new revision. base_version, when given and positive, must be the current version, otherwise the answer is 409 stale_version.",
		Tags:             []string{"Library"},
		DefaultStatus:    http.StatusCreated,
		MaxBodyBytes:     maxSkillBodyBytes,
		SkipValidateBody: true,
		Middlewares:      huma.Middlewares{h.uploads.middleware},
		Errors:           uploadErrors,
	}), h.addSkillVersion)
	documentSkillUpload(api, "/skills/{slug}/versions", http.MethodPost, false, true)

	huma.Register(api, libraryOp(huma.Operation{
		OperationID:   "restore-skill-version",
		Method:        http.MethodPost,
		Path:          "/skills/{slug}/versions/{version}/restore",
		Summary:       "Restore an old skill version",
		Description:   "Creates a new version pointing at the old version's tree and makes it current.",
		Tags:          []string{"Library"},
		DefaultStatus: http.StatusCreated,
	}), h.restoreSkillVersion)

	h.registerBlobs(api)
}

var uploadErrors = []int{
	http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusConflict,
	http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity, http.StatusTooManyRequests,
}

// documentSkillUpload adds the multipart/form-data alternative to a create-skill or push-version operation in
// the OpenAPI document. withSlug is for create-skill, withBaseVersion for push-version.
func documentSkillUpload(api huma.API, path, method string, withSlug, withBaseVersion bool) {
	item := api.OpenAPI().Paths[path]
	if item == nil {
		return
	}
	var op *huma.Operation
	if method == http.MethodPost {
		op = item.Post
	}
	if op == nil || op.RequestBody == nil {
		return
	}
	props := map[string]*huma.Schema{
		"file":         {Type: "string", Format: "binary", Description: "A tar.gz archive of the skill"},
		"message":      {Type: "string", Description: "A short note about this version"},
		"created_from": {Type: "string", Description: "Defaults to cli-push for multipart uploads"},
	}
	if withSlug {
		props["slug"] = &huma.Schema{Type: "string", Description: "Skill ID"}
	}
	if withBaseVersion {
		props["base_version"] = &huma.Schema{Type: "integer", Minimum: ptrFloat(0), Description: "If set, must be the current version or the answer is 409 stale_version"}
	}
	op.RequestBody.Content["multipart/form-data"] = &huma.MediaType{
		Schema: &huma.Schema{Type: "object", Properties: props, Required: requiredProps(withSlug)},
	}
}

func ptrFloat(f float64) *float64 { return &f }

func requiredProps(withSlug bool) []string {
	if withSlug {
		return []string{"slug", "file"}
	}
	return []string{"file"}
}

// --- skills ---

type listSkillsInput struct {
	IncludeArchived bool `query:"include_archived" doc:"Include archived skills"`
}

type listSkillsOutput struct {
	Body struct {
		Skills []skillResponse `json:"skills"`
	}
}

func (h apiHandlers) listSkills(ctx context.Context, in *listSkillsInput) (*listSkillsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	skills, err := h.svc.ListSkills(ctx, a, in.IncludeArchived)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listSkillsOutput{}
	out.Body.Skills = make([]skillResponse, 0, len(skills))
	for _, s := range skills {
		out.Body.Skills = append(out.Body.Skills, skillToResponse(s))
	}
	return out, nil
}

type createSkillBody struct {
	Slug        string           `json:"slug" doc:"Skill ID: lowercase letters, digits and single hyphens, at most 64 characters"`
	Message     string           `json:"message,omitempty" doc:"A short note about this version"`
	Files       []skillFileInput `json:"files,omitempty" doc:"Skill files; give files or tar_gz_base64, not both"`
	TarGzBase64 string           `json:"tar_gz_base64,omitempty" doc:"A tar.gz archive of the skill, base64-encoded"`
	CreatedFrom string           `json:"created_from,omitempty" doc:"console, cli-push, import or source-sync; default console (cli-push for multipart)"`

	tarGz []byte // set by a multipart upload
}

func (b *createSkillBody) setUpload(fields map[string]string, tarGz []byte) error {
	b.Slug, b.Message, b.CreatedFrom, b.tarGz = fields["slug"], fields["message"], fields["created_from"], tarGz
	return nil
}

type createSkillInput struct {
	Body createSkillBody
}

type createSkillOutput struct {
	Body struct {
		Skill    skillResponse        `json:"skill"`
		Version  skillVersionResponse `json:"version"`
		Warnings []warningResponse    `json:"warnings,omitempty" doc:"Non-fatal SKILL.md frontmatter warnings"`
	}
}

func (h apiHandlers) createSkill(ctx context.Context, in *createSkillInput) (*createSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	files, tarGz, err := skillFiles(in.Body.Files, in.Body.TarGzBase64, in.Body.tarGz)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	in.Body.tarGz, in.Body.TarGzBase64, in.Body.Files = nil, "", nil // let the request copies go
	skill, version, warnings, err := h.svc.CreateSkill(ctx, a, library.CreateSkillInput{
		Slug:        in.Body.Slug,
		Message:     in.Body.Message,
		Files:       files,
		TarGz:       tarGz,
		CreatedFrom: in.Body.CreatedFrom,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &createSkillOutput{}
	out.Body.Skill = skillToResponse(skill)
	out.Body.Version = skillVersionToResponse(version)
	out.Body.Warnings = warningsToResponse(warnings)
	return out, nil
}

type skillSlugInput struct {
	Slug string `path:"slug" doc:"Skill ID"`
}

type getSkillOutput struct {
	Body struct {
		Skill   skillResponse        `json:"skill"`
		Current skillVersionResponse `json:"current"`
	}
}

func (h apiHandlers) getSkill(ctx context.Context, in *skillSlugInput) (*getSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	skill, current, err := h.svc.GetSkill(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &getSkillOutput{}
	out.Body.Skill = skillToResponse(skill)
	out.Body.Current = skillVersionToResponse(current)
	return out, nil
}

type updateSkillInput struct {
	Slug string `path:"slug" doc:"Skill ID"`
	Body struct {
		Description string `json:"description" doc:"Listing description (doesn't change SKILL.md)"`
	}
}

type updateSkillOutput struct {
	Body struct {
		Skill skillResponse `json:"skill"`
	}
}

func (h apiHandlers) updateSkill(ctx context.Context, in *updateSkillInput) (*updateSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	skill, err := h.svc.UpdateSkillDescription(ctx, a, in.Slug, in.Body.Description)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &updateSkillOutput{}
	out.Body.Skill = skillToResponse(skill)
	return out, nil
}

type archiveSkillOutput struct {
	Body struct {
		Skill skillResponse `json:"skill"`
	}
}

func (h apiHandlers) archiveSkill(ctx context.Context, in *skillSlugInput) (*archiveSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	skill, err := h.svc.ArchiveSkill(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &archiveSkillOutput{}
	out.Body.Skill = skillToResponse(skill)
	return out, nil
}

type unarchiveSkillOutput struct {
	Body struct {
		Skill skillResponse `json:"skill"`
	}
}

func (h apiHandlers) unarchiveSkill(ctx context.Context, in *skillSlugInput) (*unarchiveSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	skill, err := h.svc.UnarchiveSkill(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &unarchiveSkillOutput{}
	out.Body.Skill = skillToResponse(skill)
	return out, nil
}

type listSkillVersionsOutput struct {
	Body struct {
		Versions []skillVersionResponse `json:"versions"`
	}
}

func (h apiHandlers) listSkillVersions(ctx context.Context, in *skillSlugInput) (*listSkillVersionsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := h.svc.ListSkillVersions(ctx, a, in.Slug)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &listSkillVersionsOutput{}
	out.Body.Versions = make([]skillVersionResponse, 0, len(versions))
	for _, v := range versions {
		out.Body.Versions = append(out.Body.Versions, skillVersionToResponse(v))
	}
	return out, nil
}

type addSkillVersionBody struct {
	Message     string           `json:"message,omitempty" doc:"A short note about this version"`
	Files       []skillFileInput `json:"files,omitempty" doc:"Skill files; give files or tar_gz_base64, not both"`
	TarGzBase64 string           `json:"tar_gz_base64,omitempty" doc:"A tar.gz archive of the skill, base64-encoded"`
	CreatedFrom string           `json:"created_from,omitempty" doc:"console, cli-push, import or source-sync; default console (cli-push for multipart)"`
	BaseVersion int              `json:"base_version,omitempty" minimum:"0" doc:"If set, must be the current version or the answer is 409 stale_version"`

	tarGz []byte // set by a multipart upload
}

func (b *addSkillVersionBody) setUpload(fields map[string]string, tarGz []byte) error {
	if _, ok := fields["slug"]; ok {
		return errors.New(`unexpected form field "slug"; the skill is in the path`)
	}
	b.Message, b.CreatedFrom, b.tarGz = fields["message"], fields["created_from"], tarGz
	if raw, ok := fields["base_version"]; ok && raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 0 {
			return errors.New("base_version must be a whole number, 0 or more")
		}
		b.BaseVersion = n
	}
	return nil
}

type addSkillVersionInput struct {
	Slug string `path:"slug" doc:"Skill ID"`
	Body addSkillVersionBody
}

type addSkillVersionOutput struct {
	Body struct {
		Version  skillVersionResponse `json:"version"`
		Warnings []warningResponse    `json:"warnings,omitempty" doc:"Non-fatal SKILL.md frontmatter warnings"`
	}
}

func (h apiHandlers) addSkillVersion(ctx context.Context, in *addSkillVersionInput) (*addSkillVersionOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	files, tarGz, err := skillFiles(in.Body.Files, in.Body.TarGzBase64, in.Body.tarGz)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	in.Body.tarGz, in.Body.TarGzBase64, in.Body.Files = nil, "", nil // let the request copies go
	version, warnings, err := h.svc.AddSkillVersion(ctx, a, in.Slug, library.AddSkillVersionInput{
		Message:     in.Body.Message,
		Files:       files,
		TarGz:       tarGz,
		CreatedFrom: in.Body.CreatedFrom,
		BaseVersion: in.Body.BaseVersion,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &addSkillVersionOutput{}
	out.Body.Version = skillVersionToResponse(version)
	out.Body.Warnings = warningsToResponse(warnings)
	return out, nil
}

type restoreSkillInput struct {
	Slug    string `path:"slug" doc:"Skill ID"`
	Version int    `path:"version" doc:"Version to restore from"`
	Body    struct {
		Message string `json:"message,omitempty" doc:"A short note for the new version"`
	}
}

type restoreSkillOutput struct {
	Body struct {
		Version skillVersionResponse `json:"version"`
	}
}

func (h apiHandlers) restoreSkillVersion(ctx context.Context, in *restoreSkillInput) (*restoreSkillOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	version, err := h.svc.RestoreSkillVersion(ctx, a, in.Slug, library.RestoreSkillInput{
		Version: in.Version,
		Message: in.Body.Message,
	})
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &restoreSkillOutput{}
	out.Body.Version = skillVersionToResponse(version)
	return out, nil
}

// --- blobs ---

func (h apiHandlers) registerBlobs(api huma.API) {
	huma.Register(api, libraryOp(huma.Operation{
		OperationID: "missing-blobs",
		Method:      http.MethodPost,
		Path:        "/blobs/missing",
		Summary:     "Find blobs the server is missing",
		Description: "Returns the hashes the caller's owner doesn't have yet, in input order. A hash that only another user has counts as missing.",
		Tags:        []string{"Blobs"},
	}), h.missingBlobs)
	huma.Register(api, withAccess(huma.Operation{
		OperationID: "get-blob",
		Method:      http.MethodGet,
		Path:        "/blobs/{sha256}",
		Summary:     "Fetch a blob",
		Description: "Raw bytes with private, immutable cache headers and the hash as ETag; If-None-Match with that ETag answers 304. A hash that doesn't exist for the caller's owner is 404, whether or not another user has it. A machine token gets only blobs reachable from its manifest; any other is the same 404.",
		Tags:        []string{"Blobs"},
		Errors:      []int{http.StatusNotFound, http.StatusUnauthorized, http.StatusForbidden},
	}, AccessUserOrMachine), h.getBlob)
	documentBlobGet(api, "/blobs/{sha256}")

	huma.Register(api, libraryOp(huma.Operation{
		OperationID:  "put-blob",
		Method:       http.MethodPut,
		Path:         "/blobs/{sha256}",
		Summary:      "Upload a blob",
		Description:  "Stores raw bytes under the caller's owner after checking they hash to the path's sha256. 413 with code quota_exceeded when the upload would take the owner past their storage quota.",
		Tags:         []string{"Blobs"},
		MaxBodyBytes: maxBlobBodyBytes,
		Middlewares:  huma.Middlewares{h.uploads.middleware},
		Errors: []int{
			http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity,
			http.StatusRequestEntityTooLarge, http.StatusTooManyRequests,
		},
	}), h.putBlob)
}

func documentBlobGet(api huma.API, path string) {
	item := api.OpenAPI().Paths[path]
	if item == nil || item.Get == nil {
		return
	}
	if resp := item.Get.Responses["200"]; resp != nil {
		resp.Content = map[string]*huma.MediaType{
			"application/octet-stream": {Schema: &huma.Schema{Type: "string", Format: "binary"}},
		}
	}
}

type missingBlobsInput struct {
	Body struct {
		SHA256 []string `json:"sha256" doc:"SHA-256 hashes as 64 hex characters"`
	}
}

type missingBlobsOutput struct {
	Body struct {
		Missing []string `json:"missing" doc:"Hashes the owner doesn't have"`
	}
}

func (h apiHandlers) missingBlobs(ctx context.Context, in *missingBlobsInput) (*missingBlobsOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	hashes := make([]content.Hash, 0, len(in.Body.SHA256))
	for _, s := range in.Body.SHA256 {
		hash, err := content.ParseHash(s)
		if err != nil {
			return nil, h.fail(ctx, err)
		}
		hashes = append(hashes, hash)
	}
	missing, err := h.svc.MissingBlobs(ctx, a, hashes)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	out := &missingBlobsOutput{}
	out.Body.Missing = make([]string, 0, len(missing))
	for _, hash := range missing {
		out.Body.Missing = append(out.Body.Missing, hash.String())
	}
	return out, nil
}

type getBlobInput struct {
	SHA256      string `path:"sha256" doc:"SHA-256 of the blob as 64 lowercase hex characters"`
	IfNoneMatch string `header:"If-None-Match" doc:"The blob's ETag from an earlier fetch; a match answers 304"`
}

// blobCacheControl lets the caller's own cache keep a blob forever (its content never changes) but keeps shared
// caches out: blobs are private to one user.
const blobCacheControl = "private, max-age=31536000, immutable"

func (h apiHandlers) getBlob(ctx context.Context, in *getBlobInput) (*huma.StreamResponse, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	hash, err := content.ParseHash(in.SHA256)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	etag := `"` + hash.String() + `"`
	headers := func(c huma.Context) {
		c.SetHeader("Cache-Control", blobCacheControl)
		c.SetHeader("ETag", etag)
		c.SetHeader("X-Content-Type-Options", "nosniff")
	}
	if etagMatches(in.IfNoneMatch, etag) {
		// Still check the caller has the blob, so a 304 never says that another user's hash exists.
		if err := h.svc.HasBlob(ctx, a, hash); err != nil {
			return nil, h.fail(ctx, err)
		}
		return &huma.StreamResponse{Body: func(c huma.Context) {
			headers(c)
			c.SetStatus(http.StatusNotModified)
		}}, nil
	}
	data, err := h.svc.GetBlob(ctx, a, hash)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	return &huma.StreamResponse{Body: func(c huma.Context) {
		headers(c)
		c.SetHeader("Content-Type", "application/octet-stream")
		c.SetStatus(http.StatusOK)
		_, _ = c.BodyWriter().Write(data)
	}}, nil
}

// etagMatches reports whether an If-None-Match header names etag (weak or strong) or is "*".
func etagMatches(header, etag string) bool {
	for candidate := range strings.SplitSeq(header, ",") {
		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")
		if candidate == "*" || candidate == etag {
			return true
		}
	}
	return false
}

type putBlobInput struct {
	SHA256  string `path:"sha256" doc:"SHA-256 of the blob as 64 lowercase hex characters"`
	RawBody []byte `contentType:"application/octet-stream" doc:"Raw blob bytes"`
}

type putBlobOutput struct{}

func (h apiHandlers) putBlob(ctx context.Context, in *putBlobInput) (*putBlobOutput, error) {
	a, err := requireActor(ctx)
	if err != nil {
		return nil, err
	}
	hash, err := content.ParseHash(in.SHA256)
	if err != nil {
		return nil, h.fail(ctx, err)
	}
	if err := h.svc.PutBlob(ctx, a, hash, in.RawBody); err != nil {
		return nil, h.fail(ctx, err)
	}
	return &putBlobOutput{}, nil
}
