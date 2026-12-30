package cli

import (
	"os"
	"strings"
	"testing"
)

// commentCard is a card with anna's comment and a reacted one by the agent,
// dated in the past.
func commentCard(t *testing.T) (path, id string) {
	t.Helper()
	path = testFile(t)
	id = addOne(t, path, "Card")
	must(t, path, "comment", id, "Can you check?", "--author", "anna")
	must(t, path, "comment", id, "Tests pass.", "--author", "agent", "--suggest", "GO")
	must(t, path, "react", id, "2", "👍", "--author", "anna")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	i := strings.Index(s, "- **agent** (") + len("- **agent** (")
	s = s[:i] + "2026-01-02" + s[i+len("2026-01-02"):]
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
	return path, id
}

func TestCommentEdit(t *testing.T) {
	path, id := commentCard(t)
	out, err := run(t, "--file", path, "comment", id, "--edit", "last", "--author", "agent", "--match", "tests  PASS", "--", "- all green")
	if err != nil || !strings.Contains(out, "edited comment 2 on "+id+": Card") {
		t.Fatalf("%v %q", err, out)
	}
	data, _ := os.ReadFile(path)
	if !strings.Contains(string(data), "- **agent** (2026-01-02): - all green\n  <!-- reactions: 👍 anna -->\n") || strings.Contains(string(data), "suggest") {
		t.Errorf("file:\n%s", data)
	}
	out, err = run(t, "--file", path, "comment", id, "--edit", "2", "--author", "agent", "--", "- all green")
	if err != nil || !strings.Contains(out, "already says that") {
		t.Errorf("same text: %v %q", err, out)
	}
	must(t, path, "comment", id, "Merge?", "--edit", "#2", "--author", "agent", "--suggest", "GO", "--suggest", "wait")
	data, _ = os.ReadFile(path)
	if !strings.Contains(string(data), "(2026-01-02): Merge?\n  <!-- suggest: GO | wait -->\n  <!-- reactions: 👍 anna -->\n") {
		t.Errorf("file:\n%s", data)
	}
}

func TestCommentDelete(t *testing.T) {
	path, id := commentCard(t)
	out, err := run(t, "--file", path, "comment", id, "--edit", "2", "--author", "agent", "--delete")
	if err != nil || !strings.Contains(out, "deleted comment 2 on "+id+": Card") {
		t.Fatalf("%v %q", err, out)
	}
	data, _ := os.ReadFile(path)
	if s := string(data); strings.Contains(s, "agent") || strings.Contains(s, "reactions") || !strings.Contains(s, "Can you check?") {
		t.Errorf("file:\n%s", data)
	}
	must(t, path, "comment", id, "--edit", "last", "--author", "anna", "--delete")
	if data, _ := os.ReadFile(path); strings.Contains(string(data), "Comments") {
		t.Errorf("an empty comments section is left:\n%s", data)
	}
}

func TestCommentEditRefusals(t *testing.T) {
	path, id := commentCard(t)
	before, _ := os.ReadFile(path)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{id, "x", "--edit", "1", "--author", "agent"}, `is by "anna", not "agent": you can only edit your own comments`},
		{[]string{id, "--edit", "1", "--author", "agent", "--delete"}, "you can only delete your own comments"},
		{[]string{id, "x", "--edit", "2", "--author", "Agent"}, `is by "agent", not "Agent"`},
		{[]string{id, "x", "--edit", "2", "--author", "agent", "--match", "can you"}, "doesn't contain"},
		{[]string{id, "--edit", "2", "--author", "agent", "--match", "can you", "--delete"}, "doesn't contain"},
		{[]string{id, "x", "--edit", "3", "--author", "agent"}, "no comment 3"},
		{[]string{id, "x", "--edit", "", "--author", "agent"}, "want its number"},
		{[]string{id, "--edit", "2", "--author", "agent"}, "needs the comment's new text"},
		{[]string{id, "--edit", "2", "--author", "agent", "--suggest", "GO"}, "needs the comment's new text"},
		{[]string{id, " \n", "--edit", "2", "--author", "agent", "--suggest", "GO"}, "needs the comment's new text"},
		{[]string{id, "x", "--edit", "2", "--author", "agent", "--delete"}, "--delete takes no new text"},
		{[]string{id, "--edit", "2", "--author", "agent", "--delete", "--suggest", "GO"}, "--delete takes no new text"},
		{[]string{id, "--author", "agent", "--delete"}, "--delete needs --edit"},
		{[]string{id, "x", "--author", "agent", "--match", "tests"}, "--match only goes with --edit"},
		{[]string{id, "x", "--edit", "2"}, `"author"`},
		{[]string{id, "--author", "agent"}, "accepts 2 arg(s)"},
	} {
		if _, err := run(t, append([]string{"--file", path, "comment"}, c.args...)...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%q: %v, want %q", c.args, err, c.want)
		}
	}
	if after, _ := os.ReadFile(path); string(after) != string(before) {
		t.Errorf("a refused edit changed the file:\n%s", after)
	}
}

// Edits and deletes made with --as aren't reported back to the writer, but
// what others did to the same card meanwhile still is.
func TestCommentEditSkipsOnlyOwnChange(t *testing.T) {
	for _, change := range [][]string{{"--", "Tests pass on CI too."}, {"--delete"}} {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
		path, id := commentCard(t)
		for _, name := range []string{"agent", "bot"} {
			must(t, path, "changes", "--as", name, "--json")
		}
		edit := append([]string{"comment", id, "--edit", "2", "--author", "agent", "--as", "agent"}, change...)
		must(t, path, "comment", id, "please review", "--author", "anna")
		must(t, path, edit...)
		if evs := changeTypes(t, path, "agent"); len(evs) != 1 || evs[0] != "comment_added" {
			t.Errorf("%v: writer got %v, want just anna's [comment_added]", change, evs)
		}
		if evs := changeTypes(t, path, "bot"); len(evs) != 1 || evs[0] != "task_updated" {
			t.Errorf("%v: another cursor got %v, want [task_updated]", change, evs)
		}
	}
}
