// Package cli wires the todomd command tree. All mutating commands support
// --json (printing the affected task in the pinned schema); errors map to
// exit codes: 1 general, 2 task, board or link not found, 3 ambiguous ID prefix,
// for todomd.online 4 not logged in, 5 not linked, 6 unreachable, 7 too old,
// and 8 board name already taken.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"text/tabwriter"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/walm/todomd/internal/changes"
	"github.com/walm/todomd/internal/cloud"
	"github.com/walm/todomd/internal/cloudsync"
	"github.com/walm/todomd/internal/markdown"
	"github.com/walm/todomd/internal/selfupdate"
	"github.com/walm/todomd/internal/store"
	"github.com/walm/todomd/internal/suggest"
	"github.com/walm/todomd/internal/task"
	"github.com/walm/todomd/internal/tui"
	"github.com/walm/todomd/internal/vcs"
)

type commentJSON struct {
	Author    string         `json:"author"`
	Date      task.Date      `json:"date"`
	Text      string         `json:"text"`
	Reactions []reactionJSON `json:"reactions"`
	Mentions  []string       `json:"mentions"` // @handles in text, lowercase; [] for none
	// Suggestions are the replies the comment offers (see internal/suggest); [] for none.
	Suggestions []string `json:"suggestions"`
}

type taskJSON struct {
	ID          string         `json:"id"`
	Board       string         `json:"board"`
	Title       string         `json:"title"`
	Tags        []string       `json:"tags"`
	Priority    task.Priority  `json:"priority"`
	Start       *task.Date     `json:"start"`
	Due         *task.Date     `json:"due"`
	Sticker     *string        `json:"sticker"`  // a name, or null
	Assignee    *string        `json:"assignee"` // a handle, or null
	Description string         `json:"description"`
	Links       []cardLinkJSON `json:"links"`
	Comments    []commentJSON  `json:"comments"`
}

// toJSON renders a task; f is the file it is on, for its links in both
// directions. With a nil f only the links the card stores are listed, and
// without titles.
func toJSON(f *task.File, t *task.Task, board string) taskJSON {
	out := taskJSON{
		ID:          t.ID,
		Board:       board,
		Title:       t.Title,
		Tags:        append([]string{}, t.Tags...),
		Priority:    t.Priority,
		Start:       t.Start,
		Due:         t.Due,
		Sticker:     stickerJSON(t.Sticker),
		Assignee:    stickerJSON(t.Assignee),
		Description: t.Description,
		Links:       linksJSON(f, t),
		Comments:    []commentJSON{},
	}
	for _, c := range t.Comments {
		out.Comments = append(out.Comments, toCommentJSON(c))
	}
	return out
}

func jsonEncoder() *json.Encoder { return json.NewEncoder(os.Stdout) }

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// version is stamped by the release build via
// -ldflags "-X github.com/walm/todomd/internal/cli.version=v0.x.y";
// plain `go build` / `go install` falls back to module build info.
var version = "dev"

func resolveVersion() string {
	if version != "dev" {
		return version
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return version
}

var (
	flagFile string
	flagJSON bool
	flagAs   string
)

// selfCursor is the cursor this invocation acts as: --as, else $TODOMD_CURSOR.
// Empty means the writer isn't tracking changes, so there is nothing to skip.
func selfCursor() string {
	if flagAs != "" {
		return flagAs
	}
	return os.Getenv("TODOMD_CURSOR")
}

// asFlag adds --as to a mutating command: the write is attributed to that
// cursor so `changes --as <name>` won't report it back to its own author.
func asFlag(cmd *cobra.Command) {
	cmd.Flags().StringVar(&flagAs, "as", "",
		"attribute this write to a cursor so 'changes --as <name>' skips it (env TODOMD_CURSOR)")
}

// skipOwnChange folds the delta just written into the writer's own cursor
// snapshot, so the writer is not notified about its own mutation. Only the
// fields this write touched are folded in: anything another writer changed —
// a human comment on the same task, say — stays pending.
func skipOwnChange(path string, before, after *task.File) {
	name := selfCursor()
	if name == "" || before == nil || after == nil {
		return
	}
	warn := func(err error) {
		fmt.Fprintf(os.Stderr, "todomd: warning: cursor %q not advanced: %v\n", name, err)
	}
	cpath, err := changes.CursorPath(path, name)
	if err != nil {
		warn(err)
		return
	}
	data, ok, err := changes.LoadCursor(cpath)
	if err != nil {
		warn(err)
		return
	}
	if !ok {
		return // consumer hasn't started tracking; its first read baselines anyway
	}
	snap, err := markdown.Parse(data)
	if err != nil {
		warn(err)
		return
	}
	changes.Apply(snap, changes.Diff(before, after))
	if err := changes.SaveCursor(cpath, markdown.Write(snap)); err != nil {
		warn(err)
	}
}

func newStore(forInit bool) (*store.Store, error) {
	if forInit && flagFile == "" && os.Getenv("TODOMD_FILE") == "" {
		p, err := filepath.Abs(store.DefaultFileName)
		if err != nil {
			return nil, err
		}
		return &store.Store{Path: p}, nil
	}
	p, err := store.Discover(flagFile)
	if err != nil {
		return nil, err
	}
	return &store.Store{Path: p}, nil
}

// mutate runs fn under the store lock and prints the affected task
// (JSON or a one-line confirmation built by msg).
func mutate(fn func(*task.File) (*task.Task, error), msg func(t *task.Task, board string) string) error {
	s, err := newStore(false)
	if err != nil {
		return err
	}
	var affected *task.Task
	var boardName string
	var final *task.File
	before, after, err := s.MutateTracked(func(f *task.File) error {
		t, err := fn(f)
		if err != nil {
			return err
		}
		affected, final = t, f
		if b := store.BoardOf(f, t); b != nil {
			boardName = b.Name
		}
		return nil
	})
	if err != nil {
		return err
	}
	skipOwnChange(s.Path, before, after)
	if flagJSON {
		return printJSON(toJSON(final, affected, boardName))
	}
	fmt.Println(msg(affected, boardName))
	return nil
}

// Execute runs the CLI and returns the process exit code.
func Execute() int {
	root := newRoot()
	if err := root.Execute(); err != nil {
		fmt.Fprintln(os.Stderr, "todomd: "+explain(err))
		return classify(err)
	}
	return 0
}

// classify maps an error to the process exit code: 0 none, 2 task, board
// or link not found, 3 ambiguous ID prefix, 4 not logged in (or the token was
// revoked), 5 not linked (or the project is gone), 6 todomd.online
// unreachable, 7 this todomd is too old for the service, 8 board name
// already taken, 1 anything else.
func classify(err error) int {
	var nf *store.NotFoundError
	var bnf *store.BoardNotFoundError
	var lnf *store.LinkNotFoundError
	var exists *store.BoardExistsError
	var amb *store.AmbiguousError
	var unavailable *cloud.UnavailableError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &nf), errors.As(err, &bnf), errors.As(err, &lnf):
		return 2
	case errors.As(err, &amb):
		return 3
	case errors.Is(err, cloud.ErrNotLoggedIn), errors.Is(err, cloudsync.ErrAccessRevoked), cloud.IsStatus(err, 401, ""):
		return 4
	case errors.Is(err, cloudsync.ErrNotLinked), errors.Is(err, cloudsync.ErrProjectDeleted), cloud.IsStatus(err, 404, ""):
		return 5
	case errors.As(err, &unavailable):
		return 6
	case cloud.IsStatus(err, 426, ""):
		return 7
	case errors.As(err, &exists):
		return 8
	default:
		return 1
	}
}

// explain adds what to do next to the errors that need a person.
func explain(err error) string {
	msg := err.Error()
	switch {
	case cloud.IsStatus(err, 401, ""):
		return msg + " (the login is no longer valid: run 'todomd login')"
	case cloud.IsStatus(err, 426, ""):
		return msg
	case cloud.IsStatus(err, 404, "") && !errors.Is(err, cloudsync.ErrProjectDeleted):
		return msg + " (the linked project is gone or no longer shared with you: run 'todomd unlink')"
	}
	return msg
}

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:           "todomd",
		Short:         "Kanban TUI and agent-friendly CLI over a markdown TODO.md",
		Version:       resolveVersion(),
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(false)
			if err != nil {
				return err
			}
			return tui.Run(s, resolveVersion(), tuiSync())
		},
	}
	root.PersistentFlags().StringVarP(&flagFile, "file", "f", "", "path to the todo markdown file (default: TODO.md, searched upward; env TODOMD_FILE)")

	addCommandGroups(root)

	// Mention a newer release at the end of --help. It goes to stderr so the
	// help text on stdout stays byte-identical for anything parsing it, and it
	// reads the cached answer only — never the network — so help stays instant.
	// No other command prints this line: agents drive them, and hear of a
	// release as an update_available event instead (see updatecheck.go).
	defaultHelp := root.HelpFunc()
	root.SetHelpFunc(func(c *cobra.Command, args []string) {
		defaultHelp(c, args)
		if n := selfupdate.Notice(resolveVersion()); n != "" {
			fmt.Fprintln(os.Stderr, "\n"+n)
		}
	})
	return root
}

func jsonFlag(cmd *cobra.Command) {
	cmd.Flags().BoolVar(&flagJSON, "json", false, "print JSON")
}

func newInit() *cobra.Command {
	var title string
	cmd := &cobra.Command{
		Use:   "init",
		Short: "Create a new todo file with default boards",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(true)
			if err != nil {
				return err
			}
			if err := store.Init(s.Path, title); err != nil {
				return err
			}
			fmt.Printf("created %s\n", s.Path)
			return nil
		},
	}
	cmd.Flags().StringVar(&title, "title", "TODO", "file title")
	return cmd
}

func newList() *cobra.Command {
	var board, tag, priority, sticker, assignee string
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List tasks",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(false)
			if err != nil {
				return err
			}
			f, err := s.Load()
			if err != nil {
				return err
			}
			var wantPriority *task.Priority
			if priority != "" {
				p, err := task.ParsePriority(priority)
				if err != nil {
					return err
				}
				wantPriority = &p
			}
			matchSticker, err := stickerFilter(sticker)
			if err != nil {
				return err
			}
			matchAssignee, err := assigneeFilter(assignee)
			if err != nil {
				return err
			}
			match := func(b *task.Board, t *task.Task) bool {
				if !matchSticker(t) || !matchAssignee(t) {
					return false
				}
				if board != "" && !strings.EqualFold(b.Name, board) {
					return false
				}
				if wantPriority != nil && t.Priority != *wantPriority {
					return false
				}
				if tag != "" {
					norm, _ := task.NormalizeTag(tag)
					found := false
					for _, tg := range t.Tags {
						if tg == norm {
							found = true
						}
					}
					if !found {
						return false
					}
				}
				return true
			}
			if flagJSON {
				type boardJSON struct {
					Name  string     `json:"name"`
					Tasks []taskJSON `json:"tasks"`
				}
				out := struct {
					File   string      `json:"file"`
					Boards []boardJSON `json:"boards"`
				}{File: s.Path, Boards: []boardJSON{}}
				for _, b := range f.Boards {
					bj := boardJSON{Name: b.Name, Tasks: []taskJSON{}}
					for _, t := range b.Tasks {
						if match(b, t) {
							bj.Tasks = append(bj.Tasks, toJSON(f, t, b.Name))
						}
					}
					out.Boards = append(out.Boards, bj)
				}
				return printJSON(out)
			}
			// The sticker column only when a listed card has one, so other
			// lists read exactly as before.
			stickers := false
			for _, b := range f.Boards {
				for _, t := range b.Tasks {
					stickers = stickers || (t.Sticker != "" && match(b, t))
				}
			}
			w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
			for _, b := range f.Boards {
				for _, t := range b.Tasks {
					if !match(b, t) {
						continue
					}
					tags := ""
					if len(t.Tags) > 0 {
						tags = "#" + strings.Join(t.Tags, " #")
					}
					if t.Assignee != "" {
						// After the tags, so lists without assignees read
						// exactly as before.
						tags = strings.TrimSpace(tags + " @" + t.Assignee)
					}
					due := ""
					if t.Due != nil {
						due = t.Due.String()
					}
					prio := ""
					if t.Priority != task.PriorityNormal {
						prio = "!" + t.Priority.String()
					}
					if stickers {
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, b.Name, t.Title, prio, tags, due, stickerMark(t.Sticker))
					} else {
						fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", t.ID, b.Name, t.Title, prio, tags, due)
					}
				}
			}
			return w.Flush()
		},
	}
	cmd.Flags().StringVar(&board, "board", "", "only this board")
	cmd.Flags().StringVar(&tag, "tag", "", "only tasks with this tag")
	cmd.Flags().StringVar(&priority, "priority", "", "only tasks with this priority (high, normal, low)")
	cmd.Flags().StringVar(&sticker, "sticker", "", "only tasks with this sticker (a name or emoji), any sticker (any), or none (none)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "only tasks assigned to this handle, to you (me), to anyone (any), or to no one (none)")
	cmd.Flags().StringVar(&flagAs, "as", "", "who 'me' is in --assignee (env TODOMD_CURSOR; default: your todomd.online handle)")
	jsonFlag(cmd)
	return cmd
}

func newShow() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "show <id>",
		Short: "Show one task in full",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(false)
			if err != nil {
				return err
			}
			f, err := s.Load()
			if err != nil {
				return err
			}
			b, i, err := store.FindTask(f, args[0])
			if err != nil {
				return err
			}
			t := b.Tasks[i]
			if flagJSON {
				return printJSON(toJSON(f, t, b.Name))
			}
			fmt.Printf("id:     %s\nboard:  %s\ntitle:  %s\n", t.ID, b.Name, t.Title)
			if len(t.Tags) > 0 {
				fmt.Printf("tags:   #%s\n", strings.Join(t.Tags, " #"))
			}
			if t.Priority != task.PriorityNormal {
				fmt.Printf("prio:   %s\n", t.Priority)
			}
			if t.Start != nil {
				fmt.Printf("start:  %s\n", t.Start)
			}
			if t.Due != nil {
				fmt.Printf("due:    %s\n", t.Due)
			}
			if t.Sticker != "" {
				fmt.Printf("sticker: %s\n", task.StickerLabel(t.Sticker))
			}
			if t.Assignee != "" {
				fmt.Printf("assignee: @%s\n", t.Assignee)
			}
			if views := store.LinksOf(f, t); len(views) > 0 {
				writeLinkRows(os.Stdout, views, "links:  ", "        ")
			}
			if t.Description != "" {
				fmt.Printf("\n%s\n", t.Description)
			}
			if len(t.Comments) > 0 {
				fmt.Println("\ncomments:")
				for k, c := range t.Comments {
					body, sg := c.Text, []string(nil)
					if k == len(t.Comments)-1 {
						// the options are shown on the reply line below
						sg = suggest.Parse(c.Text)
						body = suggest.Strip(c.Text)
					}
					text := strings.ReplaceAll(body, "\n", "\n     ")
					fmt.Printf("  %d. %s (%s): %s\n", k+1, c.Author, c.Date, text)
					if r := reactionsLine(c.Reactions); r != "" {
						fmt.Printf("     %s\n", r)
					}
					if len(sg) > 0 {
						fmt.Printf("     → reply: %s\n", strings.Join(sg, " · "))
					}
				}
			}
			return nil
		},
	}
	jsonFlag(cmd)
	return cmd
}

func newAdd() *cobra.Command {
	var board, desc, start, due, priority, sticker, assignee string
	var tags, links []string
	cmd := &cobra.Command{
		Use:   "add <title>",
		Short: "Add a task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			t := &task.Task{Title: args[0], Description: desc, Tags: tags}
			if priority != "" {
				p, err := task.ParsePriority(priority)
				if err != nil {
					return err
				}
				t.Priority = p
			}
			if due != "" {
				d, err := task.ParseDate(due)
				if err != nil {
					return err
				}
				t.Due = &d
			}
			if start != "" {
				d, err := task.ParseDate(start)
				if err != nil {
					return err
				}
				t.Start = &d
			}
			if err := task.CheckStartDue(t.Start, t.Due); err != nil {
				return err
			}
			if sticker != "" {
				name, err := task.ParseSticker(sticker)
				if err != nil {
					return err
				}
				t.Sticker = name
			}
			if assignee != "" {
				h, err := updateAssigneeArg(assignee, false)
				if err != nil {
					return err
				}
				t.Assignee = h
			}
			return mutate(func(f *task.File) (*task.Task, error) {
				if err := addLinks(f, t, links); err != nil {
					return nil, err
				}
				return store.Add(f, board, t)
			}, func(t *task.Task, b string) string {
				return fmt.Sprintf("added %s to %s: %s", t.ID, b, t.Title)
			})
		},
	}
	cmd.Flags().StringVar(&board, "board", "", "target board (default: first board; created if missing)")
	cmd.Flags().StringVar(&desc, "desc", "", "description (markdown)")
	cmd.Flags().StringArrayVar(&tags, "tag", nil, "tag (repeatable)")
	cmd.Flags().StringVar(&start, "start", "", "start date YYYY-MM-DD (not after the due date)")
	cmd.Flags().StringVar(&due, "due", "", "due date YYYY-MM-DD")
	cmd.Flags().StringVar(&priority, "priority", "", "priority: high, normal (default) or low")
	cmd.Flags().StringArrayVar(&links, "link", nil, "link to a card on the board, kind:id (repeatable; e.g. split-from:3f2a, blocks:9e41)")
	cmd.Flags().StringVar(&sticker, "sticker", "", "sticker: an emoji name or emoji (fire, 🔥, …) or a ribbon colour (red, …); see 'todomd sticker --help'")
	cmd.Flags().StringVar(&assignee, "assignee", "", "assign it to this handle, or to you (me); see 'todomd assign --help'")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func newUpdate() *cobra.Command {
	var opts store.UpdateOpts
	var title, desc, start, due, priority, sticker, assignee string
	var tags []string
	cmd := &cobra.Command{
		Use:   "update <id>",
		Short: "Update task fields (only given flags change)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("title") {
				opts.Title = &title
			}
			if cmd.Flags().Changed("desc") {
				opts.Description = &desc
			}
			if cmd.Flags().Changed("tag") {
				opts.Tags = &tags
			}
			if priority != "" {
				p, err := task.ParsePriority(priority)
				if err != nil {
					return err
				}
				opts.Priority = &p
			}
			if due != "" {
				d, err := task.ParseDate(due)
				if err != nil {
					return err
				}
				opts.Due = &d
			}
			if start != "" {
				if strings.EqualFold(start, "none") {
					opts.ClearStart = true
				} else {
					d, err := task.ParseDate(start)
					if err != nil {
						return err
					}
					opts.Start = &d
				}
			}
			if cmd.Flags().Changed("sticker") {
				name, err := task.ParseSticker(sticker)
				if err != nil {
					return err
				}
				opts.Sticker = &name
			}
			if cmd.Flags().Changed("assignee") {
				h, err := updateAssigneeArg(assignee, true)
				if err != nil {
					return err
				}
				opts.Assignee = &h
			}
			if opts == (store.UpdateOpts{}) {
				return errors.New("nothing to update: pass at least one flag")
			}
			return mutate(func(f *task.File) (*task.Task, error) {
				return store.Update(f, args[0], opts)
			}, func(t *task.Task, b string) string {
				return fmt.Sprintf("updated %s: %s", t.ID, t.Title)
			})
		},
	}
	cmd.Flags().StringVar(&title, "title", "", "new title")
	cmd.Flags().StringVar(&desc, "desc", "", "new description")
	cmd.Flags().StringArrayVar(&tags, "tag", nil, "replacement tag set (repeatable)")
	cmd.Flags().StringVar(&start, "start", "", "new start date YYYY-MM-DD, or none (not after the due date)")
	cmd.Flags().StringVar(&due, "due", "", "new due date YYYY-MM-DD")
	cmd.Flags().StringVar(&priority, "priority", "", "new priority: high, normal or low")
	cmd.Flags().StringVar(&sticker, "sticker", "", "new sticker (a name, an emoji, a ribbon colour, or none)")
	cmd.Flags().StringVar(&assignee, "assignee", "", "new assignee: a handle, you (me), or none")
	cmd.Flags().BoolVar(&opts.ClearStart, "clear-start", false, "remove the start date")
	cmd.Flags().BoolVar(&opts.ClearDue, "clear-due", false, "remove the due date")
	cmd.Flags().BoolVar(&opts.ClearTags, "clear-tags", false, "remove all tags")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func newMove() *cobra.Command {
	var to string
	var pos int
	cmd := &cobra.Command{
		Use:   "move <id>",
		Short: "Move a task to a board and/or position",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if to == "" && !cmd.Flags().Changed("pos") {
				return errors.New("pass --to and/or --pos")
			}
			if cmd.Flags().Changed("pos") && pos < 1 {
				return errors.New("--pos must be >= 1")
			}
			return mutate(func(f *task.File) (*task.Task, error) {
				return store.Move(f, args[0], to, pos)
			}, func(t *task.Task, b string) string {
				return fmt.Sprintf("moved %s to %s: %s", t.ID, b, t.Title)
			})
		},
	}
	cmd.Flags().StringVar(&to, "to", "", "target board (default: current; created if missing)")
	cmd.Flags().IntVar(&pos, "pos", 0, "1-based position in the target (default: append)")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func newDone() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "done <id>",
		Short: "Move a task to the Done board",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return mutate(func(f *task.File) (*task.Task, error) {
				return store.Move(f, args[0], "Done", 0)
			}, func(t *task.Task, b string) string {
				return fmt.Sprintf("done %s: %s", t.ID, t.Title)
			})
		},
	}
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func newComment() *cobra.Command {
	var author, edit, match string
	var suggestions []string
	var del bool
	cmd := &cobra.Command{
		Use:   "comment <id> [<text>]",
		Short: "Add a comment to a task, or edit or delete your own",
		Long: `Adds a comment to a card. With --edit it changes a comment you wrote
instead: <text> replaces its whole text, any --suggest line included, and
its date and reactions stay. With --edit and --delete it removes the
comment.

Name the comment by its number as 'todomd show' prints it, or "last".
--match makes sure it is the comment you mean: its text must contain that
text (case and spacing aside), or nothing changes. Only a comment whose
author is exactly --author can be edited or deleted.`,
		Example: `  todomd comment 3f2a "Tests pass." --author agent
  todomd comment 3f2a --edit last --author agent --match "tests pass" -- "Tests pass on CI too."
  todomd comment 3f2a --edit 2 --author agent --delete`,
		Args: func(cmd *cobra.Command, args []string) error {
			editing := cmd.Flags().Changed("edit")
			switch {
			case del && !editing:
				return errors.New("--delete needs --edit <n|last> to say which comment")
			case cmd.Flags().Changed("match") && !editing:
				return errors.New("--match only goes with --edit")
			case del && (len(args) > 1 || len(suggestions) > 0):
				return errors.New("--delete takes no new text or --suggest")
			case del:
				return cobra.ExactArgs(1)(cmd, args)
			case editing && len(args) == 1:
				return errors.New("--edit needs the comment's new text (or --delete to remove it)")
			}
			return cobra.ExactArgs(2)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			var k int
			if del {
				return mutate(func(f *task.File) (*task.Task, error) {
					t, i, err := store.DeleteComment(f, args[0], edit, match, author)
					k = i
					return t, err
				}, func(t *task.Task, b string) string {
					return fmt.Sprintf("deleted comment %d on %s: %s", k+1, t.ID, t.Title)
				})
			}
			text := args[1]
			editing := cmd.Flags().Changed("edit")
			if editing && strings.TrimSpace(text) == "" {
				return errors.New("--edit needs the comment's new text (or --delete to remove it)")
			}
			if len(suggestions) > 0 {
				line, err := suggest.Line(suggestions)
				if err != nil {
					return err
				}
				text = strings.TrimRight(text, " \t\r\n") + "\n" + line
			}
			if editing {
				var changed bool
				return mutate(func(f *task.File) (*task.Task, error) {
					t, i, ch, err := store.EditComment(f, args[0], edit, match, author, text)
					k, changed = i, ch
					return t, err
				}, func(t *task.Task, b string) string {
					if !changed {
						return fmt.Sprintf("comment %d on %s already says that: %s", k+1, t.ID, t.Title)
					}
					return fmt.Sprintf("edited comment %d on %s: %s", k+1, t.ID, t.Title)
				})
			}
			return mutate(func(f *task.File) (*task.Task, error) {
				return store.AddComment(f, args[0], author, text)
			}, func(t *task.Task, b string) string {
				return fmt.Sprintf("commented on %s: %s", t.ID, t.Title)
			})
		},
	}
	cmd.Flags().StringVar(&author, "author", "", "comment author (e.g. ai, or a name)")
	cmd.Flags().StringVar(&edit, "edit", "", "change your own comment instead: its number in 'show', or last")
	cmd.Flags().BoolVar(&del, "delete", false, "with --edit, delete that comment")
	cmd.Flags().StringVar(&match, "match", "", "with --edit, only if the comment's text contains this")
	cmd.Flags().StringArrayVar(&suggestions, "suggest", nil, "suggested reply, shown as a button on the web (repeatable, max 4, each up to 40 characters)")
	cmd.MarkFlagRequired("author")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func newDelete() *cobra.Command {
	var yes bool
	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Delete a task",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes && term.IsTerminal(int(os.Stdin.Fd())) {
				return errors.New("refusing to delete without --yes on an interactive terminal")
			}
			s, err := newStore(false)
			if err != nil {
				return err
			}
			var deleted *task.Task
			var board string
			before, after, err := s.MutateTracked(func(f *task.File) error {
				deleted, board, err = store.Delete(f, args[0])
				return err
			})
			if err != nil {
				return err
			}
			skipOwnChange(s.Path, before, after)
			if flagJSON {
				return printJSON(toJSON(before, deleted, board))
			}
			fmt.Printf("deleted %s: %s\n", deleted.ID, deleted.Title)
			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm deletion")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

// newBoardsDelete is `todomd boards delete <name>`.
func newBoardsDelete() *cobra.Command {
	var force bool
	cmd := &cobra.Command{
		Use:   "delete <board>",
		Short: "Delete a board (needs --force if it still holds tasks)",
		Long: `Delete a board. An empty board goes straight away; one that still holds
tasks needs --force, because its tasks are deleted with it.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(false)
			if err != nil {
				return err
			}
			var gone *task.Board
			before, after, err := s.MutateTracked(func(f *task.File) error {
				b, err := store.DeleteBoard(f, args[0], force)
				gone = b
				return err
			})
			if err != nil {
				return err
			}
			skipOwnChange(s.Path, before, after)
			// The tasks are gone with the board; say where they can be found
			// again if this file isn't in git.
			if len(gone.Tasks) > 0 {
				if st := vcs.FileState(s.Path); !st.Recoverable() {
					fmt.Fprintf(os.Stderr, "todomd: warning: %s is %s, so those %s are not recoverable\n",
						s.Path, st, plural(len(gone.Tasks), "task"))
				}
			}
			if flagJSON {
				return printJSON(struct {
					Board string     `json:"board"`
					Tasks []taskJSON `json:"tasks"`
				}{gone.Name, boardTasksJSON(before, gone)})
			}
			if len(gone.Tasks) == 0 {
				fmt.Printf("deleted empty board %s\n", gone.Name)
			} else {
				fmt.Printf("deleted board %s with %s\n", gone.Name, plural(len(gone.Tasks), "task"))
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&force, "force", false, "delete even when the board still holds tasks")
	asFlag(cmd)
	jsonFlag(cmd)
	return cmd
}

func boardTasksJSON(f *task.File, b *task.Board) []taskJSON {
	out := []taskJSON{}
	for _, t := range b.Tasks {
		out = append(out, toJSON(f, t, b.Name))
	}
	return out
}

func newBoards() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "boards",
		Short: "List boards with task counts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := newStore(false)
			if err != nil {
				return err
			}
			f, err := s.Load()
			if err != nil {
				return err
			}
			if flagJSON {
				type boardJSON struct {
					Name  string `json:"name"`
					Count int    `json:"count"`
				}
				out := struct {
					Boards []boardJSON `json:"boards"`
				}{Boards: []boardJSON{}}
				for _, b := range f.Boards {
					out.Boards = append(out.Boards, boardJSON{b.Name, len(b.Tasks)})
				}
				return printJSON(out)
			}
			w := tabwriter.NewWriter(os.Stdout, 2, 4, 2, ' ', 0)
			for _, b := range f.Boards {
				fmt.Fprintf(w, "%s\t%d\n", b.Name, len(b.Tasks))
			}
			return w.Flush()
		},
	}
	jsonFlag(cmd)
	cmd.AddCommand(newBoardsAdd(), newBoardsRename(), newBoardsMove(), newBoardsDelete())
	return cmd
}
