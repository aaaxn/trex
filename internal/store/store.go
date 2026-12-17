package store

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// WorkerStatus represents the lifecycle state of a trex worker.
type WorkerStatus string

const (
	StatusStarting WorkerStatus = "starting"
	StatusRunning  WorkerStatus = "running"
	StatusIdle     WorkerStatus = "idle"
	StatusBlocked  WorkerStatus = "blocked"
	StatusDone     WorkerStatus = "done"
	StatusError    WorkerStatus = "error"
	StatusStopped  WorkerStatus = "stopped"
)

// IsSettled returns true when the worker is no longer actively running a turn.
func (s WorkerStatus) IsSettled() bool {
	switch s {
	case StatusIdle, StatusDone, StatusError, StatusStopped, StatusBlocked:
		return true
	default:
		return false
	}
}

// WorkerResult holds the compact, token-efficient summary of the worker's latest turn.
type WorkerResult struct {
	Turn           int       `json:"turn"`
	Summary        string    `json:"summary"`
	DiffStat       string    `json:"diff_stat,omitempty"`
	FilesChanged   []string  `json:"files_changed,omitempty"`
	ExitCode       *int      `json:"exit_code,omitempty"`
	TranscriptPath string    `json:"transcript_path,omitempty"`
	OutputFile     string    `json:"output_file,omitempty"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// Worker describes one spawned cross-harness agent running inside a Rex block.
type Worker struct {
	ID              string        `json:"id"`
	Label           string        `json:"label"`
	Harness         string        `json:"harness"`
	Model           string        `json:"model,omitempty"`
	Effort          string        `json:"effort,omitempty"`
	Mode            string        `json:"mode"` // "interactive" | "oneshot"
	Layout          string        `json:"layout"`
	Yolo            bool          `json:"yolo"`
	Server          string        `json:"server,omitempty"`
	SessionID       string        `json:"session_id"`
	SessionLabel    string        `json:"session_label,omitempty"`
	WindowID        string        `json:"window_id,omitempty"`
	BlockID         string        `json:"block_id"`
	ParentBlockID   string        `json:"parent_block_id,omitempty"`
	ParentSessionID string        `json:"parent_session_id,omitempty"`
	NativeSessionID string        `json:"native_session_id,omitempty"`
	Cwd             string        `json:"cwd"`
	RepoRoot        string        `json:"repo_root,omitempty"`
	WorktreePath    string        `json:"worktree_path,omitempty"`
	Branch          string        `json:"branch,omitempty"`
	WorktreeBaseSHA string        `json:"worktree_base_sha,omitempty"`
	JSONSchemaFile  string        `json:"json_schema_file,omitempty"`
	Depth           int           `json:"depth,omitempty"`
	Status          WorkerStatus  `json:"status"`
	StatusMessage   string        `json:"status_message,omitempty"`
	TurnCount       int           `json:"turn_count"`
	LastSentAt      *time.Time    `json:"last_sent_at,omitempty"`
	Result          *WorkerResult `json:"result,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	UpdatedAt       time.Time     `json:"updated_at"`
}

// Store manages atomic JSON persistence of workers under StateDir.
type Store struct {
	Root string
}

// New creates a Store rooted at dir and ensures subdirectories exist.
func New(dir string) (*Store, error) {
	for _, sub := range []string{"workers", "outputs", "briefs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return nil, fmt.Errorf("create state dir %s: %w", sub, err)
		}
	}
	return &Store{Root: dir}, nil
}

// NewID generates a short, readable, unique worker ID like "codex-a1b2c3".
func NewID(harness string) string {
	var b [3]byte
	_, _ = rand.Read(b[:])
	prefix := strings.ToLower(strings.TrimSpace(harness))
	if prefix == "" {
		prefix = "worker"
	}
	return fmt.Sprintf("%s-%s", prefix, hex.EncodeToString(b[:]))
}

func (s *Store) workerPath(id string) string {
	return filepath.Join(s.Root, "workers", sanitizeID(id)+".json")
}

// OutputPath returns a dedicated file path for a worker's clean output artifact.
func (s *Store) OutputPath(id string) string {
	return filepath.Join(s.Root, "outputs", sanitizeID(id)+".txt")
}

// BriefPath returns a file path for storing a worker's brief/prompt.
func (s *Store) BriefPath(id string) string {
	return filepath.Join(s.Root, "briefs", sanitizeID(id)+".md")
}

func sanitizeID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.ReplaceAll(id, "/", "_")
	id = strings.ReplaceAll(id, "..", "_")
	return id
}

// Save atomically writes a Worker record to disk.
func (s *Store) Save(w *Worker) error {
	if w.ID == "" {
		return errors.New("worker id is required")
	}
	now := time.Now().UTC()
	if w.CreatedAt.IsZero() {
		w.CreatedAt = now
	}
	w.UpdatedAt = now

	data, err := json.MarshalIndent(w, "", "  ")
	if err != nil {
		return err
	}
	path := s.workerPath(w.ID)
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Get loads a Worker by exact ID or unique prefix/label match.
func (s *Store) Get(idOrLabel string) (*Worker, error) {
	exact := s.workerPath(idOrLabel)
	if data, err := os.ReadFile(exact); err == nil {
		var w Worker
		if err := json.Unmarshal(data, &w); err != nil {
			return nil, err
		}
		return &w, nil
	}

	all, err := s.List()
	if err != nil {
		return nil, err
	}
	q := strings.ToLower(strings.TrimSpace(idOrLabel))
	var matches []*Worker
	for _, w := range all {
		if strings.ToLower(w.ID) == q || strings.ToLower(w.Label) == q || strings.HasPrefix(strings.ToLower(w.ID), q) || w.BlockID == idOrLabel {
			matches = append(matches, w)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		return nil, fmt.Errorf("ambiguous worker %q (%d matches)", idOrLabel, len(matches))
	}
	return nil, fmt.Errorf("worker not found: %s", idOrLabel)
}

// Update loads, mutates, and atomically saves a worker record.
func (s *Store) Update(id string, fn func(*Worker)) (*Worker, error) {
	w, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	fn(w)
	if err := s.Save(w); err != nil {
		return nil, err
	}
	return w, nil
}

// Delete removes a worker's state file.
func (s *Store) Delete(id string) error {
	err := os.Remove(s.workerPath(id))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// List returns all workers sorted newest first.
func (s *Store) List() ([]*Worker, error) {
	entries, err := os.ReadDir(filepath.Join(s.Root, "workers"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var out []*Worker
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(s.Root, "workers", e.Name()))
		if err != nil {
			continue
		}
		var w Worker
		if err := json.Unmarshal(data, &w); err != nil {
			continue
		}
		out = append(out, &w)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].CreatedAt.After(out[j].CreatedAt)
	})
	return out, nil
}
