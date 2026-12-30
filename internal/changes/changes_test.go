package changes

import (
	"reflect"
	"testing"

	"github.com/walm/todomd/internal/task"
)

func date(t *testing.T, s string) task.Date {
	t.Helper()
	d, err := task.ParseDate(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func file(boards ...*task.Board) *task.File {
	return &task.File{Title: "T", Boards: boards}
}

func board(name string, tasks ...*task.Task) *task.Board {
	return &task.Board{Name: name, Tasks: tasks}
}

func byType(evs []Event) map[string][]Event {
	m := map[string][]Event{}
	for _, e := range evs {
		m[e.Type] = append(m[e.Type], e)
	}
	return m
}

func TestDiffAll(t *testing.T) {
	d := date(t, "2026-08-01")
	old := file(
		board("Backlog",
			&task.Task{ID: "aaaa", Title: "Keep me", Tags: []string{"x"}},
			&task.Task{ID: "bbbb", Title: "Move me"},
			&task.Task{ID: "cccc", Title: "Delete me"},
			&task.Task{ID: "dddd", Title: "Comment on me",
				Comments: []task.Comment{{Author: "ai", Date: d, Text: "first"}}},
		),
		board("Done"),
	)
	cur := file(
		board("Backlog",
			// Renamed + retagged + due set: same ID, so this must be an
			// update, never delete+add.
			&task.Task{ID: "aaaa", Title: "Keep me (renamed)", Tags: []string{"x", "y"}, Due: &d},
			&task.Task{ID: "dddd", Title: "Comment on me",
				Comments: []task.Comment{
					{Author: "ai", Date: d, Text: "first"},
					{Author: "walm", Date: d, Text: "second"},
				}},
			&task.Task{ID: "eeee", Title: "Brand new"},
		),
		board("Done", &task.Task{ID: "bbbb", Title: "Move me"}),
	)
	m := byType(Diff(old, cur))

	if n := len(m[TaskUpdated]); n != 1 {
		t.Fatalf("updated = %d", n)
	}
	up := m[TaskUpdated][0]
	if up.Task.ID != "aaaa" {
		t.Errorf("updated id = %s", up.Task.ID)
	}
	if fc := up.Fields["title"]; fc.Old != "Keep me" || fc.New != "Keep me (renamed)" {
		t.Errorf("title change = %+v", fc)
	}
	if _, ok := up.Fields["tags"]; !ok {
		t.Error("tags change missing")
	}
	if fc := up.Fields["due"]; fc.Old != nil || fc.New != "2026-08-01" {
		t.Errorf("due change = %+v", fc)
	}

	if n := len(m[TaskMoved]); n != 1 || m[TaskMoved][0].From != "Backlog" || m[TaskMoved][0].To != "Done" {
		t.Errorf("moved = %+v", m[TaskMoved])
	}
	if n := len(m[TaskAdded]); n != 1 || m[TaskAdded][0].Task.ID != "eeee" {
		t.Errorf("added = %+v", m[TaskAdded])
	}
	if n := len(m[TaskDeleted]); n != 1 || m[TaskDeleted][0].Task.ID != "cccc" {
		t.Errorf("deleted = %+v", m[TaskDeleted])
	}
	if n := len(m[CommentAdded]); n != 1 || m[CommentAdded][0].Comment.Text != "second" {
		t.Errorf("comments = %+v", m[CommentAdded])
	}
}

func TestDiffNoChanges(t *testing.T) {
	f := file(board("B", &task.Task{ID: "aaaa", Title: "Same"}))
	g := file(board("B", &task.Task{ID: "aaaa", Title: "Same"}))
	if evs := Diff(f, g); len(evs) != 0 {
		t.Errorf("events = %+v", evs)
	}
}

func TestDiffReorderIsSilent(t *testing.T) {
	a := &task.Task{ID: "aaaa", Title: "A"}
	b := &task.Task{ID: "bbbb", Title: "B"}
	if evs := Diff(file(board("X", a, b)), file(board("X", b, a))); len(evs) != 0 {
		t.Errorf("reorder should not report: %+v", evs)
	}
}

func TestDiffEditedCommentFallsBackToFieldChange(t *testing.T) {
	d := date(t, "2026-08-01")
	old := file(board("B", &task.Task{ID: "aaaa", Title: "T",
		Comments: []task.Comment{{Author: "ai", Date: d, Text: "original"}}}))
	cur := file(board("B", &task.Task{ID: "aaaa", Title: "T",
		Comments: []task.Comment{{Author: "ai", Date: d, Text: "edited!"}}}))
	m := byType(Diff(old, cur))
	if len(m[CommentAdded]) != 0 {
		t.Error("edited comment must not report comment_added")
	}
	if len(m[TaskUpdated]) != 1 || m[TaskUpdated][0].Fields["comments"].New != 1 {
		t.Errorf("want comments field change, got %+v", m[TaskUpdated])
	}
}

func TestCursorPath(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", "/tmp/state")
	p1, err := CursorPath("/a/TODO.md", "claude")
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := CursorPath("/b/TODO.md", "claude")
	if p1 == p2 {
		t.Error("different files must get different cursor dirs")
	}
	if _, err := CursorPath("/a/TODO.md", "../evil"); err == nil {
		t.Error("path traversal in cursor name must be rejected")
	}
}

// Apply is how a writer folds its own delta into its own cursor snapshot.
// Round-tripping cursor := Apply(cursor, Diff(before, after)) must leave no
// events pending for that writer.
func TestApplyFoldsOwnDelta(t *testing.T) {
	d := date(t, "2026-09-01")
	mk := func() *task.File {
		return file(
			board("Backlog",
				&task.Task{ID: "aaaa", Title: "One", Tags: []string{"x"}},
				&task.Task{ID: "bbbb", Title: "Two"},
			),
			board("Done"),
		)
	}
	cases := []struct {
		name  string
		apply func(f *task.File)
	}{
		{"move", func(f *task.File) {
			tk := f.Boards[0].Tasks[0]
			f.Boards[0].Tasks = f.Boards[0].Tasks[1:]
			f.Boards[1].Tasks = append(f.Boards[1].Tasks, tk)
		}},
		{"update fields", func(f *task.File) {
			tk := f.Boards[0].Tasks[0]
			tk.Title = "One renamed"
			tk.Tags = []string{"y", "z"}
			tk.Due = &d
			tk.Description = "body"
		}},
		{"clear due and tags", func(f *task.File) {
			tk := f.Boards[0].Tasks[0]
			tk.Due = nil
			tk.Tags = nil
		}},
		{"comment", func(f *task.File) {
			tk := f.Boards[0].Tasks[1]
			tk.Comments = append(tk.Comments, task.Comment{Author: "bot", Date: d, Text: "mine"})
		}},
		{"add", func(f *task.File) {
			f.Boards[0].Tasks = append(f.Boards[0].Tasks, &task.Task{ID: "cccc", Title: "Three"})
		}},
		{"add to a new board", func(f *task.File) {
			f.Boards = append(f.Boards, board("Review", &task.Task{ID: "dddd", Title: "Four"}))
		}},
		{"delete", func(f *task.File) {
			f.Boards[0].Tasks = f.Boards[0].Tasks[:1]
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			before, after, cursor := mk(), mk(), mk()
			c.apply(after)
			own := Diff(before, after)
			if len(own) == 0 {
				t.Fatal("test premise: mutation produced no events")
			}
			Apply(cursor, own)
			if evs := Diff(cursor, after); len(evs) != 0 {
				t.Errorf("own delta still pending after Apply: %+v", evs)
			}
		})
	}
}

// Folding in the writer's own delta must not swallow what someone else did —
// not even on the same task.
func TestApplyKeepsOthersChangesPending(t *testing.T) {
	d := date(t, "2026-09-01")
	cursor := file(board("Backlog", &task.Task{ID: "aaaa", Title: "One"}), board("Done"))

	// Someone else comments on the task and renames it...
	other := file(board("Backlog", &task.Task{ID: "aaaa", Title: "One (theirs)",
		Comments: []task.Comment{{Author: "human", Date: d, Text: "please review"}}}), board("Done"))
	// ...then the writer moves that same task to Done.
	after := file(board("Backlog"), board("Done", &task.Task{ID: "aaaa", Title: "One (theirs)",
		Comments: []task.Comment{{Author: "human", Date: d, Text: "please review"}}}))

	Apply(cursor, Diff(other, after)) // the writer's own delta: just the move
	got := byType(Diff(cursor, after))
	if len(got[TaskMoved]) != 0 {
		t.Error("writer's own move should have been folded in")
	}
	if len(got[CommentAdded]) != 1 {
		t.Errorf("other's comment must stay pending, got %+v", got)
	}
	if len(got[TaskUpdated]) != 1 || got[TaskUpdated][0].Fields["title"].New != "One (theirs)" {
		t.Errorf("other's rename must stay pending, got %+v", got[TaskUpdated])
	}
}

func TestDiffAndApplyPriority(t *testing.T) {
	old := file(board("B", &task.Task{ID: "aaaa", Title: "T"}))
	cur := file(board("B", &task.Task{ID: "aaaa", Title: "T", Priority: task.PriorityHigh}))
	evs := Diff(old, cur)
	if len(evs) != 1 || evs[0].Type != TaskUpdated {
		t.Fatalf("events = %+v", evs)
	}
	fc := evs[0].Fields["priority"]
	if fc.Old != "normal" || fc.New != "high" {
		t.Errorf("priority change = %+v", fc)
	}
	// And a writer folding its own priority change sees nothing pending.
	cursor := file(board("B", &task.Task{ID: "aaaa", Title: "T"}))
	Apply(cursor, evs)
	if rest := Diff(cursor, cur); len(rest) != 0 {
		t.Errorf("own priority change still pending: %+v", rest)
	}
}

func TestDiffAndApplyLinks(t *testing.T) {
	old := file(board("B", &task.Task{ID: "aaaa", Title: "x", Links: []task.Link{{Kind: "blocks", ID: "bbbb"}}}, &task.Task{ID: "bbbb", Title: "y"}))
	cur := old.Clone()
	cur.Boards[0].Tasks[0].Links = nil
	cur.Boards[0].Tasks[1].Links = []task.Link{{Kind: "split from", ID: "aaaa"}}
	evs := Diff(old, cur)
	if len(evs) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	a, b := evs[0].Fields["links"], evs[1].Fields["links"]
	if got := a.Old.([]LinkValue); len(got) != 1 || got[0] != (LinkValue{"blocks", "bbbb"}) || len(a.New.([]LinkValue)) != 0 {
		t.Errorf("aaaa: %+v", a)
	}
	if got := b.New.([]LinkValue); len(got) != 1 || got[0] != (LinkValue{"split from", "aaaa"}) {
		t.Errorf("bbbb: %+v", b)
	}
	snap := old.Clone()
	Apply(snap, evs)
	if len(Diff(snap, cur)) != 0 {
		t.Error("Apply didn't fold the link changes")
	}
}

func TestDiffAndApplySticker(t *testing.T) {
	old := file(board("B", &task.Task{ID: "aaaa", Title: "x", Sticker: "fire"}, &task.Task{ID: "bbbb", Title: "y"}))
	cur := old.Clone()
	cur.Boards[0].Tasks[0].Sticker = ""
	cur.Boards[0].Tasks[1].Sticker = "red"
	evs := Diff(old, cur)
	if len(evs) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	a, b := evs[0].Fields["sticker"], evs[1].Fields["sticker"]
	if a.Old != "fire" || a.New != nil || b.Old != nil || b.New != "red" {
		t.Errorf("fields: %+v %+v", a, b)
	}
	snap := old.Clone()
	Apply(snap, evs)
	if len(Diff(snap, cur)) != 0 {
		t.Error("Apply didn't fold the sticker changes")
	}
}

func TestDiffAndApplyReactions(t *testing.T) {
	c := func(text string, rs ...task.Reaction) task.Comment {
		return task.Comment{Author: "a", Date: task.Date{Year: 2026, Month: 11, Day: 13}, Text: text, Reactions: rs}
	}
	old := file(board("B", &task.Task{ID: "aaaa", Title: "x", Comments: []task.Comment{
		c("one", task.Reaction{Emoji: "👍", By: []string{"walm"}}), c("two"),
	}}))
	cur := old.Clone()
	x := cur.Boards[0].Tasks[0]
	x.Comments[1].React("👀", "agent", false)
	x.Comments = append(x.Comments, c("three", task.Reaction{Emoji: "✅", By: []string{"ai"}}))
	evs := Diff(old, cur)
	if len(evs) != 2 || evs[0].Type != CommentAdded || evs[1].Type != TaskUpdated {
		t.Fatalf("events = %+v", evs)
	}
	f := evs[1].Fields["reactions"]
	want := FieldChange{[]ReactionValue{}, []ReactionValue{{Comment: 2, Emoji: "👀", By: []string{"agent"}}}}
	if !reflect.DeepEqual(f, want) || len(evs[1].Fields) != 1 || !OnlyReactions(evs[1]) {
		t.Errorf("fields: %+v", evs[1].Fields)
	}
	if OnlyReactions(evs[0]) {
		t.Error("a comment_added counts as reactions only")
	}
	snap := old.Clone()
	Apply(snap, evs)
	if len(Diff(snap, cur)) != 0 {
		t.Errorf("Apply didn't fold the reaction changes: %+v", Diff(snap, cur))
	}
	// An edit mid-list reports comments, which carries the reactions too.
	cur2 := old.Clone()
	cur2.Boards[0].Tasks[0].Comments = cur2.Boards[0].Tasks[0].Comments[1:]
	cur2.Boards[0].Tasks[0].Comments[0].React("🎉", "walm", false)
	evs = Diff(old, cur2)
	if len(evs) != 1 || evs[0].Fields["comments"] == (FieldChange{}) || OnlyReactions(evs[0]) {
		t.Fatalf("events = %+v", evs)
	}
	if _, ok := evs[0].Fields["reactions"]; ok {
		t.Error("reported reactions next to a comment-list edit")
	}
}

func TestReactedComments(t *testing.T) {
	e := Event{Type: TaskUpdated, Fields: map[string]FieldChange{"reactions": {
		[]ReactionValue{{Comment: 3, Emoji: "👍", By: []string{"a"}}},
		[]ReactionValue{{Comment: 1, Emoji: "👀", By: []string{"b"}}, {Comment: 3, Emoji: "👍", By: []string{"a", "c"}}},
	}}}
	if got := ReactedComments(e); !reflect.DeepEqual(got, []int{1, 3}) {
		t.Errorf("got %v", got)
	}
	if ReactedComments(Event{Type: TaskUpdated, Fields: map[string]FieldChange{"title": {"a", "b"}}}) != nil {
		t.Error("reacted comments without reactions")
	}
}

func TestDiffAndApplyAssignee(t *testing.T) {
	old := file(board("B", &task.Task{ID: "aaaa", Title: "x", Assignee: "anna"}, &task.Task{ID: "bbbb", Title: "y"}, &task.Task{ID: "cccc", Title: "z", Assignee: "bob"}))
	cur := old.Clone()
	cur.Boards[0].Tasks[0].Assignee = ""
	cur.Boards[0].Tasks[1].Assignee = "agent"
	cur.Boards[0].Tasks[2].Assignee = "anna"
	evs := Diff(old, cur)
	if len(evs) != 3 {
		t.Fatalf("events = %+v", evs)
	}
	a, b, c := evs[0].Fields["assignee"], evs[1].Fields["assignee"], evs[2].Fields["assignee"]
	if a.Old != "anna" || a.New != nil || b.Old != nil || b.New != "agent" || c.Old != "bob" || c.New != "anna" {
		t.Errorf("fields: %+v %+v %+v", a, b, c)
	}
	snap := old.Clone()
	Apply(snap, evs)
	if len(Diff(snap, cur)) != 0 {
		t.Error("Apply didn't fold the assignee changes")
	}
}

func TestDiffAndApplyStart(t *testing.T) {
	s := task.Date{Year: 2026, Month: 11, Day: 10}
	old := file(board("B", &task.Task{ID: "aaaa", Title: "x", Start: &s}, &task.Task{ID: "bbbb", Title: "y"}))
	cur := old.Clone()
	cur.Boards[0].Tasks[0].Start = nil
	cur.Boards[0].Tasks[1].Start = &s
	evs := Diff(old, cur)
	if len(evs) != 2 {
		t.Fatalf("events = %+v", evs)
	}
	a, b := evs[0].Fields["start"], evs[1].Fields["start"]
	if a.Old != "2026-11-10" || a.New != nil || b.Old != nil || b.New != "2026-11-10" {
		t.Errorf("fields: %+v %+v", a, b)
	}
	snap := old.Clone()
	Apply(snap, evs)
	if len(Diff(snap, cur)) != 0 {
		t.Error("Apply didn't fold the start changes")
	}
}

// Replaying a comment edit or deletion onto a snapshot that lags behind
// leaves what others did in between to be reported.
func TestApplyCommentEditKeepsOthersChanges(t *testing.T) {
	c := func(text string, by ...string) task.Comment {
		x := task.Comment{Author: "a", Date: task.Date{Year: 2026, Month: 11, Day: 13}, Text: text}
		if len(by) > 0 {
			x.Reactions = []task.Reaction{{Emoji: "👍", By: by}}
		}
		return x
	}
	for _, x := range []struct {
		name                 string
		snap, old, cur, want []task.Comment
	}{
		{"edit", []task.Comment{c("1"), c("2")}, []task.Comment{c("1"), c("2"), c("new")}, []task.Comment{c("1"), c("2!"), c("new")}, []task.Comment{c("1"), c("2!")}},
		{"delete", []task.Comment{c("1"), c("2")}, []task.Comment{c("1"), c("2"), c("new")}, []task.Comment{c("2"), c("new")}, []task.Comment{c("2")}},
		{"unseen reaction on the edited one", []task.Comment{c("1")}, []task.Comment{c("1", "walm")}, []task.Comment{c("1!", "walm")}, []task.Comment{c("1!")}},
		{"edited one not seen yet", []task.Comment{c("1")}, []task.Comment{c("1"), c("2")}, []task.Comment{c("1"), c("2!")}, []task.Comment{c("1")}},
		{"second of two alike", []task.Comment{c("1"), c("1")}, []task.Comment{c("1"), c("1"), c("new")}, []task.Comment{c("1"), c("1!"), c("new")}, []task.Comment{c("1"), c("1!")}},
	} {
		on := func(cs []task.Comment) *task.File {
			return file(board("B", &task.Task{ID: "aaaa", Title: "x", Comments: task.CloneComments(cs)}))
		}
		snap := on(x.snap)
		Apply(snap, Diff(on(x.old), on(x.cur)))
		if got := snap.Boards[0].Tasks[0].Comments; !task.SameComments(got, x.want) {
			t.Errorf("%s: got %+v, want %+v", x.name, got, x.want)
		}
	}
}
