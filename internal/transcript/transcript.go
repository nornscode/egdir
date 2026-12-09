// Package transcript reads the JSONL Claude Code writes for a session and
// turns it into proto.Entry lines: a user prompt, assistant text, a tool
// call on one line, a tool result. A subagent's lines are kept and marked
// with the call that started it, so a reader can fold them under that call.
// The supervisor tails these files and
// serves the entries; the shape of the file is described in
// docs/threads.md under "The conversation".
package transcript

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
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
	entries, next, spawns := parse(data[:n], offset)
	entries = withSubagents(path, entries, spawns)
	if next == st.Size() {
		MarkAsk(entries)
	}
	return entries, next, nil
}

// subagentMax is how many of one subagent's entries are kept: the last
// ones, where its outcome is. The fold is a glance, and a long subagent
// must not push the main conversation out of the supervisor's memory.
const subagentMax = 50

// spawn is a subagent call's result in the main file: the call it answers,
// the subagent's id, and the index of the result entry.
type spawn struct {
	call, agent string
	at          int
}

// withSubagents puts each finished subagent's own transcript after the
// result of the call that started it. Claude Code writes a subagent to
// <session>/subagents/agent-<id>.jsonl beside the session's file (older
// versions wrote agent-<id>.jsonl in the project folder, or the lines
// inline); a subagent whose lines are already in the chunk is not read
// again.
func withSubagents(path string, entries []proto.Entry, spawns []spawn) []proto.Entry {
	if len(spawns) == 0 {
		return entries
	}
	inline := map[string]bool{}
	for _, e := range entries {
		if e.Side != "" {
			inline[e.Side] = true
		}
	}
	extra := map[int][]proto.Entry{}
	for _, sp := range spawns {
		if inline[sp.agent] || strings.ContainsAny(sp.agent, `/\`) || strings.Contains(sp.agent, "..") {
			continue
		}
		name := "agent-" + sp.agent + ".jsonl"
		for _, p := range []string{filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents", name), filepath.Join(filepath.Dir(path), name)} {
			data, err := os.ReadFile(p)
			if err != nil {
				continue
			}
			sub, _, _ := parse(data, 0)
			if len(sub) > subagentMax {
				sub = sub[len(sub)-subagentMax:]
			}
			for i := range sub {
				if sub[i].Side == "" || sub[i].Side == "-" {
					sub[i].Side = sp.agent
				}
				sub[i].Parent = sp.call
			}
			extra[sp.at] = sub
			break
		}
	}
	if len(extra) == 0 {
		return entries
	}
	out := make([]proto.Entry, 0, len(entries))
	for i, e := range entries {
		out = append(out, e)
		out = append(out, extra[i]...)
	}
	return out
}

// Parse maps the complete lines in data, which begins at offset in its
// file, to entries. next is the file offset after the last newline; bytes
// after it are a partial line and are not consumed.
func Parse(data []byte, offset int64) (entries []proto.Entry, next int64) {
	entries, next, _ = parse(data, offset)
	return entries, next
}

// parse is Parse, also returning the subagent calls whose results it saw.
// A subagent's line inline in the file gets the call that started it as
// its Parent: the call whose result names its agent id, else the latest
// subagent call in the chunk still waiting for its result.
func parse(data []byte, offset int64) (entries []proto.Entry, next int64, spawns []spawn) {
	end := bytes.LastIndexByte(data, '\n')
	if end < 0 {
		return nil, offset, nil
	}
	next = offset + int64(end) + 1
	for _, raw := range bytes.Split(data[:end], []byte{'\n'}) {
		raw = bytes.TrimSpace(raw)
		if len(raw) == 0 {
			continue
		}
		es, sp := lineEntries(raw)
		if sp.agent != "" {
			sp.at = len(entries) + len(es) - 1
			spawns = append(spawns, sp)
		}
		entries = append(entries, es...)
	}
	byAgent := map[string]string{}
	for _, sp := range spawns {
		byAgent[sp.agent] = sp.call
	}
	var open []string // subagent calls with no result yet, in order
	for i := range entries {
		e := &entries[i]
		switch {
		case e.Side != "":
			if call, ok := byAgent[e.Side]; ok {
				e.Parent = call
			} else if len(open) > 0 {
				e.Parent = open[len(open)-1]
			}
		case e.Role == RoleTool && e.Subagent != "":
			open = append(open, e.Call)
		case e.Role == RoleResult && e.Call != "":
			for j, c := range open {
				if c == e.Call {
					open = append(open[:j], open[j+1:]...)
					break
				}
			}
		}
	}
	return entries, next, spawns
}

// MarkAsk flips a final assistant text that ends in a question mark to an
// ask. It is a guess from the text; the hooks are the reliable signal, so
// the supervisor undoes it when the conversation moves on.
func MarkAsk(entries []proto.Entry) {
	if n := len(entries); n > 0 && entries[n-1].Side == "" && entries[n-1].Role == RoleAssistant && strings.HasSuffix(strings.TrimSpace(entries[n-1].Text), "?") {
		entries[n-1].Role = RoleAsk
	}
}

// Summarize gives a row what it shows of a conversation: the last thing the
// assistant said, and the open question when the last entry is an ask.
func Summarize(entries []proto.Entry) (lastAssistant, openAsk string) {
	for i := len(entries) - 1; i >= 0; i-- {
		if e := entries[i]; e.Side == "" && (e.Role == RoleAssistant || e.Role == RoleAsk) {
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
// skipped. A sidechain is a subagent's traffic, named by its agentId; a
// tool result's toolUseResult names the subagent the call ran.
type line struct {
	Type          string          `json:"type"`
	UUID          string          `json:"uuid"`
	Timestamp     string          `json:"timestamp"`
	IsSidechain   bool            `json:"isSidechain"`
	AgentID       string          `json:"agentId"`
	Message       json.RawMessage `json:"message"`
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	// A turn that died on an API error ends in a synthetic assistant entry
	// with these two; the hook's StopFailure says the same.
	IsAPIError bool   `json:"isApiErrorMessage"`
	Error      string `json:"error"`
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
	ID        string          `json:"id"` // tool_use: the call's id
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"` // tool_result: a string, or a list of text blocks
}

// subagentTools start a subagent: Agent, and Task before it was renamed.
var subagentTools = map[string]bool{"Agent": true, "Task": true}

// apiError is why a turn failed, as the hook says it for StopFailure: the
// vendor's error value and its message, on one line of at most 200 runes.
func apiError(kind, text string) string {
	var parts []string
	for _, p := range []string{kind, text} {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			if r := []rune(p); len(r) > 200 {
				p = string(r[:199]) + "…"
			}
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "API error"
	}
	return strings.Join(parts, ": ")
}

// lineEntries maps one complete line to its entries, and when the line is
// the result of a subagent call, that call and the subagent's id. A line
// that is not a message or cannot be parsed yields none.
func lineEntries(raw []byte) ([]proto.Entry, spawn) {
	var l line
	if json.Unmarshal(raw, &l) != nil || (l.Type != "user" && l.Type != "assistant") || len(l.Message) == 0 {
		return nil, spawn{}
	}
	var m message
	if json.Unmarshal(l.Message, &m) != nil {
		return nil, spawn{}
	}
	side := ""
	if l.IsSidechain {
		side = l.AgentID
		if side == "" {
			side = "-"
		}
	}
	var sp spawn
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
		e.Side = side
		if l.IsAPIError && e.Role == RoleAssistant {
			e.APIError = apiError(l.Error, e.Text)
		}
		out = append(out, e)
	}
	var text string
	if json.Unmarshal(m.Content, &text) == nil {
		if text = strings.TrimSpace(text); text != "" {
			add(proto.Entry{Role: role, Text: text})
		}
		return out, sp
	}
	var blocks []block
	if json.Unmarshal(m.Content, &blocks) != nil {
		return nil, spawn{}
	}
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if t := strings.TrimSpace(b.Text); t != "" {
				add(proto.Entry{Role: role, Text: t})
			}
		case "tool_use":
			e := proto.Entry{Role: RoleTool, Tool: b.Name, Arg: shortenInput(b.Name, b.Input), Call: b.ID, OpensPR: opensPR(b.Name, b.Input)}
			if subagentTools[b.Name] {
				e.Subagent = subagentType(b.Input)
			}
			add(e)
		case "tool_result":
			full := resultText(b.Content)
			add(proto.Entry{Role: RoleResult, Text: firstLines(full, 2, resultMax), Call: b.ToolUseID, PRLinks: prLinkRE.FindAllString(full, -1)})
			if side == "" && b.ToolUseID != "" {
				var r struct {
					AgentID string `json:"agentId"`
				}
				if json.Unmarshal(l.ToolUseResult, &r) == nil && r.AgentID != "" {
					sp = spawn{call: b.ToolUseID, agent: r.AgentID}
				}
			}
		}
		// thinking, and block types we do not know, are dropped.
	}
	return out, sp
}

// prLinkRE is a GitHub pull request URL.
var prLinkRE = regexp.MustCompile(`https://github\.com/[\w.-]+/[\w.-]+/pull/\d+`)

// opensPR says whether a tool call opens a pull request: gh pr create in a
// shell command, or a GitHub tool that creates one.
func opensPR(tool string, input json.RawMessage) bool {
	if strings.Contains(strings.ToLower(tool), "create_pull_request") {
		return true
	}
	if tool != "Bash" {
		return false
	}
	var in struct {
		Command string `json:"command"`
	}
	return json.Unmarshal(input, &in) == nil && strings.Contains(in.Command, "gh pr create")
}

// Opened is the pull request URLs the entries show being opened: those a
// result names whose call opens a pull request, in order, each once.
func Opened(entries []proto.Entry) []string {
	opens := map[string]bool{}
	for _, e := range entries {
		if e.Role == RoleTool && e.OpensPR && e.Call != "" {
			opens[e.Call] = true
		}
	}
	var out []string
	seen := map[string]bool{}
	for _, e := range entries {
		if e.Role != RoleResult || !opens[e.Call] {
			continue
		}
		for _, u := range e.PRLinks {
			if !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

// subagentType is the name a subagent call gives the subagent it starts.
func subagentType(input json.RawMessage) string {
	var in struct {
		Type string `json:"subagent_type"`
	}
	if json.Unmarshal(input, &in) == nil && strings.TrimSpace(in.Type) != "" {
		return strings.TrimSpace(in.Type)
	}
	return "agent"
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
