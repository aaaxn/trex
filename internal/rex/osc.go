package rex

import (
	"encoding/base64"
	"fmt"
	"io"
	"strings"
)

// StatusState matches Rex's OSC 7501 Program Status Protocol states.
type StatusState string

const (
	StateIdle    StatusState = "idle"
	StateWorking StatusState = "working"
	StateDone    StatusState = "done"
	StateBlocked StatusState = "blocked"
	StateError   StatusState = "error"
	StateClear   StatusState = "clear"
)

// StatusReport represents a single OSC 7501 status sequence.
type StatusReport struct {
	State    StatusState
	ID       string
	Kind     string // permission | question | auth (only with blocked)
	Progress *int   // 0..100 (only with working | blocked)
	App      string
	Title    string
	Msg      string
}

// FormatOSC7501 encodes a StatusReport into a valid OSC 7501 escape sequence.
// Free-text values (title, msg) are sanitized (single line, no control chars)
// and base64-encoded per the OSC 7501 specification.
func FormatOSC7501(r StatusReport) string {
	parts := []string{"state=" + string(r.State)}
	if id := sanitizeToken(r.ID, 128); id != "" {
		parts = append(parts, "id="+id)
	}
	if r.State == StateBlocked && (r.Kind == "permission" || r.Kind == "question" || r.Kind == "auth") {
		parts = append(parts, "kind="+r.Kind)
	}
	if (r.State == StateWorking || r.State == StateBlocked) && r.Progress != nil {
		p := *r.Progress
		if p >= 0 && p <= 100 {
			parts = append(parts, fmt.Sprintf("progress=%d", p))
		}
	}
	if app := sanitizeToken(r.App, 32); app != "" {
		parts = append(parts, "app="+app)
	}
	if title := sanitizeSingleLine(r.Title, 180); title != "" {
		parts = append(parts, "title="+base64.StdEncoding.EncodeToString([]byte(title)))
	}
	if msg := sanitizeSingleLine(r.Msg, 512); msg != "" {
		parts = append(parts, "msg="+base64.StdEncoding.EncodeToString([]byte(msg)))
	}
	return "\x1b]7501;" + strings.Join(parts, ":") + "\x1b\\"
}

// EmitOSC7501 writes an OSC 7501 sequence directly to w (typically /dev/tty or stderr).
func EmitOSC7501(w io.Writer, r StatusReport) error {
	_, err := io.WriteString(w, FormatOSC7501(r))
	return err
}

func sanitizeToken(s string, maxLen int) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') ||
			r == '_' || r == '.' || r == '+' || r == '-' || r == '/' {
			b.WriteRune(r)
		}
		if b.Len() >= maxLen {
			break
		}
	}
	return b.String()
}

func sanitizeSingleLine(s string, maxBytes int) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	var b strings.Builder
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			continue
		}
		if b.Len()+len(string(r)) > maxBytes {
			break
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}
