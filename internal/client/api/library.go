package api

// The library endpoints `quiver import` uses (docs/04-api.md#library), with a machine grant's access token
// (qv_pat_…), and the grant endpoints themselves (docs/04-api.md#machine-grants).

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"time"
)

// --- machine grants (machine token) ---

// GrantStarted is POST /machines/me/grants.
type GrantStarted struct {
	Grant                   Grant  `json:"grant"`
	UserCode                string `json:"user_code"`
	VerificationURI         string `json:"verification_uri"`
	VerificationURIComplete string `json:"verification_uri_complete"`
	ExpiresIn               int    `json:"expires_in"`
	Interval                int    `json:"interval"`
}

// Grant is a machine grant (no code, no token).
type Grant struct {
	ID        string    `json:"id"`
	MachineID string    `json:"machine_id"`
	Purpose   string    `json:"purpose"`
	Profile   string    `json:"profile"`
	Status    string    `json:"status"`
	ExpiresAt time.Time `json:"expires_at"`
}

// GrantToken is a grant's access token, returned once.
type GrantToken struct {
	Pending   bool     `json:"-"`
	Token     string   `json:"token"`
	ExpiresIn int      `json:"expires_in"`
	Scopes    []string `json:"scopes"`
}

// Grant outcomes that end waiting.
var (
	ErrGrantExpired = errors.New("the request expired before it was approved")
	ErrGrantDenied  = errors.New("the request was denied in the console")
)

// RequestGrant asks for a short-lived access token for import, which may also move this machine to profile.
func (c *Client) RequestGrant(ctx context.Context, profile string) (*GrantStarted, error) {
	var out GrantStarted
	if err := c.jsonCall(ctx, http.MethodPost, "/api/v1/machines/me/grants", map[string]string{"purpose": "import", "profile": profile}, &out); err != nil {
		return nil, err
	}
	if out.Grant.ID == "" || out.UserCode == "" {
		return nil, errors.New("the server's grant answer is missing the grant or its code")
	}
	return &out, nil
}

// PickUpGrant asks for the grant's token: Pending until it's approved.
func (c *Client) PickUpGrant(ctx context.Context, id string) (*GrantToken, error) {
	resp, err := c.do(ctx, http.MethodPost, "/api/v1/machines/me/grants/"+url.PathEscape(id)+"/token", nil, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusPreconditionRequired {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return &GrantToken{Pending: true}, nil
	}
	if resp.StatusCode/100 != 2 {
		err := decodeError(resp)
		var p *Problem
		if errors.As(err, &p) {
			switch {
			case p.Code == "authorization_pending" || p.Code == "conflict_retry":
				return &GrantToken{Pending: true}, nil
			case p.Code == "expired_token" || resp.StatusCode == http.StatusGone:
				return nil, ErrGrantExpired
			case p.Code == "access_denied":
				return nil, ErrGrantDenied
			}
		}
		return nil, err
	}
	var out GrantToken
	if err := decodeJSON(resp, &out); err != nil {
		return nil, err
	}
	if out.Token == "" {
		return nil, errors.New("the server approved the request but sent no token")
	}
	return &out, nil
}

// RevokeGrant ends a grant; its token stops working.
func (c *Client) RevokeGrant(ctx context.Context, id string) error {
	return c.jsonCall(ctx, http.MethodDelete, "/api/v1/machines/me/grants/"+url.PathEscape(id), nil, nil)
}

// RevokeSelf revokes the calling machine on the server (DELETE /machines/me, `quiver unenroll`): its token stops
// working at once. A machine the server had revoked already answers ErrMachineRevoked, as any other call does.
func (c *Client) RevokeSelf(ctx context.Context) error {
	return c.jsonCall(ctx, http.MethodDelete, "/api/v1/machines/me", nil, nil)
}

// --- library (access token) ---

// Skill is a library skill.
type Skill struct {
	ID             string     `json:"id"`
	Slug           string     `json:"slug"`
	Origin         string     `json:"origin"`
	CurrentVersion int        `json:"current_version"`
	ArchivedAt     *time.Time `json:"archived_at"`
}

// SkillVersion is one version of a skill.
type SkillVersion struct {
	Version    int    `json:"version"`
	TreeSHA256 string `json:"tree_sha256"` // sha256:<hex>
}

// SkillDetail is GET /skills/{slug}.
type SkillDetail struct {
	Skill   Skill        `json:"skill"`
	Current SkillVersion `json:"current"`
}

// SkillFile is one file of a skill push.
type SkillFile struct {
	Path string
	Data []byte
	Mode string // 0644 or 0755
}

// SkillPush is the content of a new skill or version.
type SkillPush struct {
	Message string
	Files   []SkillFile
}

func (p SkillPush) body(slug string) map[string]any {
	files := make([]map[string]string, 0, len(p.Files))
	for _, f := range p.Files {
		files = append(files, map[string]string{"path": f.Path, "content_base64": base64.StdEncoding.EncodeToString(f.Data), "mode": f.Mode})
	}
	b := map[string]any{"files": files, "message": p.Message, "created_from": "import"}
	if slug != "" {
		b["slug"] = slug
	}
	return b
}

// ListSkills is GET /skills?include_archived=true.
func (c *Client) ListSkills(ctx context.Context) ([]Skill, error) {
	var out struct {
		Skills []Skill `json:"skills"`
	}
	err := c.jsonCall(ctx, http.MethodGet, "/api/v1/skills?include_archived=true", nil, &out)
	return out.Skills, err
}

// GetSkill is GET /skills/{slug}.
func (c *Client) GetSkill(ctx context.Context, slug string) (*SkillDetail, error) {
	var out SkillDetail
	if err := c.jsonCall(ctx, http.MethodGet, "/api/v1/skills/"+url.PathEscape(slug), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateSkill is POST /skills (created_from import).
func (c *Client) CreateSkill(ctx context.Context, slug string, p SkillPush) (*Skill, error) {
	var out struct {
		Skill Skill `json:"skill"`
	}
	if err := c.upload(ctx, func() error {
		return c.jsonCall(ctx, http.MethodPost, "/api/v1/skills", p.body(slug), &out)
	}); err != nil {
		return nil, err
	}
	return &out.Skill, nil
}

// AddSkillVersion is POST /skills/{slug}/versions (created_from import).
func (c *Client) AddSkillVersion(ctx context.Context, slug string, p SkillPush) error {
	return c.upload(ctx, func() error {
		return c.jsonCall(ctx, http.MethodPost, "/api/v1/skills/"+url.PathEscape(slug)+"/versions", p.body(""), nil)
	})
}

// upload runs fn holding one of the MaxParallelUploads upload slots.
func (c *Client) upload(ctx context.Context, fn func() error) error {
	select {
	case c.uploads <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-c.uploads }()
	return fn()
}

// Instruction is an instruction fragment.
type Instruction struct {
	ID             string   `json:"id"`
	Slug           string   `json:"slug"`
	Title          string   `json:"title"`
	Targets        []string `json:"targets"` // nil = all targets
	Position       int      `json:"position"`
	CurrentVersion int      `json:"current_version"`
}

// InstructionDetail is GET /instructions/{slug}.
type InstructionDetail struct {
	Instruction Instruction `json:"instruction"`
	Current     struct {
		BodySHA256 string `json:"body_sha256"`
	} `json:"current"`
	Body string `json:"body"` // the current version's body
}

// CreatedInstruction is POST /instructions' answer: the fragment and the hash of the body the server stored.
type CreatedInstruction struct {
	Instruction
	BodySHA256 string
}

// NewInstruction is POST /instructions.
type NewInstruction struct {
	Slug     string   `json:"slug"`
	Title    string   `json:"title"`
	Targets  []string `json:"targets,omitempty"`
	Position int      `json:"position"`
	Body     string   `json:"body"`
	Message  string   `json:"message,omitempty"`
}

// ListInstructions is GET /instructions.
func (c *Client) ListInstructions(ctx context.Context) ([]Instruction, error) {
	var out struct {
		Instructions []Instruction `json:"instructions"`
	}
	err := c.jsonCall(ctx, http.MethodGet, "/api/v1/instructions", nil, &out)
	return out.Instructions, err
}

// GetInstruction is GET /instructions/{slug}.
func (c *Client) GetInstruction(ctx context.Context, slug string) (*InstructionDetail, error) {
	var out InstructionDetail
	if err := c.jsonCall(ctx, http.MethodGet, "/api/v1/instructions/"+url.PathEscape(slug), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateInstruction is POST /instructions.
func (c *Client) CreateInstruction(ctx context.Context, in NewInstruction) (*CreatedInstruction, error) {
	var out struct {
		Instruction Instruction `json:"instruction"`
		Version     struct {
			BodySHA256 string `json:"body_sha256"`
		} `json:"version"`
	}
	if err := c.jsonCall(ctx, http.MethodPost, "/api/v1/instructions", in, &out); err != nil {
		return nil, err
	}
	return &CreatedInstruction{Instruction: out.Instruction, BodySHA256: out.Version.BodySHA256}, nil
}

// Profile is a profile.
type Profile struct {
	ID       string   `json:"id"`
	Slug     string   `json:"slug"`
	Name     string   `json:"name"`
	Targets  []string `json:"targets"`
	Revision int64    `json:"revision"`
}

// ProfileItem is one item of a profile.
type ProfileItem struct {
	Kind     string         `json:"kind"` // skill | instruction_fragment
	RefID    string         `json:"ref_id"`
	Mode     string         `json:"mode"` // include | exclude
	Pin      map[string]any `json:"pin,omitempty"`
	Settings map[string]any `json:"settings,omitempty"`
}

// GetProfile is GET /profiles/{slug}; a missing profile is a *Problem with status 404.
func (c *Client) GetProfile(ctx context.Context, slug string) (*Profile, error) {
	var out struct {
		Profile Profile `json:"profile"`
	}
	if err := c.jsonCall(ctx, http.MethodGet, "/api/v1/profiles/"+url.PathEscape(slug), nil, &out); err != nil {
		return nil, err
	}
	return &out.Profile, nil
}

// CreateProfile is POST /profiles (a root profile with every target).
func (c *Client) CreateProfile(ctx context.Context, slug, name string) (*Profile, error) {
	var out struct {
		Profile Profile `json:"profile"`
	}
	if err := c.jsonCall(ctx, http.MethodPost, "/api/v1/profiles", map[string]string{"slug": slug, "name": name}, &out); err != nil {
		return nil, err
	}
	return &out.Profile, nil
}

// ProfileItems is GET /profiles/{slug}/items.
func (c *Client) ProfileItems(ctx context.Context, slug string) (int64, []ProfileItem, error) {
	var out struct {
		Revision int64         `json:"revision"`
		Items    []ProfileItem `json:"items"`
	}
	err := c.jsonCall(ctx, http.MethodGet, "/api/v1/profiles/"+url.PathEscape(slug)+"/items", nil, &out)
	return out.Revision, out.Items, err
}

// SetProfileItems is PUT /profiles/{slug}/items with optimistic concurrency.
func (c *Client) SetProfileItems(ctx context.Context, slug string, base int64, items []ProfileItem) (int64, error) {
	var out struct {
		Revision int64 `json:"revision"`
	}
	err := c.jsonCall(ctx, http.MethodPut, "/api/v1/profiles/"+url.PathEscape(slug)+"/items",
		map[string]any{"base_revision": base, "items": items}, &out)
	return out.Revision, err
}

// MoveMachine is PATCH /machines/{id} {profile}: with a grant's token, only the machine that asked and only to the
// grant's profile.
func (c *Client) MoveMachine(ctx context.Context, machineID, profile string) error {
	return c.jsonCall(ctx, http.MethodPatch, "/api/v1/machines/"+url.PathEscape(machineID), map[string]string{"profile": profile}, nil)
}

// jsonCall sends body (nil for none) and decodes a 2xx answer into out (nil to discard it).
func (c *Client) jsonCall(ctx context.Context, method, p string, body, out any) error {
	resp, err := c.do(ctx, method, p, body, nil)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode/100 != 2 {
		return decodeError(resp)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	if err := decodeJSON(resp, out); err != nil {
		return fmt.Errorf("%s %s: %w", method, p, err)
	}
	return nil
}

// IsStatus reports whether err is a problem answer with this HTTP status.
func IsStatus(err error, status int) bool {
	var p *Problem
	return errors.As(err, &p) && p.Status == status
}

// IsCode reports whether err is a problem answer with this code.
func IsCode(err error, code string) bool {
	var p *Problem
	return errors.As(err, &p) && p.Code == code
}
