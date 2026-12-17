package catalog

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const cacheTTL = 15 * time.Minute

// Entry describes one model advertised by an installed harness.
type Entry struct {
	Harness   string   `json:"harness"`
	Slug      string   `json:"slug"`
	Name      string   `json:"name,omitempty"`
	ShortName string   `json:"short_name,omitempty"`
	Section   string   `json:"section,omitempty"` // e.g. "main" | "overflow"
	Efforts   []string `json:"efforts,omitempty"`
	Order     int      `json:"order"`
}

// Resolution is the resolved harness + model + effort for a spawn request.
type Resolution struct {
	Harness      string   `json:"harness"`
	Model        string   `json:"model"`
	Effort       string   `json:"effort,omitempty"`
	Alternatives []string `json:"alternatives,omitempty"` // other harnesses offering a matching model
}

type diskCache struct {
	UpdatedAt time.Time `json:"updated_at"`
	Entries   []Entry   `json:"entries"`
}

// Discover loads live model catalogs for all supported harnesses (claude, codex, agy, opencode),
// using a short-lived cache in cacheDir unless forceRefresh is true.
func Discover(ctx context.Context, cacheDir string, forceRefresh bool) []Entry {
	cachePath := filepath.Join(cacheDir, "models-cache.json")
	if !forceRefresh && cacheDir != "" {
		if data, err := os.ReadFile(cachePath); err == nil {
			var c diskCache
			if json.Unmarshal(data, &c) == nil && time.Since(c.UpdatedAt) < cacheTTL && len(c.Entries) > 0 {
				return c.Entries
			}
		}
	}

	var entries []Entry
	entries = append(entries, discoverClaude()...)
	entries = append(entries, discoverCodex()...)
	entries = append(entries, discoverAgy(ctx)...)
	entries = append(entries, discoverOpenCode(ctx)...)

	if cacheDir != "" && len(entries) > 0 {
		_ = os.MkdirAll(cacheDir, 0o755)
		if b, err := json.MarshalIndent(diskCache{UpdatedAt: time.Now().UTC(), Entries: entries}, "", "  "); err == nil {
			_ = os.WriteFile(cachePath, b, 0o644)
		}
	}
	return entries
}

// Resolve matches a user/agent model query (e.g. "deepseek flash", "opus", "codex")
// against discovered catalogs. When explicitHarness is empty, models always default to
// their native/original harness. When explicitEffort is empty, effort defaults to defaultEffort ("high").
func Resolve(entries []Entry, explicitHarness, modelQuery, explicitEffort, defaultEffort string, harnessPriority []string) (Resolution, error) {
	if defaultEffort == "" {
		defaultEffort = "high"
	}
	effort := strings.ToLower(strings.TrimSpace(explicitEffort))
	query := strings.TrimSpace(modelQuery)
	hFilter := strings.ToLower(strings.TrimSpace(explicitHarness))

	// If no model was requested, just use the explicit harness + default effort.
	if query == "" {
		if hFilter == "" {
			return Resolution{}, fmt.Errorf("--model or --harness is required")
		}
		if effort == "" && supportsEffortFlag(hFilter) {
			effort = defaultEffort
		}
		return Resolution{Harness: hFilter, Effort: effort}, nil
	}

	// If the caller asked for the shell harness, pass through untouched.
	if hFilter == "shell" {
		return Resolution{Harness: "shell", Model: query}, nil
	}

	// Extract trailing effort word from the model query if --effort wasn't set explicitly
	// (e.g. "opus xhigh" or "codex medium").
	baseQuery, inferredEffort := splitTrailingEffort(query)
	if effort == "" && inferredEffort != "" {
		effort = inferredEffort
	}

	// Try matching full query first (important for agy slugs that embed "-high"/"-medium"),
	// and also matching baseQuery with desired effort.
	desiredEffort := effort
	if desiredEffort == "" {
		desiredEffort = defaultEffort
	}

	candidates := rankCandidates(entries, hFilter, query, baseQuery, desiredEffort, inferredEffort != "" || explicitEffort != "", harnessPriority)
	if len(candidates) == 0 {
		// If explicit harness was provided and catalog has no match (or harness catalog wasn't cached),
		// pass the model slug straight through so custom/brand-new slugs still work.
		if hFilter != "" {
			eff := desiredEffort
			if !supportsEffortFlag(hFilter) || slugEmbedsEffort(query) {
				eff = ""
			}
			return Resolution{Harness: hFilter, Model: query, Effort: eff}, nil
		}
		return Resolution{}, fmt.Errorf("no installed harness matched model %q (run `trex models --refresh` to inspect available models)", query)
	}

	best := candidates[0]
	var alts []string
	seenH := map[string]bool{best.entry.Harness: true}
	for _, c := range candidates[1:] {
		if !seenH[c.entry.Harness] && c.matchedAll {
			seenH[c.entry.Harness] = true
			alts = append(alts, fmt.Sprintf("%s:%s", c.entry.Harness, c.entry.Slug))
		}
	}

	resolvedEffort := desiredEffort
	if !supportsEffortFlag(best.entry.Harness) || slugEmbedsEffort(best.entry.Slug) {
		resolvedEffort = ""
	}
	return Resolution{
		Harness:      best.entry.Harness,
		Model:        best.entry.Slug,
		Effort:       resolvedEffort,
		Alternatives: alts,
	}, nil
}

type scoredEntry struct {
	entry      Entry
	score      int
	matchedAll bool
}

func rankCandidates(entries []Entry, hFilter, rawQuery, baseQuery, desiredEffort string, effortExplicit bool, harnessPriority []string) []scoredEntry {
	rawNorm := normalizeQuery(rawQuery)
	baseNorm := normalizeQuery(baseQuery)
	rawTokens := tokenize(rawNorm)
	baseTokens := tokenize(baseNorm)
	if len(baseTokens) == 0 {
		baseTokens = rawTokens
	}
	wantsFast := containsToken(rawTokens, "fast")

	priorityRank := map[string]int{}
	for i, h := range harnessPriority {
		priorityRank[strings.ToLower(h)] = i
	}

	var scored []scoredEntry
	for _, e := range entries {
		if hFilter != "" && e.Harness != hFilter {
			continue
		}
		slugLow := strings.ToLower(e.Slug)
		lastSeg := slugLow
		if idx := strings.LastIndex(slugLow, "/"); idx >= 0 {
			lastSeg = slugLow[idx+1:]
		}
		haystack := strings.ToLower(e.Slug + " " + e.Name + " " + e.ShortName)
		hayNorm := normalizeQuery(haystack)
		hayTokens := tokenize(hayNorm)

		score := 0
		matchedAll := false

		// Exact slug or last-segment match.
		if slugLow == strings.ToLower(rawQuery) || lastSeg == strings.ToLower(rawQuery) {
			score += 1200
			matchedAll = true
		} else if e.ShortName != "" && strings.ToLower(e.ShortName) == strings.ToLower(baseQuery) {
			score += 900
			matchedAll = true
		}

		// Token coverage against baseTokens (model family/name without trailing effort).
		matchedCount := 0
		for _, tok := range baseTokens {
			if tokenMatches(tok, hayTokens, hayNorm) {
				matchedCount++
			}
		}
		if matchedCount == 0 && !matchedAll {
			continue
		}
		if matchedCount == len(baseTokens) {
			matchedAll = true
			score += 500 + matchedCount*40
		} else {
			// Partial match is only kept if at least half the tokens matched.
			if matchedCount*2 < len(baseTokens) {
				continue
			}
			score += matchedCount * 25
		}

		// When --harness is NOT specified, strongly prefer the model's native/original harness.
		if hFilter == "" {
			if native := NativeHarness(e.Slug, e.Name); native == e.Harness {
				score += 700
			}
			if r, ok := priorityRank[e.Harness]; ok {
				score += (20 - r)
			}
		}

		// Prefer primary/main models over overflow/legacy variants.
		if e.Section == "main" {
			score += 60
		}

		// Avoid -fast suffix unless user explicitly asked for "fast".
		if strings.HasSuffix(lastSeg, "-fast") && !wantsFast {
			score -= 35
		}

		// For harnesses that embed effort in the slug (e.g. agy's *-high / *-medium / *-low),
		// boost the variant matching desiredEffort (default "high").
		if slugEmbedsEffort(lastSeg) {
			if strings.HasSuffix(lastSeg, "-"+desiredEffort) {
				score += 120
			} else if effortExplicit {
				score -= 40
			}
		}

		// Slight preference for earlier catalog order (newest models appear first).
		if e.Order < 50 {
			score += (50 - e.Order) / 5
		}

		scored = append(scored, scoredEntry{entry: e, score: score, matchedAll: matchedAll})
	}

	// Keep only full-token matches if any exist.
	hasFull := false
	for _, s := range scored {
		if s.matchedAll {
			hasFull = true
			break
		}
	}
	if hasFull {
		filtered := scored[:0]
		for _, s := range scored {
			if s.matchedAll {
				filtered = append(filtered, s)
			}
		}
		scored = filtered
	}

	sort.SliceStable(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].entry.Order < scored[j].entry.Order
	})
	return scored
}

// NativeHarness returns the original/first-party harness for a model family.
func NativeHarness(slug, name string) string {
	s := strings.ToLower(slug + " " + name)
	switch {
	case strings.Contains(s, "claude") || strings.Contains(s, "opus") ||
		strings.Contains(s, "sonnet") || strings.Contains(s, "haiku") ||
		strings.Contains(s, "fable"):
		return "claude"
	case strings.Contains(s, "gemini") || strings.Contains(s, "orchestrator"):
		return "agy"
	case strings.Contains(s, "gpt") || strings.Contains(s, "codex") ||
		strings.Contains(s, "o3-") || strings.Contains(s, "o4-"):
		return "codex"
	default:
		return "opencode"
	}
}

func supportsEffortFlag(h string) bool {
	return h == "codex" || h == "claude" || h == "agy"
}

func slugEmbedsEffort(slug string) bool {
	s := strings.ToLower(strings.TrimSpace(slug))
	for _, lvl := range []string{"-none", "-low", "-medium", "-high", "-xhigh", "-max"} {
		if strings.HasSuffix(s, lvl) {
			return true
		}
	}
	return false
}

func splitTrailingEffort(q string) (string, string) {
	parts := strings.Fields(strings.TrimSpace(q))
	if len(parts) < 2 {
		return q, ""
	}
	last := strings.ToLower(parts[len(parts)-1])
	switch last {
	case "none", "low", "medium", "high", "xhigh", "max":
		return strings.Join(parts[:len(parts)-1], " "), last
	default:
		return q, ""
	}
}

func normalizeQuery(s string) string {
	s = strings.ToLower(s)
	r := strings.NewReplacer("/", " ", "_", " ", "-", " ", "(", " ", ")", " ", ":", " ")
	return r.Replace(s)
}

func tokenize(s string) []string {
	return strings.Fields(s)
}

func containsToken(tokens []string, want string) bool {
	for _, t := range tokens {
		if t == want {
			return true
		}
	}
	return false
}

func tokenMatches(tok string, hayTokens []string, hayNorm string) bool {
	for _, ht := range hayTokens {
		if ht == tok || strings.HasPrefix(ht, tok) {
			return true
		}
	}
	return len(tok) >= 3 && strings.Contains(hayNorm, tok)
}

// --- Live Harness Catalog Readers ---

// discoverClaude reads the newest *-cc.json cache from ~/.claude/cache/model-catalog/.
func discoverClaude() []Entry {
	dir := os.Getenv("CLAUDE_CONFIG_DIR")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".claude")
	}
	catDir := filepath.Join(dir, "cache", "model-catalog")
	files, err := filepath.Glob(filepath.Join(catDir, "*-cc.json"))
	if err != nil || len(files) == 0 {
		return nil
	}
	// Pick newest modified *-cc.json (ignoring *.badges.json).
	var newest string
	var newestTime time.Time
	for _, f := range files {
		if strings.HasSuffix(f, ".badges.json") {
			continue
		}
		if st, err := os.Stat(f); err == nil && st.ModTime().After(newestTime) {
			newest = f
			newestTime = st.ModTime()
		}
	}
	if newest == "" {
		return nil
	}
	data, err := os.ReadFile(newest)
	if err != nil {
		return nil
	}
	var doc struct {
		Catalog struct {
			Config struct {
				Models []struct {
					ID        string `json:"id"`
					Name      string `json:"name"`
					ShortName string `json:"short_name"`
					Section   string `json:"section"`
					Disabled  bool   `json:"disabled"`
					Runtime   struct {
						EffortLevels []string `json:"effort_levels"`
					} `json:"runtime"`
				} `json:"models"`
			} `json:"config"`
		} `json:"catalog"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out []Entry
	for i, m := range doc.Catalog.Config.Models {
		if m.Disabled || m.ID == "" {
			continue
		}
		out = append(out, Entry{
			Harness:   "claude",
			Slug:      m.ID,
			Name:      m.Name,
			ShortName: m.ShortName,
			Section:   m.Section,
			Efforts:   m.Runtime.EffortLevels,
			Order:     i,
		})
	}
	return out
}

// discoverCodex reads ~/.codex/models_cache.json passively.
func discoverCodex() []Entry {
	dir := os.Getenv("CODEX_HOME")
	if dir == "" {
		home, _ := os.UserHomeDir()
		dir = filepath.Join(home, ".codex")
	}
	data, err := os.ReadFile(filepath.Join(dir, "models_cache.json"))
	if err != nil {
		return nil
	}
	var doc struct {
		Models []struct {
			Slug        string `json:"slug"`
			DisplayName string `json:"display_name"`
			Visibility  string `json:"visibility"`
			Levels      []struct {
				Effort string `json:"effort"`
			} `json:"supported_reasoning_levels"`
		} `json:"models"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var out []Entry
	for i, m := range doc.Models {
		if m.Slug == "" || m.Visibility == "hidden" {
			continue
		}
		var efforts []string
		for _, lv := range m.Levels {
			if lv.Effort != "" {
				efforts = append(efforts, lv.Effort)
			}
		}
		out = append(out, Entry{
			Harness: "codex",
			Slug:    m.Slug,
			Name:    m.DisplayName,
			Section: "main",
			Efforts: efforts,
			Order:   i,
		})
	}
	return out
}

// discoverAgy invokes `agy models` and parses tab-separated `slug\tDisplay Name` lines.
func discoverAgy(ctx context.Context) []Entry {
	bin := resolveBin("agy")
	if bin == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	outBytes, err := runCmd(cctx, bin, "models")
	if err != nil {
		return nil
	}
	var out []Entry
	idx := 0
	for _, line := range strings.Split(string(outBytes), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "Fetching") || strings.HasPrefix(line, "Error") {
			continue
		}
		parts := strings.SplitN(line, "\t", 2)
		slug := strings.TrimSpace(parts[0])
		if slug == "" || strings.Contains(slug, " ") {
			continue
		}
		name := slug
		if len(parts) == 2 {
			name = strings.TrimSpace(parts[1])
		}
		out = append(out, Entry{
			Harness: "agy",
			Slug:    slug,
			Name:    name,
			Section: "main",
			Order:   idx,
		})
		idx++
	}
	return out
}

// discoverOpenCode invokes `opencode models` and parses one model slug per line.
func discoverOpenCode(ctx context.Context) []Entry {
	bin := resolveBin("opencode")
	if bin == "" {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	outBytes, err := runCmd(cctx, bin, "models")
	if err != nil {
		return nil
	}
	var out []Entry
	idx := 0
	for _, line := range strings.Split(string(outBytes), "\n") {
		slug := strings.TrimSpace(line)
		if slug == "" || strings.Contains(slug, " ") || !strings.Contains(slug, "/") {
			continue
		}
		out = append(out, Entry{
			Harness: "opencode",
			Slug:    slug,
			Section: "main",
			Order:   idx,
		})
		idx++
	}
	return out
}

func runCmd(ctx context.Context, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	if err := cmd.Run(); err != nil {
		return nil, err
	}
	return stdout.Bytes(), nil
}

func resolveBin(name string) string {
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	home, _ := os.UserHomeDir()
	for _, c := range []string{
		filepath.Join(home, ".local", "bin", name),
		filepath.Join(home, ".npm-global", "bin", name),
		filepath.Join(home, ".bun", "bin", name),
		"/opt/homebrew/bin/" + name,
		"/home/linuxbrew/.linuxbrew/bin/" + name,
		"/usr/local/bin/" + name,
	} {
		if st, err := os.Stat(c); err == nil && !st.IsDir() && st.Mode()&0o111 != 0 {
			return c
		}
	}
	return ""
}
