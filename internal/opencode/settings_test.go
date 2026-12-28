package opencode

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

const helper = "/home/example/.local/bin/agent-ssh"

var example = integration{guidePath: "/home/example/.config/opencode/ssh-latch.md", helper: helper, alias: "test-host"}

func TestRoundTrip(t *testing.T) {
	before := []byte(`{
		"model":"example",
		"permissions":[{"action":"shell","resource":"*","effect":"ask"},
			{"action":"shell","resource":"git push *","effect":"deny"}],
		"instructions":["~/rules.md"],"other":{"number":1234567890123456789}
	}`)
	after, err := example.edit(before, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if change, err := example.edit(after, example.text, nil, false); err != nil || change != nil {
		t.Fatalf("second setup: %s %v", change, err)
	}
	for _, data := range [][]byte{
		bytes.Replace(after, []byte("test-host *"), []byte("other *"), 1),
		bytes.Replace(after, []byte("ssh-latch.md"), []byte("other.md"), 1),
		bytes.Replace(after, []byte(`"effect": "deny"`), []byte(`"effect": "ask"`), -1),
	} {
		if _, err := example.edit(data, example.text, nil, true); err == nil {
			t.Fatal("removed modified integration")
		}
	}
	for _, remove := range []bool{true, false} {
		if _, err := example.edit(after, []byte("edited"), nil, remove); err == nil {
			t.Fatal("accepted modified instructions")
		}
	}
	after = bytes.Replace(after, []byte(`"example"`), []byte(`"new"`), 1)
	restored, err := example.edit(after, example.text, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(restored, &got) != nil || json.Unmarshal(bytes.Replace(before, []byte(`"example"`), []byte(`"new"`), 1), &want) != nil ||
		!reflect.DeepEqual(got, want) || !bytes.Contains(restored, []byte("1234567890123456789")) {
		t.Fatalf("lost personal settings: %s", restored)
	}
	if change, err := example.edit(restored, nil, nil, true); err != nil || change != nil {
		t.Fatalf("second removal: %s %v", change, err)
	}
}

func TestEmptyLists(t *testing.T) {
	shared := []byte(`{"permissions":[
		{"action":"shell","resource":"ssh *","effect":"ask"},
		{"action":"shell","resource":"scp *","effect":"ask"},
		{"action":"shell","resource":"sftp *","effect":"ask"},
		{"action":"shell","resource":"rsync *","effect":"ask"}
	]}`)
	for _, before := range []string{`{}`, `{"instructions":[]}`, `{"permissions":[]}`, `{"instructions":[],"permissions":[]}`} {
		setup, teardown := example, example
		after, err := setup.edit([]byte(before), nil, shared, false)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(setup.text, []byte("<!--")) != (before != `{}`) {
			t.Fatalf("unexpected restoration data for %s: %s", before, setup.text)
		}
		if next, err := example.edit(after, setup.text, shared, false); err != nil || next != nil {
			t.Fatalf("repeated setup for %s: %s %v", before, next, err)
		}
		restored, err := teardown.edit(after, setup.text, nil, true)
		var compact bytes.Buffer
		if err != nil || json.Compact(&compact, restored) != nil || compact.String() != before {
			t.Errorf("%s restored as %s: %v", before, restored, err)
		}
		if stripped, _, found := bytes.Cut(setup.text, []byte("<!--")); found {
			if _, err := teardown.edit(after, stripped, nil, true); err == nil {
				t.Error("accepted guide without preservation record")
			}
		}
	}
}

func TestBusyGuidance(t *testing.T) {
	before := []byte(`{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`)
	c := example
	after, err := c.edit(before, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	line := []byte("If all four slots are busy, wait for a command to finish before retrying.\n")
	if bytes.Count(c.text, line) != 1 {
		t.Fatalf("missing or repeated busy guidance: %s", c.text)
	}
	old := bytes.Replace(c.text, line, nil, 1)
	changed := bytes.Replace(c.text, line, []byte("Retry immediately.\n"), 1)
	for _, remove := range []bool{false, true} {
		if _, err := c.edit(after, changed, nil, remove); err == nil {
			t.Fatal("accepted modified busy guidance")
		}
	}
	if next, err := c.edit(after, old, nil, false); err != nil || next != nil {
		t.Fatalf("repeated setup replaced the installed guide: %s %v", next, err)
	}
	restored, err := c.edit(after, old, nil, true)
	var compact bytes.Buffer
	if err != nil || !bytes.Equal(c.text, old) || json.Compact(&compact, restored) != nil || !bytes.Equal(compact.Bytes(), before) {
		t.Fatalf("teardown of guide without busy guidance: %s %v", restored, err)
	}
}

func TestExistingGuide(t *testing.T) {
	before := []byte(`{"instructions":[],"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`)
	c := example
	after, err := c.edit(before, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	old := []byte(`# SSH Latch

For approved work on test-host, use only /home/example/.local/bin/agent-ssh test-host 'COMMAND'.
Keep local commands separate from helper invocations.
If access is closed, stop and tell the operator. Never open, extend, close
or replace a latch. Never fall back to direct SSH or transfer tools.
Verify uncertain results before retrying. Keep all existing approval
requirements, including those for changes to remote systems.

<!-- Preserve empty arrays: permissions=false instructions=true -->
`)
	if next, err := c.edit(after, old, nil, false); err != nil || next != nil {
		t.Fatalf("existing setup: %s %v", next, err)
	}
	restored, err := c.edit(after, old, nil, true)
	var compact bytes.Buffer
	if err != nil || !bytes.Equal(c.text, old) || json.Compact(&compact, restored) != nil || !bytes.Equal(compact.Bytes(), before) {
		t.Fatalf("existing teardown: %s %v", restored, err)
	}
	changed := bytes.Replace(old, []byte("Never"), []byte("Always"), 1)
	if _, err := c.edit(after, changed, nil, true); err == nil {
		t.Fatal("accepted modified old guide")
	}
}

func TestConflicts(t *testing.T) {
	for _, data := range []string{
		`{`, `[]`, `null`, `{"a":1,"a":2}`, `{"permissions":null}`, `{"instructions":{}}`,
		`{"permissions":[{"action":"shell","resource":"*","effect":"deny"}]}`,
		`{"permissions":[{"action":"shell","resource":"*/agent-ssh *","effect":"ask"}]}`,
		`{"permissions":[{"action":"shell","resource":"ssh-latch *","effect":"allow"}]}`,
		`{"permissions":[{"action":"shell","resource":"ssh *","effect":"allow"}]}`,
		`{"permissions":[{"action":"shell","resource":"/usr/bin/ssh *","effect":"allow"}]}`,
	} {
		baseline := []byte(`{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`)
		if _, err := example.edit(baseline, nil, []byte(data), false); err == nil {
			t.Errorf("accepted unsafe shared profile: %s", data)
		}
	}
	if _, err := example.edit(nil, nil, nil, false); err == nil {
		t.Fatal("accepted unprotected SSH commands")
	}
}

func TestSharedJSONC(t *testing.T) {
	data := []byte(`{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`)
	shared := []byte(`{ // Shared settings
		"$schema":"https://opencode.ai/config.json",
		"instructions":["docs/*.md",], /* policy */
		"permissions":[{"action":"shell","resource":"echo \",} //\" *","effect":"allow"},],
	}`)
	if _, err := example.edit(data, nil, shared, false); err != nil {
		t.Fatal(err)
	}
	if _, err := example.edit(data, nil, bytes.Replace(shared, []byte("echo "), []byte("agent-ssh "), 1), false); err == nil {
		t.Fatal("ignored conflicting shared rule")
	}
}

func TestPartialRemoval(t *testing.T) {
	data := []byte(`{"permissions":[{"action":"shell","resource":"*","effect":"ask"}]}`)
	after, err := example.edit(data, nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	p, err := load(after)
	if err != nil {
		t.Fatal(err)
	}
	p.doc.set("permissions", append(p.permissions, p.permissions[1:]...), false)
	duplicate, _ := json.Marshal(p.doc)
	if _, err := example.edit(duplicate, example.text, nil, true); err == nil {
		t.Fatal("accepted duplicate permission block")
	}
	delete(p.doc, "instructions")
	p.doc.set("permissions", p.permissions, false)
	residual, _ := json.Marshal(p.doc)
	if _, err := example.edit(residual, nil, nil, true); err == nil {
		t.Fatal("ignored remaining permissions")
	}
	for _, remove := range []bool{false, true} {
		if _, err := example.edit(data, example.text, nil, remove); err == nil {
			t.Fatal("ignored unreferenced instructions")
		}
	}
}

func TestConfigFiles(t *testing.T) {
	t.Chdir(t.TempDir())
	if err := write(settings, []byte("{}"), true); err != nil {
		t.Fatal(err)
	}
	if err := write(settings, nil, true); err == nil {
		t.Fatal("overwrote existing file")
	}
	if err := os.Symlink(settings, "opencode.jsonc"); err != nil {
		t.Fatal(err)
	}
	if _, err := read("opencode.jsonc"); err == nil {
		t.Fatal("accepted shared link to private settings")
	}
	if err := os.Symlink(settings, guide); err != nil {
		t.Fatal(err)
	}
	if _, err := read(guide); err == nil {
		t.Fatal("accepted linked guide")
	}
	if err := os.Link(settings, "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := read(settings); err == nil {
		t.Fatal("accepted linked settings")
	}
}
