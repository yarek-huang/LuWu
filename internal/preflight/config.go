package preflight

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"
)

// BotConfig is the content of one bot version: role, tool preference, allowed
// scope, cost source, budget and the materials it selects. It is stored as the
// version's JSON, so a version is immutable by construction: a new selection is
// a new version with a new number and a new digest.
type BotConfig struct {
	Role         string              `json:"role"`
	Scope        []string            `json:"scope"`
	Tool         ToolConfig          `json:"tool"`
	AllowedTools []string            `json:"allowed_tools"`
	CostSource   CostSource          `json:"cost_source"`
	Budget       BudgetConfig        `json:"budget"`
	Conventions  string              `json:"conventions,omitempty"`
	Materials    []BotMaterialConfig `json:"materials"`
}

// ToolConfig is the coding program a bot version asks for. A preflight never
// substitutes another one; a different tool is a different bot version.
type ToolConfig struct {
	Name string `json:"name"`
	Mode string `json:"mode"`
}

// BotMaterialConfig is one selected material with its order and whether it is
// required. A required material that cannot be rendered blocks the preflight.
type BotMaterialConfig struct {
	MaterialID string `json:"material_id"`
	Required   bool   `json:"required"`
	Ordinal    int    `json:"ordinal"`
}

// DefaultToolMode is the only launch mode of the first release: an interactive
// terminal, not a print or RPC mode (§6.1).
const DefaultToolMode = "interactive-pty"

// ErrInvalidConfig means a bot version config cannot be used as it stands.
var ErrInvalidConfig = errors.New("preflight: invalid bot configuration")

// Normalize fills in the defaults that are not a choice: an unset tool mode
// becomes the interactive terminal mode, and an unset cost source is recorded
// as unknown rather than guessed.
func (c *BotConfig) Normalize() {
	if strings.TrimSpace(c.Tool.Mode) == "" {
		c.Tool.Mode = DefaultToolMode
	}
	c.Tool.Name = strings.TrimSpace(c.Tool.Name)
	c.Role = strings.TrimSpace(c.Role)
	if len(c.Materials) == 0 {
		c.Materials = []BotMaterialConfig{}
	}
	for i := range c.Materials {
		if c.Materials[i].Ordinal == 0 {
			c.Materials[i].Ordinal = i + 1
		}
	}
	if strings.TrimSpace(c.CostSource.Category) == "" {
		c.CostSource.Category = CostUnknown
		c.CostSource.Known = false
	}
	if c.CostSource.Category == CostUnknown {
		c.CostSource.Known = false
	}
	if c.Scope == nil {
		c.Scope = []string{}
	}
	if c.AllowedTools == nil {
		c.AllowedTools = []string{}
	}
}

// Validate checks a normalized config. It refuses a configuration that cannot
// describe a real assembly instead of repairing it silently.
func (c BotConfig) Validate() error {
	if c.Role == "" {
		return fmt.Errorf("%w: role is required", ErrInvalidConfig)
	}
	if utf8.RuneCountInString(c.Role) > 200 {
		return fmt.Errorf("%w: role is too long", ErrInvalidConfig)
	}
	if c.Tool.Name == "" {
		return fmt.Errorf("%w: tool name is required", ErrInvalidConfig)
	}
	if c.Tool.Mode != DefaultToolMode {
		return fmt.Errorf("%w: unsupported tool mode %q", ErrInvalidConfig, c.Tool.Mode)
	}
	if !slices.Contains(c.AllowedTools, c.Tool.Name) {
		return fmt.Errorf("%w: tool %q is not in the bot's allowed tools", ErrInvalidConfig, c.Tool.Name)
	}
	for _, s := range c.Scope {
		if strings.TrimSpace(s) == "" {
			return fmt.Errorf("%w: empty scope entry", ErrInvalidConfig)
		}
	}
	if c.Budget.InputLimitBytes <= 0 {
		return fmt.Errorf("%w: budget.input_limit_bytes must be positive", ErrInvalidConfig)
	}
	if c.Budget.ReservedOutputBytes < 0 || c.Budget.ReservedSystemBytes < 0 {
		return fmt.Errorf("%w: budget reservations cannot be negative", ErrInvalidConfig)
	}
	if c.Budget.InputLimitBytes <= c.Budget.ReservedOutputBytes+c.Budget.ReservedSystemBytes {
		return fmt.Errorf("%w: budget leaves no room for input", ErrInvalidConfig)
	}
	switch c.CostSource.Category {
	case CostSubscription, CostAPIKey, CostLocal, CostUnknown:
	default:
		return fmt.Errorf("%w: unknown cost source category %q", ErrInvalidConfig, c.CostSource.Category)
	}
	seenOrdinal := map[int]bool{}
	seenMaterial := map[string]bool{}
	for _, m := range c.Materials {
		if strings.TrimSpace(m.MaterialID) == "" {
			return fmt.Errorf("%w: material selection needs a material id", ErrInvalidConfig)
		}
		if m.Ordinal <= 0 {
			return fmt.Errorf("%w: material ordinal must be positive", ErrInvalidConfig)
		}
		if seenOrdinal[m.Ordinal] {
			return fmt.Errorf("%w: duplicated material ordinal %d", ErrInvalidConfig, m.Ordinal)
		}
		if seenMaterial[m.MaterialID] {
			return fmt.Errorf("%w: material %s selected twice", ErrInvalidConfig, m.MaterialID)
		}
		seenOrdinal[m.Ordinal] = true
		seenMaterial[m.MaterialID] = true
	}
	return nil
}

// Digest is the canonical digest of a version's content. It is stored with the
// version so a preflight can show exactly which content it was assembled from.
func (c BotConfig) Digest() (string, error) {
	raw, err := json.Marshal(c)
	if err != nil {
		return "", fmt.Errorf("preflight: encode bot config: %w", err)
	}
	canonical, err := canonicalJSON(raw)
	if err != nil {
		return "", fmt.Errorf("preflight: canonicalize bot config: %w", err)
	}
	return digestOf(string(canonical)), nil
}

// Selection turns the config into the material order the assembly uses.
func (c BotConfig) Selection() []BotMaterial {
	out := make([]BotMaterial, 0, len(c.Materials))
	for _, m := range c.Materials {
		out = append(out, BotMaterial{MaterialID: m.MaterialID, Required: m.Required, Ordinal: m.Ordinal})
	}
	slices.SortStableFunc(out, func(a, b BotMaterial) int { return a.Ordinal - b.Ordinal })
	return out
}
