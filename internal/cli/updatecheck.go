package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/walm/todomd/internal/changes"
	"github.com/walm/todomd/internal/selfupdate"
)

// People hear about a new release from the TUI and --help. Agents hear about
// it from an update_available event, and about a stale skill after an upgrade.

const refreshCacheFlag = "refresh-cache"

// refreshCommand is the process that looks up the latest release; tests
// replace it.
var refreshCommand = func() (*exec.Cmd, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	return exec.Command(exe, "upgrade", "--"+refreshCacheFlag), nil
}

// startUpdateCheck refreshes a stale release cache without waiting for the
// answer. It takes a separate process: 'changes' is done long before GitHub
// replies, and a goroutine would die with it. Failures are silent.
func startUpdateCheck(current string) {
	if !selfupdate.ClaimRefresh(current, time.Now()) {
		return
	}
	cmd, err := refreshCommand()
	if err != nil {
		return
	}
	// No streams, so nobody reading our output waits for the child; its own
	// session, so a signal to our process group doesn't reach it.
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, nil, nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if cmd.Start() != nil {
		return
	}
	go func() { _ = cmd.Wait() }() // reap it if we're still around
}

// refreshUpdateCache is the background process's whole job.
func refreshUpdateCache(ctx context.Context, client *selfupdate.Client, current string) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	selfupdate.RefreshCacheFrom(ctx, client, current, time.Now())
}

// withUpdateEvent appends update_available when it is due.
func withUpdateEvent(evs []eventJSON) []eventJSON {
	current := resolveVersion()
	if latest, ok := selfupdate.ClaimNotice(current, time.Now()); ok {
		evs = append(evs, eventJSON{Type: changes.UpdateAvailable, Current: current, Latest: latest})
	}
	return evs
}

// printSkillHint says how to refresh each installed skill that differs from
// the one in the binary at exe. After an upgrade that is the new binary, not
// the one running, so it is asked for its skill.
func printSkillHint(w io.Writer, exe string) {
	skill, err := exec.Command(exe, "skill").Output()
	if err != nil || len(skill) == 0 {
		return
	}
	for _, dir := range staleSkillDirs(string(skill)) {
		// --force: --install alone refuses to overwrite.
		cmd := "todomd skill --install --force"
		if dir != defaultSkillDir {
			cmd += fmt.Sprintf(" --dir %q", dir)
		}
		fmt.Fprintf(w, "run `%s` to refresh your agent's skill\n", cmd)
	}
}

// staleSkillDirs lists the folders holding an installed skill other than
// want: under the current folder, the board's folder and the home folder.
func staleSkillDirs(want string) []string {
	dirs := []string{defaultSkillDir}
	if s, err := newStore(false); err == nil {
		dirs = append(dirs, filepath.Join(filepath.Dir(s.Path), defaultSkillDir))
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, defaultSkillDir))
	}
	var stale []string
	var seen []os.FileInfo
next:
	for _, dir := range dirs {
		path := filepath.Join(dir, "SKILL.md")
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		for _, s := range seen {
			if os.SameFile(s, info) {
				continue next
			}
		}
		seen = append(seen, info)
		if data, err := os.ReadFile(path); err == nil && string(data) != want {
			stale = append(stale, dir)
		}
	}
	return stale
}
