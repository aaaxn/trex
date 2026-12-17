package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// ModelAlias maps an optional user-defined alias in config.json to a harness, model, and effort.
type ModelAlias struct {
	Harness string `json:"harness"`
	Model   string `json:"model"`
	Effort  string `json:"effort,omitempty"`
}

// Config stores user-level trex configuration.
type Config struct {
	DefaultLayout   string                `json:"default_layout,omitempty"`   // "window" | "split" | "detached"
	DefaultEffort   string                `json:"default_effort,omitempty"`   // defaults to "high"
	DefaultYolo     bool                  `json:"default_yolo"`               // bypass approvals/sandboxes
	HarnessPriority []string              `json:"harness_priority,omitempty"` // tie-break order when a non-native model matches >1 harness
	Aliases         map[string]ModelAlias `json:"aliases,omitempty"`          // optional user-defined shortcuts
}

// DefaultConfig returns clean, model-agnostic defaults (zero hardcoded model slugs).
func DefaultConfig() Config {
	return Config{
		DefaultLayout:   "window",
		DefaultEffort:   "high",
		DefaultYolo:     true,
		HarnessPriority: []string{"claude", "codex", "agy", "opencode"},
		Aliases:         map[string]ModelAlias{},
	}
}

// StateDir returns the persistent local directory for trex worker state and catalog cache.
func StateDir() string {
	if v := strings.TrimSpace(os.Getenv("TREX_STATE_DIR")); v != "" {
		return v
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "trex")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".local", "state", "trex")
}

// ConfigPath returns the path to trex's user config file.
func ConfigPath() string {
	if v := strings.TrimSpace(os.Getenv("TREX_CONFIG")); v != "" {
		return v
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "trex", "config.json")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "trex", "config.json")
}

// Load reads ConfigPath and merges it over DefaultConfig. Missing files are not an error.
func Load() Config {
	cfg := DefaultConfig()
	data, err := os.ReadFile(ConfigPath())
	if err != nil {
		return cfg
	}
	var userCfg Config
	if err := json.Unmarshal(data, &userCfg); err != nil {
		return cfg
	}
	if userCfg.DefaultLayout != "" {
		cfg.DefaultLayout = userCfg.DefaultLayout
	}
	if userCfg.DefaultEffort != "" {
		cfg.DefaultEffort = userCfg.DefaultEffort
	}
	if len(userCfg.HarnessPriority) > 0 {
		cfg.HarnessPriority = userCfg.HarnessPriority
	}
	for k, v := range userCfg.Aliases {
		cfg.Aliases[strings.ToLower(k)] = v
	}
	return cfg
}

// ResolveAlias looks up an optional user-defined alias (case-insensitive).
func (c Config) ResolveAlias(name string) (ModelAlias, bool) {
	if name == "" {
		return ModelAlias{}, false
	}
	if a, ok := c.Aliases[strings.ToLower(strings.TrimSpace(name))]; ok {
		return a, true
	}
	return ModelAlias{}, false
}
