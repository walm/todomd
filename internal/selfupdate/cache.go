package selfupdate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"

	"github.com/walm/todomd/internal/statedir"
)

// CheckInterval is how long a recorded check stays fresh, and the shortest
// time between two update_available events. Once a day is plenty.
const CheckInterval = 24 * time.Hour

// retryInterval spaces out background lookups that haven't succeeded
// (offline, rate-limited), so frequent commands don't each start one.
const retryInterval = time.Hour

// NoCheckEnv disables the background check and the notice entirely.
const NoCheckEnv = "TODOMD_NO_UPDATE_CHECK"

type cacheFile struct {
	Latest      string    `json:"latest"`
	CheckedAt   time.Time `json:"checked_at"`
	AttemptedAt time.Time `json:"attempted_at,omitzero"` // a background lookup was started
	NotifiedAt  time.Time `json:"notified_at,omitzero"`  // update_available was emitted
}

func cachePath() (string, error) {
	dir, err := statedir.Global()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "update-check.json"), nil
}

// Disabled reports whether update checking is switched off, either by the
// user or because this build has no version to compare against.
func Disabled(current string) bool {
	return os.Getenv(NoCheckEnv) != "" || !IsRelease(current)
}

func readCache(p string) (c cacheFile) {
	data, err := os.ReadFile(p)
	if err != nil || json.Unmarshal(data, &c) != nil {
		return cacheFile{}
	}
	return c
}

// updateCache changes the cache under a lock, so that processes running side
// by side (agents sharing a board all wake at once) don't both claim the same
// thing or drop each other's fields. fn returns false to write nothing.
func updateCache(fn func(*cacheFile) bool) error {
	p, err := cachePath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	lock, err := os.OpenFile(p+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer lock.Close() // closing releases the flock
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return err
	}
	c := readCache(p)
	if !fn(&c) {
		return nil
	}
	data, err := json.Marshal(c)
	if err != nil {
		return err
	}
	// Renamed into place: readers don't take the lock.
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// LoadCache returns the last recorded latest version and when it was recorded.
// A missing or unreadable cache is not an error: it just isn't fresh.
func LoadCache() (latest string, checkedAt time.Time, ok bool) {
	p, err := cachePath()
	if err != nil {
		return "", time.Time{}, false
	}
	c := readCache(p)
	if c.Latest == "" {
		return "", time.Time{}, false
	}
	return c.Latest, c.CheckedAt, true
}

// SaveCache records the latest known version and the time of the check.
func SaveCache(latest string, now time.Time) error {
	return updateCache(func(c *cacheFile) bool {
		c.Latest, c.CheckedAt = latest, now
		return true
	})
}

// ClaimRefresh reports whether the caller should look up the latest release
// now: the cached answer is stale and nobody has just tried.
func ClaimRefresh(current string, now time.Time) (claimed bool) {
	if Disabled(current) {
		return false
	}
	err := updateCache(func(c *cacheFile) bool {
		stale := c.Latest == "" || now.Sub(c.CheckedAt) >= CheckInterval
		claimed = stale && now.Sub(c.AttemptedAt) >= retryInterval
		if claimed {
			c.AttemptedAt = now
		}
		return claimed
	})
	return claimed && err == nil
}

// ClaimNotice returns the newer release to announce to an agent, at most once
// per CheckInterval on this machine. It reads only the cache, never the
// network.
func ClaimNotice(current string, now time.Time) (latest string, ok bool) {
	if Disabled(current) {
		return "", false
	}
	// Most calls have nothing to say; find that out without writing anything.
	if l, _, cached := LoadCache(); !cached || !Newer(current, l) {
		return "", false
	}
	err := updateCache(func(c *cacheFile) bool {
		ok = Newer(current, c.Latest) && now.Sub(c.NotifiedAt) >= CheckInterval
		if ok {
			latest, c.NotifiedAt = c.Latest, now
		}
		return ok
	})
	if err != nil {
		return "", false // unrecorded, it would repeat on every call
	}
	return latest, ok
}

// Notice returns the upgrade hint to show a human, or "" when there is
// nothing to say. It reads only the cache — never the network — so it is safe
// on latency-sensitive paths like --help.
func Notice(current string) string {
	if Disabled(current) {
		return ""
	}
	latest, _, ok := LoadCache()
	if !ok || !Newer(current, latest) {
		return ""
	}
	return "todomd " + latest + " is available (you have " + current + ") — run: todomd upgrade"
}

// RefreshCache looks up the latest release and records it, but only if the
// cached answer has gone stale. Callers run this off the critical path.
func RefreshCache(ctx context.Context, current string, now time.Time) {
	RefreshCacheFrom(ctx, NewClient(), current, now)
}

// RefreshCacheFrom is RefreshCache asking client.
func RefreshCacheFrom(ctx context.Context, client *Client, current string, now time.Time) {
	if Disabled(current) {
		return
	}
	if _, checkedAt, ok := LoadCache(); ok && now.Sub(checkedAt) < CheckInterval {
		return
	}
	latest, err := client.Latest(ctx)
	if err != nil {
		return // offline, rate-limited, whatever: the notice simply waits
	}
	_ = SaveCache(latest, now)
}
