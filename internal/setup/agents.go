package setup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"unicode/utf8"
)

const (
	// claudeRule is the permission rule in permissions.ask. The trailing
	// " *" also matches a bare "git push".
	claudeRule = "Bash(git push *)"
	// claudeRuleColon is the older, equivalent spelling of the same rule.
	claudeRuleColon = "Bash(git push:*)"

	claudeSettingsPath = ".claude/settings.json"
	codexRulesPath     = ".codex/rules/regreen.rules"
	codexMarker        = "# regreen codex rules v1"
)

// codexRules makes Codex ask before a direct git push (decision "prompt",
// not "forbidden": the developer may approve a push). The match and
// not_match lists are examples Codex checks when it loads the file.
const codexRules = codexMarker + `
# Written by "regreen init". Codex asks the developer before running git push;
# fixes should go through regreen's submit_fix tool instead. This is a local
# hint, not a security boundary: the required CI check is the guarantee.
prefix_rule(
    pattern = ["git", "push"],
    decision = "prompt",
    justification = "regreen: direct pushes need the developer's approval; fixes go through submit_fix",
    match = ["git push", "git push origin main"],
    not_match = ["git status", "git commit -m fix"],
)
`

// knownCodexRules lists every rules file init has written, current first;
// like the hook, only an exact copy is ever replaced.
var knownCodexRules = []string{codexRules}

// writeCodexRules creates the Codex rules file, replaces one it wrote before,
// and leaves any other file alone.
func writeCodexRules(root string) (Action, error) {
	act := Action{Path: codexRulesPath}
	if why, err := guarded(root, codexRulesPath); err != nil {
		return Action{}, err
	} else if why != "" {
		act.Status = "skipped"
		act.Note = why + "; add a rule that makes Codex ask before git push yourself"
		return act, nil
	}
	path := filepath.Join(root, filepath.FromSlash(codexRulesPath))
	status := "created"
	if _, err := os.Lstat(path); err == nil {
		old, ok, err := readSmall(path)
		if err != nil {
			return Action{}, err
		}
		if !ok || !slices.Contains(knownCodexRules, string(old)) {
			act.Status = "skipped"
			act.Note = "the file already exists and is not a version regreen wrote; add a prefix_rule that makes Codex ask before git push yourself"
			return act, nil
		}
		if string(old) == codexRules {
			act.Status = "unchanged"
			act.Note = codexNote
			return act, nil
		}
		status = "updated"
	}
	act.Note = codexNote
	return writeAction(act, path, []byte(codexRules), 0o644, status)
}

const codexNote = "Codex loads project rules only when the project's .codex/ layer is trusted, and its matching has documented gaps (git -C dir push does not match); restart Codex after this change"

// member is one key and raw value of a JSON object.
type member struct {
	key string
	val json.RawMessage
}

// parseObject reads a JSON object, keeping the order of its keys. It rejects
// anything that is not exactly one object, and duplicate keys (their meaning
// differs between parsers, so init will not guess).
func parseObject(data []byte) ([]member, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return nil, errors.New("not a JSON object")
	}
	var out []member
	seen := map[string]bool{}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := kt.(string)
		if seen[key] {
			return nil, fmt.Errorf("duplicate key %q", key)
		}
		seen[key] = true
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		out = append(out, member{key, raw})
	}
	if _, err := dec.Token(); err != nil { // the closing brace
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the JSON object")
	}
	return out, nil
}

// encodeObject writes members as compact JSON in order.
func encodeObject(ms []member) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range ms {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(jsonString(m.key))
		b.WriteByte(':')
		b.Write(m.val)
	}
	b.WriteByte('}')
	return b.Bytes()
}

// jsonString encodes s as a JSON string without HTML escaping, so keys and
// rules are written the way a person would.
func jsonString(s string) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string cannot fail
	return bytes.TrimRight(b.Bytes(), "\n")
}

func find(ms []member, key string) int {
	for i, m := range ms {
		if m.key == key {
			return i
		}
	}
	return -1
}

func rawSlices(items []json.RawMessage) [][]byte {
	out := make([][]byte, len(items))
	for i, it := range items {
		out[i] = it
	}
	return out
}

// listHas reports whether a JSON array holds the string s or alt.
func listHas(items []json.RawMessage, s, alt string) bool {
	for _, it := range items {
		var v string
		if json.Unmarshal(it, &v) == nil && (v == s || v == alt) {
			return true
		}
	}
	return false
}

// parseArray decodes raw as a JSON array (null is not accepted).
func parseArray(raw json.RawMessage) ([]json.RawMessage, bool) {
	if t := bytes.TrimSpace(raw); len(t) == 0 || t[0] != '[' {
		return nil, false
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil {
		return nil, false
	}
	return items, true
}

// mergeClaude adds the ask rule to the settings in data. It returns the new
// file contents, or nil with a note when nothing is to be written: either the
// rule is already covered (changed false) or the file cannot be edited safely
// (skip true).
//
// Comments and formatting of the original cannot be kept (JSON has no
// comments, and the file is re-indented). The order of keys is kept at the
// top level and inside permissions; every other value is carried over
// unparsed and is only re-indented.
func mergeClaude(data []byte) (out []byte, note string, skip bool) {
	if !utf8.Valid(data) {
		return nil, fmt.Sprintf("not valid UTF-8; add %q to permissions.ask yourself", claudeRule), true
	}
	top, err := parseObject(data)
	if err != nil {
		return nil, fmt.Sprintf("not valid JSON settings (%v); add %q to permissions.ask yourself", err, claudeRule), true
	}
	pi := find(top, "permissions")
	perms := []member{}
	if pi >= 0 {
		if perms, err = parseObject(top[pi].val); err != nil {
			return nil, fmt.Sprintf("permissions is not an object; add %q to permissions.ask yourself", claudeRule), true
		}
	}
	var asks []json.RawMessage
	ai := find(perms, "ask")
	if ai >= 0 {
		var ok bool
		if asks, ok = parseArray(perms[ai].val); !ok {
			return nil, fmt.Sprintf("permissions.ask is not a list; add %q to it yourself", claudeRule), true
		}
	}
	for _, key := range []string{"deny", "allow"} {
		if i := find(perms, key); i >= 0 {
			if _, ok := parseArray(perms[i].val); !ok {
				return nil, fmt.Sprintf("permissions.%s is not a list; add %q to permissions.ask yourself", key, claudeRule), true
			}
		}
	}
	if di := find(perms, "deny"); di >= 0 {
		if deny, _ := parseArray(perms[di].val); listHas(deny, claudeRule, claudeRuleColon) {
			return nil, "permissions.deny already has a git push rule, which is stricter; nothing added", false
		}
	}
	if listHas(asks, claudeRule, claudeRuleColon) {
		return nil, "", false
	}
	// Built from the raw items, never re-marshalled, so the bytes of the
	// existing rules stay as they were.
	asks = append(asks, jsonString(claudeRule))
	askVal := bytes.Join([][]byte{[]byte("["), bytes.Join(rawSlices(asks), []byte(",")), []byte("]")}, nil)
	if ai >= 0 {
		perms[ai].val = askVal
	} else {
		perms = append(perms, member{"ask", askVal})
	}
	if pi >= 0 {
		top[pi].val = encodeObject(perms)
	} else {
		top = append(top, member{"permissions", encodeObject(perms)})
	}
	var b bytes.Buffer
	if err := json.Indent(&b, encodeObject(top), "", "  "); err != nil {
		return nil, fmt.Sprintf("cannot rewrite the file (%v); add %q to permissions.ask yourself", err, claudeRule), true
	}
	b.WriteByte('\n')
	return b.Bytes(), "", false
}

// writeClaudeSettings creates .claude/settings.json or merges the ask rule
// into it. It never writes .claude/settings.local.json.
func writeClaudeSettings(root string) (Action, error) {
	act := Action{Path: claudeSettingsPath}
	if why, err := guarded(root, claudeSettingsPath); err != nil {
		return Action{}, err
	} else if why != "" {
		act.Status = "skipped"
		act.Note = fmt.Sprintf("%s; add %q to permissions.ask in the Claude Code settings yourself", why, claudeRule)
		return act, nil
	}
	path := filepath.Join(root, filepath.FromSlash(claudeSettingsPath))
	data, exists, err := readExisting(path)
	if err != nil {
		return Action{}, err
	}
	if !exists {
		out, _, _ := mergeClaude([]byte("{}"))
		return writeAction(act, path, out, 0o644, "created")
	}
	if data == nil {
		act.Status = "skipped"
		act.Note = fmt.Sprintf("the file is too large to edit; add %q to permissions.ask yourself", claudeRule)
		return act, nil
	}
	out, note, skip := mergeClaude(data)
	switch {
	case skip:
		act.Status, act.Note = "skipped", note
		return act, nil
	case out == nil:
		act.Status, act.Note = "unchanged", note
		return act, nil
	}
	mode := os.FileMode(0o644)
	if fi, err := os.Stat(path); err == nil {
		mode = fi.Mode().Perm()
	}
	return writeAction(act, path, out, mode, "updated")
}

// readExisting reads path. exists is false when there is no file; data is nil
// when the file is too large.
func readExisting(path string) (data []byte, exists bool, err error) {
	if _, err := os.Lstat(path); os.IsNotExist(err) {
		return nil, false, nil
	}
	data, ok, err := readSmall(path)
	if err != nil {
		return nil, true, err
	}
	if !ok {
		return nil, true, nil
	}
	return data, true, nil
}
