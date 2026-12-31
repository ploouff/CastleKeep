//go:build !js

package health

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"castlekeep-console/basics"
	"castlekeep-console/store"
)

// TestDailyCopyFails: a copy that can't be written, or can't be opened, is
// tried again, shown, and warned about; it used to count as made.
func TestDailyCopyFails(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "exchange.json")
	if err := os.WriteFile(file, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	var d store.DailyCopies
	bad := errors.New("it can't be read")
	d.CopyDaily(file, now, nil, func(string) error { return bad })
	if !d.Made.IsZero() || !strings.Contains(d.Err, "can't be opened") || !strings.Contains(d.View(file), "didn't work") {
		t.Fatalf("a copy that can't be opened counts: %+v", d)
	}
	ws := ComputerWarnings("exchange", dir, d.Made, d.Err, "", now)
	if len(ws) == 0 || !strings.Contains(basics.WarnTexts(ws)[len(ws)-1], "daily copy") {
		t.Fatalf("no warning: %+v", ws)
	}
	tries := 0
	good := func(string) error { tries++; return nil }
	d.CopyDaily(file, now.Add(time.Minute), nil, good)
	if tries != 0 {
		t.Fatal("tried again at once")
	}
	d.CopyDaily(file, now.Add(61*time.Minute), nil, good)
	if tries != 1 || d.Made.IsZero() || d.Err != "" {
		t.Fatalf("not tried again: %+v", d)
	}
	// They stop working for days, for a reason the program can't know.
	if ws := ComputerWarnings("exchange", dir, now.Add(-51*time.Hour), "", "", now); len(ws) == 0 || !strings.Contains(basics.WarnTexts(ws)[len(ws)-1], "old") {
		t.Fatalf("no warning about an old copy: %+v", ws)
	}
	d.CopyDaily(file, now.Add(26*time.Hour), func() ([]byte, error) { return nil, bad }, good)
	if d.Err == "" || d.Made.IsZero() {
		t.Fatalf("a file that can't be read: %+v", d)
	}
}
