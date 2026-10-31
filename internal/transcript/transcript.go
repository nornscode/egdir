// Package transcript reads the JSONL Claude Code writes for a session and
// turns it into proto.Entry lines: a user prompt, assistant text, a tool
// call on one line, a tool result. The supervisor tails these files and
// serves the entries; the shape of the file is described in
// docs/threads.md under "The conversation".
package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nornscode/egdir/internal/proto"
)

// Roles an Entry can carry.
const (
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
	RoleResult    = "result"
	RoleAsk       = "ask"
)

const (
	argMax    = 120 // a tool argument fits on one line of a row
	resultMax = 160 // a tool result shows its first line or two
)

// Encode is the directory name Claude Code gives a project: its cwd with
// every "/" replaced by "-".
func Encode(cwd string) string {
	// Every character that is not a letter or digit becomes a dash: /Users/x/.emacs.d
	// is kept as -Users-x--emacs-d, as the directory names under ~/.claude/projects show.
	var b strings.Builder
	for _, r := range cwd {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// Path is where Claude Code writes the transcript of sessionID for a
// session started in cwd, under home.
func Path(home, cwd, sessionID string) string {
	return filepath.Join(home, ".claude", "projects", Encode(cwd), sessionID+".jsonl")
}

// Locate returns that path and whether the file exists.
func Locate(home, cwd, sessionID string) (string, bool) {
	if home == "" || cwd == "" || sessionID == "" {
		return "", false
	}
	p := Path(home, cwd, sessionID)
	st, err := os.Stat(p)
	return p, err == nil && st.Mode().IsRegular()
}

// Tail reads the complete lines of the file from offset and returns their
// entries and the offset of the first byte not yet read. A partial last
// line, one Claude is still writing, is left for the next call. When the
// lines read reach the end of the file, a final assistant question is
// marked as an ask.
func Tail(path string, offset int64) ([]proto.Entry, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, offset, err
	}
	if offset >= st.Size() {
		return nil, offset, nil
	}
	data := make([]byte, st.Size()-offset)
	n, err := f.ReadAt(data, offset)
	if err != nil && n == 0 {
		return nil, offset, err
	}
	entries, next := Parse(data[:n], offset)
	if next == st.Size() {
		MarkAsk(entries)
	}
	return entries, next, nil
}

// Parse maps the complete lines in data, which begins at offset in its
// file, to entries. next is the file offset after the last newline; bytes
// after it are a partial line and are not consumed.
func Parse(data []byte, offset int64) (entries []proto.Entry, next int64) {
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil, offset
	}
	next = offset + int64(end) + 1
	for _, raw := range bytes.Split(data[:end], []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		entries = append(entries, lineEntries(raw)...)
	}
	return entries, next
}

// MarkAsk flips a final assistant text that ends in a question mark to an
// ask. It is a guess from the text; the hooks are the reliable signal, so
// the supervisor undoes it when the conversation moves on.
func MarkAsk(entries []proto.Entry) {
	if n := len(entries); n > 0 && entries[n-1].Role == RoleAssistant && strings.HasSuffix(strings.TrimSpace(entries[n-1].Text), "?") {
		entries[n-1].Role = RoleAsk
	}
}

// Summarize gives a row what it shows of a conversation: the last thing the
// assistant said, and the open question when the last entry is an ask.
func Summarize(entries []proto.Entry) (lastAssistant, openAsk string) {
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Role == RoleAssistant || e.Role == RoleAsk {
			lastAssistant = e.Text
			break
		}
	}
	if n := len(entries); n > 0 && entries[n-1].Role == RoleAsk {
		openAsk = entries[n-1].Text
	}
	return lastAssistant, openAsk
}

// line is the part of a transcript line that matters here. Other types
// (attachment, mode, last-prompt, summary, ...) have no message and are
// skipped; so are sidechains, a subagent's traffic.
type line struct {
	Type        string          `json:"type"`
	UUID        string          `json:"uuid"`
	Timestamp   string          `json:"timestamp"`
	IsSidechain bool            `json:"isSidechain"`
	Message     json.RawMessage `json:"message"`
}

type message struct {
	Role    string          `json:"role"`
	Content json.RawMessage `json:"content"` // a string, or a list of blocks
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"` // tool_result: a string, or a list of text blocks
}

// lineEntries maps one complete line to its entries. A line that is not a
// message, cannot be parsed, or is a sidechain yields none.
func lineEntries(raw []byte) []proto.Entry {
	var l line
	if json.Unmarshal(raw, &l) != nil || (l.Type != "user" && l.Type != "assistant") || l.IsSidechain || len(l.Message) == 0 {
		return nil
	}
	var m message
	if json.Unmarshal(l.Message, &m) != nil {
		return nil
	}
	role := RoleUser
	if l.Type == "assistant" {
		role = RoleAssistant
	}
	at, _ := time.Parse(time.RFC3339Nano, l.Timestamp)
	var out []proto.Entry
	add := func(e proto.Entry) {
		// Several blocks share a line and a uuid; later ones get a suffix so
		// ids stay unique for dedupe.
		e.ID = l.UUID
		if len(out) > 0 {
			e.ID = l.UUID + "#" + strconv.Itoa(len(out))
		}
		e.At = at
		out = append(out, e)
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		if text = strings.TrimSpace(text); text != "" {
			add(proto.Entry{Role: role, Text: text})
		}
		return out
	}
	var blocks []block
	if json.Unmarshal(m.Content, &blocks) != nil {
		return nil
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				add(proto.Entry{Role: role, Text: t})
			}
		case "tool_use":
			add(proto.Entry{Role: RoleTool, Tool: b.Name, Arg: shortenInput(b.Name, b.Input)})
		case "tool_result":
			add(proto.Entry{Role: RoleResult, Text: firstLines(resultText(b.Content), 2, resultMax)})
		}
		// thinking, and block types we do not know, are dropped.
	}
	return out
}

// shortenInput picks the one value of a tool call worth a line: the command
// for Bash, the file for Read, Edit, and Write, the pattern for Grep and
// Glob, else a description or prompt, else the first string value.
func shortenInput(tool string, input json.RawMessage) string {
	var m map[string]any
	if json.Unmarshal(input, &m) != nil || len(m) == 0 {
		return ""
	}
	var keys []string
	switch tool {
	case "Bash":
		keys = []string{"command"}
	case "Read", "Edit", "Write", "MultiEdit", "NotebookEdit":
		keys = []string{"file_path", "notebook_path"}
	case "Grep", "Glob":
		keys = []string{"pattern"}
	}
	keys = append(keys, "description", "prompt")
	for _, k := range keys {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return oneLine(s, argMax)
		}
	}
	names := make([]string, 0, len(m))
	for k := range m {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			return oneLine(s, argMax)
		}
	}
	return ""
}

// resultText flattens a tool_result's content, a string or a list of text blocks.
func resultText(content json.RawMessage) string {
	var s string
	if json.Unmarshal(content, &s) == nil {
		return s
	}
	var blocks []block
	if json.Unmarshal(content, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// oneLine collapses whitespace and runs of lines into one line of at most
// max characters.
func oneLine(s string, max int) string {
	return truncate(strings.Join(strings.Fields(s), " "), max)
}

// firstLines keeps the first n non-empty lines of s, joined by a space and
// cut to max characters.
func firstLines(s string, n, max int) string {
	var kept []string
	for _, l := range strings.Split(s, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			kept = append(kept, l)
			if len(kept) == n {
				break
			}
		}
	}
	return truncate(strings.Join(kept, " "), max)
}

func truncate(s string, max int) string {
	if utf8.RuneCountInString(s) <= max {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:max-1])) + "…"
}
