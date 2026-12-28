package opencode

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"ssh-latch.local/internal/local"
)

const (
	settings = "opencode.json"
	guide    = "ssh-latch.md"
)

type permission struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

func (p permission) shell() bool {
	return p.Action == "shell" || strings.ContainsAny(p.Action, "*?{")
}

func permissions(helper, alias string) []permission {
	return []permission{
		{"shell", local.Program + " *", "deny"},
		{"shell", filepath.Join(filepath.Dir(helper), local.Program) + " *", "deny"},
		{"shell", local.Helper + " *", "deny"},
		{"shell", helper + " *", "deny"},
		{"shell", helper + " " + alias + " *", "allow"},
		{"shell", helper + " *git *push*", "deny"},
	}
}

const busyGuidance = "If all four slots are busy, wait for a command to finish before retrying.\n"

func instructions(helper, alias string, keepRules, keepFiles bool) []byte {
	text := fmt.Appendf(nil, "# SSH Latch\n\nFor approved work on `%s`, use only `%s %s 'COMMAND'`.\n", alias, helper, alias)
	text = append(text, "\nRun local commands separately. If the latch is closed, stop and tell the user.\n"...)
	text = append(text, busyGuidance...)
	text = append(text, `Never manage the latch. Never fall back to direct SSH or file transfers.
Check uncertain results before retrying. All existing approval rules apply.
`...)
	if keepRules || keepFiles {
		text = fmt.Appendf(text, "\n<!-- Preserve empty arrays: permissions=%t instructions=%t -->\n", keepRules, keepFiles)
	}
	return text
}

// Existing installations must still match byte for byte before removal.
func previousInstructions(helper, alias string, keepRules, keepFiles bool) []byte {
	return fmt.Appendf(nil, `# SSH Latch

For approved work on %s, use only %s %s 'COMMAND'.
Keep local commands separate from helper invocations.
If access is closed, stop and tell the operator. Never open, extend, close
or replace a latch. Never fall back to direct SSH or transfer tools.
Verify uncertain results before retrying. Keep all existing approval
requirements, including those for changes to remote systems.

<!-- Preserve empty arrays: permissions=%t instructions=%t -->
`, alias, helper, alias, keepRules, keepFiles)
}

type document map[string]json.RawMessage

type profile struct {
	doc          document
	permissions  []json.RawMessage
	instructions []json.RawMessage
}

// Match quoted strings first so comment markers and commas in rules stay literal.
func sharedJSON(data []byte) []byte {
	if data == nil || json.Valid(data) {
		return data
	}
	const quoted = `"(?:[^"\\]|\\.)*"`
	comments := regexp.MustCompile(quoted + `|//[^\r\n]*|(?s:/\*.*?\*/)`)
	data = comments.ReplaceAllFunc(data, func(token []byte) []byte {
		if token[0] == '/' {
			return []byte(" ")
		}
		return token
	})
	trailing := regexp.MustCompile(quoted + `|,\s*[\]}]`)
	return trailing.ReplaceAllFunc(data, func(token []byte) []byte {
		return bytes.TrimPrefix(token, []byte(","))
	})
}

func parse(data []byte) (document, error) {
	doc := document{}
	if data == nil {
		return doc, nil
	}
	invalid := errors.New("expected a JSON object with unique settings")
	if !utf8.Valid(data) || !json.Valid(data) {
		return nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if t, _ := d.Token(); t != json.Delim('{') {
		return nil, invalid
	}
	for d.More() {
		t, err := d.Token()
		var value json.RawMessage
		if err != nil || d.Decode(&value) != nil || doc[t.(string)] != nil {
			return nil, invalid
		}
		doc[t.(string)] = value
	}
	return doc, nil
}

func load(data []byte) (profile, error) {
	doc, err := parse(data)
	if err != nil {
		return profile{}, err
	}
	p := profile{doc: doc}
	for key, list := range map[string]*[]json.RawMessage{"permissions": &p.permissions, "instructions": &p.instructions} {
		if raw := doc[key]; raw != nil && (json.Unmarshal(raw, list) != nil || *list == nil) {
			return profile{}, fmt.Errorf("expected an array for %s", key)
		}
	}
	return p, nil
}

func (doc document) set(key string, list []json.RawMessage, keepEmpty bool) {
	if len(list) == 0 && !keepEmpty {
		delete(doc, key)
	} else {
		doc[key], _ = json.Marshal(list)
	}
}

// OpenCode applies the last matching rule. Never append an exception over
// a possible denial or rely on it overriding a later shared rule.
func checkRules(personal, shared []json.RawMessage) error {
	protected := map[string]bool{"ssh": false, "scp": false, "sftp": false, "rsync": false}
	for i, raw := range slices.Concat(personal, shared) {
		var rule permission
		if json.Unmarshal(raw, &rule) != nil || rule.Action == "" || rule.Resource == "" ||
			(rule.Effect != "ask" && rule.Effect != "deny" && rule.Effect != "allow") {
			return errors.New("unrecognized OpenCode permission")
		}
		if !rule.shell() {
			continue
		}
		name, _, _ := strings.Cut(rule.Resource, " ")
		if i < len(personal) && (rule.Action == "shell" || rule.Action == "*") && rule.Resource == "*" && rule.Effect == "ask" {
			for tool := range protected {
				protected[tool] = true
			}
			continue
		}
		base := filepath.Base(name)
		if strings.ContainsAny(name, "*?{") || base == local.Helper || base == local.Program {
			return errors.New("existing shell rule may overlap SSH Latch; review permissions manually")
		}
		if _, ok := protected[base]; ok {
			if rule.Effect == "allow" {
				return fmt.Errorf("check existing allow rule for %s", name)
			}
			if name == base && rule.Resource == name+" *" && (rule.Action == "shell" || rule.Action == "*") {
				protected[name] = true
			}
		}
	}
	for _, ok := range protected {
		if !ok {
			return errors.New("require approval or denial for ssh, scp, sftp and rsync before setup")
		}
	}
	return nil
}

type integration struct {
	guidePath, helper, alias string
	text                     []byte
}

func checkRemoved(items []json.RawMessage) error {
	for _, raw := range items {
		var rule permission
		if err := json.Unmarshal(raw, &rule); err != nil {
			return err
		}
		name, _, _ := strings.Cut(rule.Resource, " ")
		if base := filepath.Base(name); rule.shell() && (base == local.Program || base == local.Helper) {
			return errors.New("remaining SSH Latch permissions; inspect opencode.json manually")
		}
	}
	return nil
}

func (c integration) guideIndex(files, shared []json.RawMessage) (int, error) {
	index := -1
	for i, raw := range slices.Concat(files, shared) {
		var path string
		if json.Unmarshal(raw, &path) != nil || path == "" {
			return -1, errors.New("invalid instruction path")
		}
		if path == c.guidePath {
			if index != -1 || i >= len(files) {
				return -1, errors.New("duplicate SSH Latch instruction")
			}
			index = i
		}
	}
	return index, nil
}

func (c *integration) edit(data, currentGuide, sharedData []byte, remove bool) ([]byte, error) {
	shared, err := load(sharedJSON(sharedData))
	if err != nil {
		return nil, fmt.Errorf("cannot check opencode.jsonc automatically: %w", err)
	}
	p, err := load(data)
	if err != nil {
		return nil, fmt.Errorf("cannot edit opencode.json: %w", err)
	}
	items, files := p.permissions, p.instructions
	index, err := c.guideIndex(files, shared.instructions)
	if err != nil {
		return nil, err
	}
	// Only explicit empty arrays need a record to distinguish them from absent settings.
	keepRules := items != nil && len(items) == 0
	keepFiles := files != nil && len(files) == 0
	if currentGuide != nil {
		keepRules = bytes.Contains(currentGuide, []byte("permissions=true"))
		keepFiles = bytes.Contains(currentGuide, []byte("instructions=true"))
	}
	c.text = instructions(c.helper, c.alias, keepRules, keepFiles)
	if currentGuide != nil && !bytes.Equal(currentGuide, c.text) {
		withoutBusy := bytes.Replace(c.text, []byte(busyGuidance), nil, 1)
		if bytes.Equal(currentGuide, withoutBusy) || bytes.Equal(currentGuide, previousInstructions(c.helper, c.alias, keepRules, keepFiles)) {
			c.text = currentGuide
		}
	}
	rules := permissions(c.helper, c.alias)
	if currentGuide != nil || index != -1 {
		if index == -1 && bytes.Equal(currentGuide, c.text) {
			return nil, errors.New("unreferenced ssh-latch.md; check opencode.json for leftover rules and remove the orphaned guide manually")
		}
		if !bytes.Equal(currentGuide, c.text) || index == -1 {
			return nil, errors.New("different alias or modified OpenCode integration; inspect settings and " + guide)
		}
		start := slices.IndexFunc(items, func(raw json.RawMessage) bool {
			var p permission
			return json.Unmarshal(raw, &p) == nil && p == rules[0]
		})
		if start < 0 || start+len(rules) > len(items) {
			return nil, errors.New("missing SSH Latch permissions")
		}
		existing, _ := json.Marshal(items[start : start+len(rules)])
		expected, _ := json.Marshal(rules)
		if !bytes.Equal(existing, expected) {
			return nil, errors.New("SSH Latch permissions changed or moved; inspect settings before removal")
		}
		if !remove {
			return nil, checkRules(items[:start], slices.Concat(items[start+len(rules):], shared.permissions))
		}
		items = slices.Delete(items, start, start+len(rules))
		if err := checkRemoved(items); err != nil {
			return nil, err
		}
		files = slices.Delete(files, index, index+1)
	} else {
		if remove {
			return nil, checkRemoved(items)
		}
		if err := checkRules(items, shared.permissions); err != nil {
			return nil, err
		}
		for _, rule := range rules {
			entry, _ := json.Marshal(rule)
			items = append(items, entry)
		}
		path, _ := json.Marshal(c.guidePath)
		files = append(files, path)
	}
	p.doc.set("permissions", items, keepRules)
	p.doc.set("instructions", files, keepFiles)
	out, err := json.MarshalIndent(p.doc, "", "  ")
	return append(out, '\n'), err
}
