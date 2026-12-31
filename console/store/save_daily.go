package store

// Daily copies of the exchange's and the watchtower's saved files (separate
// programs). Once a day each keeps a complete copy of its file, with the
// changes since it was written (store/save_changes.go) and protected with the
// same password if it has one, in a "backups" folder
// beside it, named after the file and the day (exchange-2026-12-08.json), and
// keeps the newest DailyKeep. They're on the same disk as the files, so they
// help against a damaged or wrongly changed file, not a lost server: copy the
// folder somewhere else now and then (SERVER.md says how).
//
// Each copy is read back from the disk and opened right after it's made: one
// that can't be used counts as failed, and is tried again in an hour.
//
// To go back to a copy: stop the program, put the copy in place of its file
// (same name as before, e.g. exchange.json), and start it again. (Changes
// that go with the file it replaces aren't used with it.)
//
// Test networks only. Not audited.

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	DailyKeep = 14        // copies kept per file
	DailyDir  = "backups" // beside the file
)

var dailyEvery = 24 * time.Hour

// DailyCopies is one program's daily copies of its file.
type DailyCopies struct {
	Made   time.Time // when the newest copy was made (read from the folder at first)
	retry  time.Time // after one that didn't work: not before this
	looked bool      // the folder was read
	newest string    // its name
	Err    string    // what went wrong the last time, printed once; "" = nothing
}

// CopyDaily makes today's copy of file if the newest is dailyEvery old (or
// there's none), then drops the oldest beyond DailyKeep.
// read gives the content (nil: the file as it is on the disk), and check opens
// the finished copy as a restore would (nil: only that it was written whole).
func (d *DailyCopies) CopyDaily(file string, now time.Time, read func() ([]byte, error), check func(path string) error) {
	if file == "" {
		return
	}
	dir := filepath.Join(filepath.Dir(file), DailyDir)
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	if !d.looked {
		d.looked = true
		if names := DailyNames(dir, base); len(names) > 0 {
			d.newest = names[len(names)-1]
			if fi, err := os.Stat(filepath.Join(dir, d.newest)); err == nil {
				d.Made = fi.ModTime()
			}
		}
	}
	if !d.Made.IsZero() && now.Sub(d.Made) < dailyEvery || now.Before(d.retry) {
		return
	}
	if read == nil {
		read = func() ([]byte, error) { return ReadStored(file) }
	}
	data, err := read()
	if err == nil {
		name := base + "-" + now.UTC().Format("2006-01-02") + filepath.Ext(file)
		if err = WriteFile(filepath.Join(dir, name), data); err == nil {
			err = copyGood(filepath.Join(dir, name), data, check)
		}
		if err == nil {
			d.Made, d.retry, d.newest, d.Err = now, time.Time{}, name, ""
			names := DailyNames(dir, base)
			for i := 0; i < len(names)-DailyKeep; i++ {
				os.Remove(filepath.Join(dir, names[i]))
			}
			return
		}
	}
	if msg := err.Error(); msg != d.Err {
		d.Err = msg
		fmt.Println("Couldn't make the daily copy of", filepath.Base(file)+":", msg)
	}
	d.retry = now.Add(time.Hour)
}

// copyGood reads a copy back and opens it.
func copyGood(path string, data []byte, check func(string) error) error {
	got, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(got, data) {
		return errors.New("the copy isn't what was written")
	}
	if check != nil {
		if err := check(path); err != nil {
			return fmt.Errorf("the copy can't be opened: %v", err)
		}
	}
	return nil
}

// DailyNames are the copies of base in dir, oldest first (the dates in the
// names sort that way).
func DailyNames(dir, base string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if !e.IsDir() && strings.HasPrefix(n, base+"-") && !strings.HasSuffix(n, ".tmp") {
			if _, err := time.Parse("2006-01-02", strings.TrimSuffix(strings.TrimPrefix(n, base+"-"), filepath.Ext(n))); err == nil {
				out = append(out, n)
			}
		}
	}
	sort.Strings(out)
	return out
}

// View is the admin page's line about the copies.
func (d *DailyCopies) View(file string) string {
	if file == "" {
		return ""
	}
	where := filepath.Join(filepath.Dir(file), DailyDir)
	if d.newest == "" {
		return fmt.Sprintf("No daily copy yet. They go in %s, one a day, the newest %d kept.%s", where, DailyKeep, d.trouble())
	}
	return fmt.Sprintf("Newest daily copy: %s (made %s and opened to check it), in %s. One a day; the newest %d are kept.%s",
		d.newest, d.Made.Local().Format("2 Jan 15:04"), where, DailyKeep, d.trouble())
}

func (d *DailyCopies) trouble() string {
	if d.Err == "" {
		return ""
	}
	return " The last try didn't work: " + d.Err + "."
}
