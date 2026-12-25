package content

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// MaxDescriptionRunes is the combined length limit for a skill's description and when_to_use that Claude Code
// enforces (docs/06-agent-targets.md#skills).
const MaxDescriptionRunes = 1536

// Warning codes reported when pushing a skill (not errors: the content is still stored byte-for-byte).
const (
	WarnMissingDescription = "missing_description"
	WarnDescriptionTooLong = "description_too_long"
	WarnFrontmatterInvalid = "frontmatter_invalid"
	WarnNameMismatch       = "name_mismatch"
)

// Warning is a non-fatal problem with a skill's SKILL.md.
type Warning struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Frontmatter is what quiver reads from SKILL.md's YAML frontmatter for listing and warnings.
type Frontmatter struct {
	Name        string
	Description string
	WhenToUse   string
	// Fields is the full parsed frontmatter object, stored in skill_versions.frontmatter.
	Fields map[string]any
}

// JSON returns the frontmatter as a JSON object ({} when there is none), for storing in the database.
func (f Frontmatter) JSON() []byte {
	if len(f.Fields) == 0 {
		return []byte("{}")
	}
	b, err := json.Marshal(f.Fields)
	if err != nil {
		return []byte("{}")
	}
	return b
}

// ParseFrontmatter reads YAML frontmatter delimited by "---" lines at the start of a SKILL.md. present is
// false when the file has no frontmatter. The input bytes are never modified. Frontmatter that can't be
// represented as a JSON object (NUL bytes, NaN or infinite numbers, non-string map keys) is rejected with an
// error rather than silently dropped.
func ParseFrontmatter(skillMD []byte) (fm Frontmatter, present bool, err error) {
	body, ok := splitFrontmatter(skillMD)
	if !ok {
		return Frontmatter{}, false, nil
	}
	if bytes.IndexByte(body, 0) >= 0 {
		return Frontmatter{}, true, fmt.Errorf("invalid YAML frontmatter: frontmatter contains a NUL byte")
	}
	var raw any
	if err := yaml.Unmarshal(body, &raw); err != nil {
		return Frontmatter{}, true, fmt.Errorf("invalid YAML frontmatter: %w", err)
	}
	fields := map[string]any{}
	if raw != nil {
		clean, err := normalizeFrontmatterValue(raw)
		if err != nil {
			return Frontmatter{}, true, fmt.Errorf("invalid YAML frontmatter: %w", err)
		}
		m, ok := clean.(map[string]any)
		if !ok {
			return Frontmatter{}, true, fmt.Errorf("invalid YAML frontmatter: frontmatter must be a map, not %T", raw)
		}
		fields = m
	}
	if _, err := json.Marshal(fields); err != nil {
		return Frontmatter{}, true, fmt.Errorf("invalid YAML frontmatter: can't encode as JSON: %w", err)
	}
	fm.Fields = fields
	fm.Name = stringField(fields, "name")
	fm.Description = stringField(fields, "description")
	fm.WhenToUse = stringField(fields, "when_to_use")
	return fm, true, nil
}

// normalizeFrontmatterValue walks a YAML-decoded value and rejects anything that can't be stored as JSON:
// NaN or infinite numbers, NUL bytes in strings or keys, and maps with non-string keys. It returns the value
// with every map converted to map[string]any.
func normalizeFrontmatterValue(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, int, int64, uint64, float32, time.Time:
		return x, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, fmt.Errorf("frontmatter contains a non-finite number")
		}
		return x, nil
	case string:
		if strings.IndexByte(x, 0) >= 0 {
			return nil, fmt.Errorf("frontmatter contains a NUL byte")
		}
		return x, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if strings.IndexByte(k, 0) >= 0 {
				return nil, fmt.Errorf("frontmatter contains a NUL byte")
			}
			clean, err := normalizeFrontmatterValue(val)
			if err != nil {
				return nil, err
			}
			out[k] = clean
		}
		return out, nil
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("frontmatter contains a non-string map key (%v)", k)
			}
			if strings.IndexByte(ks, 0) >= 0 {
				return nil, fmt.Errorf("frontmatter contains a NUL byte")
			}
			clean, err := normalizeFrontmatterValue(val)
			if err != nil {
				return nil, err
			}
			out[ks] = clean
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			clean, err := normalizeFrontmatterValue(val)
			if err != nil {
				return nil, err
			}
			out[i] = clean
		}
		return out, nil
	default:
		return nil, fmt.Errorf("frontmatter contains an unsupported value of type %T", x)
	}
}

func stringField(m map[string]any, key string) string {
	if s, ok := m[key].(string); ok {
		return s
	}
	return ""
}

// splitFrontmatter returns the YAML between the opening "---" line and the next "---" (or "...") line.
func splitFrontmatter(data []byte) ([]byte, bool) {
	// A leading UTF-8 BOM is ignored for parsing only.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	lines := bytes.Split(data, []byte("\n"))
	if len(lines) == 0 || strings.TrimSpace(strings.TrimRight(string(lines[0]), "\r")) != "---" {
		return nil, false
	}
	var body bytes.Buffer
	for _, raw := range lines[1:] {
		line := strings.TrimRight(string(raw), "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			return body.Bytes(), true
		}
		body.WriteString(line)
		body.WriteByte('\n')
	}
	// An opening "---" with no closing line is not frontmatter.
	return nil, false
}

// AnalyzeSkill parses SKILL.md's frontmatter and returns its warnings. It never changes the content.
func AnalyzeSkill(skillMD []byte, slug string) (Frontmatter, []Warning) {
	fm, present, err := ParseFrontmatter(skillMD)
	if err != nil {
		return Frontmatter{}, []Warning{{
			Code:    WarnFrontmatterInvalid,
			Message: "SKILL.md frontmatter can't be read as YAML: " + err.Error(),
		}}
	}
	var warnings []Warning
	if !present || fm.Description == "" {
		warnings = append(warnings, Warning{
			Code:    WarnMissingDescription,
			Message: "SKILL.md has no description; OpenCode won't advertise the skill.",
		})
	}
	if present {
		if n := utf8.RuneCountInString(fm.Description) + utf8.RuneCountInString(fm.WhenToUse); n > MaxDescriptionRunes {
			warnings = append(warnings, Warning{
				Code:    WarnDescriptionTooLong,
				Message: fmt.Sprintf("description and when_to_use are %d characters together; Claude Code cuts them off after %d.", n, MaxDescriptionRunes),
			})
		}
		if fm.Name != "" && fm.Name != slug {
			warnings = append(warnings, Warning{
				Code:    WarnNameMismatch,
				Message: fmt.Sprintf("frontmatter name %q doesn't match the skill ID %q; Claude Code uses name as the command name.", fm.Name, slug),
			})
		}
	}
	return fm, warnings
}

// SkillMD returns the SKILL.md file from a set of files, or false if it is missing.
func SkillMD(files []File) ([]byte, bool) {
	for _, f := range files {
		if p, err := NormalizePath(f.Path); err == nil && p == "SKILL.md" {
			return f.Data, true
		}
	}
	return nil, false
}
