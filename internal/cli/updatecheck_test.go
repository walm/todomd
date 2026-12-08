package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/walm/todomd/internal/selfupdate"
)

const fakeAPIEnv = "TODOMD_TEST_RELEASE_API"

// asRelease makes this build look like v0.1.0 with its own state folder, and
// keeps the background lookup from running anything.
func asRelease(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv(selfupdate.NoCheckEnv, "")
	oldVersion, oldCommand := version, refreshCommand
	version = "v0.1.0"
	refreshCommand = func() (*exec.Cmd, error) { return exec.Command("true"), nil }
	t.Cleanup(func() { version, refreshCommand = oldVersion, oldCommand })
}

func eventList(t *testing.T, args ...string) []map[string]any {
	t.Helper()
	out, err := run(t, args...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	var got struct{ Events []map[string]any }
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	return got.Events
}

// age moves the record of the last event back, as if time had passed.
func age(t *testing.T, d time.Duration) {
	t.Helper()
	p := filepath.Join(os.Getenv("XDG_STATE_HOME"), "todomd", "update-check.json")
	var c map[string]any
	data, err := os.ReadFile(p)
	if err != nil || json.Unmarshal(data, &c) != nil {
		t.Fatal(err)
	}
	c["notified_at"] = time.Now().Add(-d)
	data, _ = json.Marshal(c)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestUpdateAvailableEventOncePerDay(t *testing.T) {
	asRelease(t)
	path := testFile(t)
	changesArgs := []string{"--file", path, "changes", "--json"}
	watchArgs := []string{"--file", path, "watch", "--as", "agent", "--json", "--no-wait"}

	// Nothing cached: no event.
	if evs := eventList(t, changesArgs...); len(evs) != 0 {
		t.Fatalf("without a cached release: %v", evs)
	}
	if err := selfupdate.SaveCache("v9.9.9", time.Now()); err != nil {
		t.Fatal(err)
	}

	// Human output neither shows it nor uses up the day's event.
	for _, cmd := range []string{"changes", "watch"} {
		args := []string{"--file", path, cmd}
		if cmd == "watch" {
			args = append(args, "--no-wait", "--as", "human")
		}
		stdout, stderr := runStreams(t, args...)
		if strings.Contains(stdout+stderr, "v9.9.9") {
			t.Errorf("%s without --json: %s%s", cmd, stdout, stderr)
		}
	}

	evs := eventList(t, changesArgs...)
	got, _ := json.Marshal(evs)
	if string(got) != `[{"current":"v0.1.0","latest":"v9.9.9","type":"update_available"}]` {
		t.Fatalf("events = %s", got)
	}
	// Not again, from either command, even after the cache is refreshed.
	selfupdate.SaveCache("v9.9.10", time.Now())
	for _, args := range [][]string{changesArgs, watchArgs} {
		if evs := eventList(t, args...); len(evs) != 0 {
			t.Errorf("%v repeated it: %v", args, evs)
		}
	}
	// A day later it is due again, after the card events.
	age(t, 25*time.Hour)
	eventList(t, watchArgs...) // starts the cursor, and takes the event
	age(t, 25*time.Hour)
	addOne(t, path, "new card")
	evs = eventList(t, watchArgs...)
	if len(evs) != 2 || evs[0]["type"] != "task_added" || evs[0]["task"] == "" || evs[1]["type"] != "update_available" {
		t.Errorf("events = %v", evs)
	}
}

func TestUpdateAvailableEventWhenDisabled(t *testing.T) {
	for name, disable := range map[string]func(*testing.T){
		"env":       func(t *testing.T) { t.Setenv(selfupdate.NoCheckEnv, "1") },
		"dev build": func(*testing.T) { version = "dev" },
		"up to date": func(*testing.T) {
			version = "v9.9.9"
		},
	} {
		t.Run(name, func(t *testing.T) {
			asRelease(t)
			disable(t)
			path := testFile(t)
			selfupdate.SaveCache("v9.9.9", time.Now().Add(-48*time.Hour))
			started := false
			refreshCommand = func() (*exec.Cmd, error) { started = true; return exec.Command("true"), nil }
			for _, cmd := range []string{"changes", "watch"} {
				args := []string{"--file", path, cmd, "--json"}
				if cmd == "watch" {
					args = append(args, "--no-wait")
				}
				if evs := eventList(t, args...); len(evs) != 0 {
					t.Errorf("%s: %v", cmd, evs)
				}
			}
			// "up to date" still looks, in case something newer is out.
			if started != (name == "up to date") {
				t.Errorf("lookup started = %v", started)
			}
		})
	}
}

// Run as a child by TestUpdateLookupNeverBlocks: the background process, with
// a client pointed at the test's fake GitHub.
func TestRefreshHelperProcess(t *testing.T) {
	url := os.Getenv(fakeAPIEnv)
	if url == "" {
		t.Skip("helper process")
	}
	client := selfupdate.NewClient()
	client.APIURL = url
	refreshUpdateCache(context.Background(), client, "v0.1.0")
}

func TestUpdateLookupNeverBlocks(t *testing.T) {
	asRelease(t)
	asked, release := make(chan struct{}, 10), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-release
		w.Write([]byte(`{"tag_name":"v9.9.9"}`))
	}))
	defer srv.Close()
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	refreshCommand = func() (*exec.Cmd, error) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRefreshHelperProcess$")
		cmd.Env = append(os.Environ(), fakeAPIEnv+"="+srv.URL)
		return cmd, nil
	}
	path := testFile(t)
	args := []string{"--file", path, "changes", "--json"}

	start := time.Now()
	if evs := eventList(t, args...); len(evs) != 0 {
		t.Fatalf("events before the answer: %v", evs)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("changes waited %v for the lookup", d)
	}
	select {
	case <-asked:
	case <-time.After(10 * time.Second):
		t.Fatal("no lookup was started")
	}
	// While one is in flight, further calls start no more.
	eventList(t, args...)
	close(release)
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if latest, _, ok := selfupdate.LoadCache(); ok && latest == "v9.9.9" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the lookup never reached the cache")
		}
	}
	if len(asked) != 0 {
		t.Error("more than one lookup")
	}
	if evs := eventList(t, args...); len(evs) != 1 || evs[0]["latest"] != "v9.9.9" {
		t.Errorf("events = %v", evs)
	}
}

func TestSkillHint(t *testing.T) {
	home, project := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TODOMD_FILE", "")
	flagFile = "" // left over from earlier runs; this test calls no command
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	sub := filepath.Join(project, "sub")
	os.MkdirAll(sub, 0o755)
	os.WriteFile(filepath.Join(project, "TODO.md"), []byte("# TODO\n"), 0o644)

	// A stand-in for the new binary: `exe skill` prints its skill.
	exe := filepath.Join(t.TempDir(), "todomd")
	os.WriteFile(exe, []byte("#!/bin/sh\n[ \"$1\" = skill ] && echo new skill\n"), 0o755)
	hint := func() string {
		var b bytes.Buffer
		printSkillHint(&b, exe)
		return b.String()
	}
	install := func(root, text string) {
		dir := filepath.Join(root, defaultSkillDir)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(text), 0o644)
	}

	t.Chdir(project)
	if got := hint(); got != "" {
		t.Errorf("nothing installed: %q", got)
	}
	install(project, "new skill\n")
	if got := hint(); got != "" {
		t.Errorf("up to date: %q", got)
	}
	install(project, "old skill\n")
	want := "run `todomd skill --install --force` to refresh your agent's skill\n"
	if got := hint(); got != want {
		t.Errorf("here: %q", got)
	}
	// From a subfolder the project's skill is found by way of TODO.md, and
	// the home one too.
	install(home, "old skill\n")
	t.Chdir(sub)
	got := hint()
	if strings.Count(got, "--dir ") != 2 || !strings.Contains(got, home) {
		t.Errorf("from a subfolder: %q", got)
	}
}
