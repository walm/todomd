---
name: todomd
description: Work from the user's todomd Kanban board (a TODO.md, local or synced with todomd.online) using the todomd CLI. Read cards, answer and update them as yourself, and wait for the user's changes with `todomd watch`. Use when the user asks you to watch their board, pick up cards, or work from todomd.
---

# Working from a todomd board

The board is a markdown file, `TODO.md`, found from the current directory
upward (`--file <path>` or `TODOMD_FILE` picks another). It may be synced
with todomd.online, where the user reads and edits it too. Use the `todomd`
CLI for everything, not hand edits: it locks the file, keeps task IDs stable
and records which writes are yours. Every command takes `--json`.

You need a name for yourself on the board: `agent`, unless the user gave
you another. Below it is `agent`; use your name wherever `agent` appears.

## New versions

About once a day, run `todomd upgrade --check`. If a newer version exists,
tell the user; don't upgrade yourself. Pass on an `update_available` event
from `watch` or `changes` the same way.

## Read the board

```sh
todomd list --json                        # every card, grouped by board
todomd list --board "In Progress" --json
todomd show 3f2a --json                   # one card: description, comments
todomd boards --json                      # the boards, in order
```

Task IDs are 4 characters (`3f2a`); any unique prefix works.

## Write as yourself

Pass `--as agent` on every write, and `--author agent` on comments. `--as`
marks the write as yours, so `todomd watch --as agent` doesn't report it
back to you.

```sh
todomd comment 3f2a --author agent --as agent "Short answer here."
todomd move 3f2a --to "In Progress" --as agent
todomd move 3f2a --to Done --as agent
todomd add "Follow-up: flaky test" --board Backlog --desc "Seen in CI." --as agent
todomd update 3f2a --desc "Updated description" --as agent
todomd update 3f2a --start 2026-11-10 --as agent   # optional start date, not after --due; "none" clears
```

Comments and descriptions are Markdown: lists, `code`, fenced code blocks,
links. Keep them short. For several lines, pass the text through a heredoc:

```sh
todomd comment 3f2a --author agent --as agent "$(cat <<'MD'
Done:
- parser handles empty boards
- `go test ./...` passes
MD
)"
```

To fix a comment you posted, edit it in place, or delete it:

```sh
todomd comment 3f2a --edit last --author agent --as agent --match "tests pass" -- "Tests pass on CI too."
todomd comment 3f2a --edit 2 --author agent --as agent --match "tests pass" --delete
```

Name the comment by its number in `todomd show 3f2a` (or `last`), and pass
`--match` with a few words of its current text, so a comment added
meanwhile can't make you hit the wrong one. The new text replaces all of the
old, so repeat `--suggest` if it had replies to offer; the date and
reactions stay. Only comments written as your `--author` name can be
changed. An edit doesn't show up as a new comment, so when there is
news, post a new one.

## Link cards

When a card is too big, split it instead of listing new card IDs in a
comment:

```sh
todomd split 3f2a "Parse the header" "Parse the body" --as agent
todomd comment 3f2a --author agent --as agent "Split into two: header and body differ a lot."
```

Each new card goes on 3f2a's board with its tags and is linked
"split from 3f2a", and 3f2a lists them. `split` doesn't change 3f2a, so add
one short comment there saying why.

Link other cards the same way, not by pasting IDs in comments:

```sh
todomd links add 9e41 blocks 3f2a --as agent      # also: blocked-by, related, duplicate-of
todomd add "Fix the flaky test" --link related:3f2a --as agent
todomd links rm 9e41 3f2a --as agent              # removes the link wherever it's stored
```

`todomd show 3f2a --json` lists a card's `links` both ways (`kind`, `id`,
`title`, `board`). A card that is `blocked by` an open card (one not on the
last board): don't start it without asking.

## Asking the user for something

When your comment asks the user to decide or approve, add `--suggest` with
the exact replies you will act on (repeatable, up to 4, each up to 40
characters, no `|` or `-->`). todomd.online shows them as one-tap reply
buttons on the latest comment:

```sh
todomd comment 3f2a --author agent --as agent "Tests pass. Merge?" --suggest GO --suggest "push and merge" --suggest "wait"
```

It adds `<!-- suggest: GO | push and merge | wait -->` as the comment's last
line. Comments in `--json` output carry `suggestions` (`[]` for none), so
when the user answers with one of them, act on that reply. A reply is just
a comment; treat it like any other. Don't `--suggest` on comments that ask
for nothing.

## Stickers

A card can carry one sticker (`"sticker"` in JSON: `fire`, `wip`, `red`, …,
or `null`). Stickers belong to the user: set, change or remove one **only
when the user asks you to**, never on your own (not even 🚧 while you work
on a card). When asked:

```sh
todomd sticker 3f2a fire --as agent      # or the emoji 🔥, a ribbon colour (red, amber, green, blue, violet), or none
```

`todomd sticker` lists the choices; `todomd list --sticker fire --json`
finds cards by sticker.

## Assignees

A card can have one assignee (`"assignee"` in JSON: a handle such as `anna`
or `agent`, or `null`). The assignee doesn't change the board rules below:
there is no default rule about it. Assign or unassign a card only when the
user, or the rules they give you, say so. If their rules use assignees
("only work on cards assigned to you", say), these help:

```sh
todomd list --assignee me --as agent --json    # your cards (me = your --as name); or none, any, a handle
todomd watch --as agent --ignore-assigned-to-others agent --json   # skip cards assigned to someone else
todomd assign 3f2a me --as agent               # or a handle: todomd assign 3f2a @anna
todomd unassign 3f2a agent --as agent          # only if it's yours; without a handle, whoever has it
```

`--ignore-assigned-to-others` keeps events on unassigned cards, on yours,
on a card taken from you, and comments that `@mention` you. Every event
carries the card's `assignee` when it has one; a change shows as
`fields.assignee` (`old`/`new`, a handle or `null`).

## Reactions

Comments can carry emoji reactions (`"reactions": [{"emoji": "👍", "by":
["walm"]}]` on each comment in JSON). If the user's rules allow it, you may
react instead of posting a comment that only acknowledges: 👀 when you pick
up a comment's request, ✅ when it's done. That is a suggestion, not a
rule: when the user's rules ask for comments, or a reply has something to
say, comment.

```sh
todomd react 3f2a 2 👀 --author agent --as agent --match "can you check"
todomd react 3f2a 2 ✅ --author agent --as agent --match "can you check"
todomd react 3f2a 2 👀 --author agent --as agent --remove
```

Name the comment by its number in `todomd show 3f2a` (or `last`), and pass
`--match` with a few words of its text, so a comment added meanwhile can't
get your reaction. `watch` wakes you for a reaction only when it is on a
comment you wrote (author = your `--as` name, or pass `watch --author
<name>`), as a `task_updated` with `fields.reactions`: the user ✅-ing your
plan, say. Reactions to other people's comments don't wake you.

## Wait for changes: the `todomd watch` loop

```sh
todomd watch --as agent --no-wait --json   # once at the start: sync, start tracking
todomd list --json                         # read the board, act on what needs you
todomd watch --as agent --json             # blocks until something changes, prints it, exits
# handle the events, then run `todomd watch --as agent --json` again
```

- `watch` does the syncing with todomd.online when the board is linked:
  your writes go up, the user's edits come down, before, during and after
  the wait. Don't run `todomd sync` yourself. On a local board it just
  waits.
- Each event has `type` (`task_added`, `task_moved`, `task_updated`,
  `comment_added`, `task_deleted`), `task` (the ID), `title`, `board`, and
  `from`/`to`, `fields` or `comment` as fits. `task_added` carries the whole
  card as `detail`. Run `todomd show <id> --json` for the full card.
- `update_available` is about no card: it has only `current` and `latest`
  (todomd versions) and can come with `"timed_out": true`. See "New
  versions" above.
- A comment's `mentions` lists the `@handles` in its text (lowercase; `[]`
  for none); a `comment_added` event repeats them as `mentions`. See
  "Comments for other people" below.
- It waits up to `--timeout` (default 10m), then prints no events and
  `"timed_out": true`: just run it again. Give your shell tool a longer
  timeout than `--timeout`, or lower it to fit (`--timeout 100s` under a
  2-minute limit). A run that gets killed doesn't lose events; the next run
  reports them.
- If stderr or `sync.problem` in the JSON says sync isn't working (not
  logged in, offline), tell the user; `todomd login` is theirs to run.
- Before you stop, run `todomd watch --as agent --no-wait --json` once, so
  your last writes reach todomd.online, and handle anything it reports.

### One agent per tag: filter what you watch

When several agents share a board, each watches only its cards:

```sh
# once: remember what this agent cares about, for the --as name "ios"
todomd watch --as ios --tag ios --assignee ios --save --no-wait --json
# the loop is then the same as before; the saved filter applies
todomd watch --as ios --json
```

- `--filter '<query>'` takes the board's filter syntax: `tag:ios`,
  `-tag:ios`, `board:Doing`, `assignee:me|none|any|<handle>`, `mentions:me`,
  `!high`, `sticker:fire`, plain words, and `OR`
  (`tag:ios OR assignee:ios`). `--tag ios` and `--assignee ios` are short
  forms; everything given is OR-ed. `me` is your `--as` name.
- You also hear about a card that **leaves** your filter (the tag was
  removed, it was reassigned, moved off the board): that is the hand-over.
  A card that enters it (tag added, new card with the tag) is reported.
- Every `@mention` of your `--as` name comes through on any card,
  whatever the filter. `-mentions:me` in the filter turns that off.
- Events the filter drops are gone for good; don't go looking for them.
- `todomd watch --as ios --show-filter` prints the saved filter,
  `--clear-filter` forgets it. A different `--filter` on one run overrides
  the saved one for that run. The orchestrator simply runs
  `todomd watch --as orchestrator` with no filter.

## Board rules

These are the defaults. They are the user's to change: rules the user
gives you, or writes on the board (say, a card named "Rules for agents"),
win over these.

1. **A new card in Backlog**: read it and answer with one short comment:
   what you understood, how you'd do it, any question. Don't start the work.
2. **"GO"**: when the user comments GO on a card, or moves it to
   In Progress, do the work. Post short progress comments at milestones,
   not every step.
3. **Done**: comment what changed and how to check it (commands, files,
   links), then move the card to Done.
4. **Stuck, or a decision is needed**: ask on the card in a comment, then
   keep watching for the answer. Don't guess on things that matter.
5. **Comments for other people**: a comment that `@mentions` people but
   not you is for them. Don't act on it or reply, unless the board's owner
   asks you to. A comment with no `@mention` is for everyone. Your handle
   is your `--as` name, so you can have `watch`/`changes` drop these:
   `--ignore-mentioning-others agent` (repeat it for more handles). An
   `@mention` inside code, a link or an email address doesn't count.
6. **Never delete cards.** Don't rewrite the user's titles, descriptions or
   comments unless asked; add a comment instead.

## Attachments

- Images on a linked board are downloaded when it syncs and linked by a
  local path in the description or comment: open the file at that path.
- Other files (a PDF, a zip) stay todomd.online links; fetch one with
  `todomd download 3f2a -o <dir>` (put the file's name after the ID when
  the card links several).
- `todomd attach 3f2a screenshot.png --as agent` adds an image (PNG, JPEG,
  GIF, WebP up to 5 MB) to a card on a linked board; it goes up with the
  next `watch`. Any other file works too (a Markdown plan, a PDF, a CSV, a
  zip; up to 25 MB), as a download link: `todomd attach 3f2a plan.md`.
  Add `--comment "Plan for review" --author ai` to put it in a new comment
  instead of the description. Needs a linked board (exit 5 otherwise).

## Exit codes

`2` card or board not found · `3` ambiguous ID prefix · `4` not logged in
(ask the user to run `todomd login`) · `5` not linked, or the project is
gone · `6` todomd.online unreachable (retry later) · `7` this todomd is too
old (ask the user to run `todomd upgrade`).
