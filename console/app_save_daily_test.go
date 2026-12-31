//go:build !js

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestDailyCopies: one copy a day of the file as it is, the newest dailyKeep
// kept, and a restart doesn't make another the same day.
func TestDailyCopies(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "exchange.json")
	var d dailyCopies
	d.copyDaily(file, time.Now(), nil, nil) // no file yet: nothing, and no crash
	if names := dailyNames(filepath.Join(dir, dailyDir), "exchange"); len(names) != 0 {
		t.Fatalf("copied a missing file: %v", names)
	}
	d = dailyCopies{}
	day0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ {
		now := day0.Add(time.Duration(i) * 25 * time.Hour)
		if err := os.WriteFile(file, []byte(now.Format(time.RFC3339)), 0o600); err != nil {
			t.Fatal(err)
		}
		d.copyDaily(file, now, nil, nil)
		d.copyDaily(file, now.Add(time.Hour), nil, nil) // the same day again: no second copy
	}
	names := dailyNames(filepath.Join(dir, dailyDir), "exchange")
	last := day0.Add(19 * 25 * time.Hour)
	if len(names) != dailyKeep || names[len(names)-1] != "exchange-"+last.Format("2006-01-02")+".json" {
		t.Fatalf("copies: %v", names)
	}
	data, err := os.ReadFile(filepath.Join(dir, dailyDir, names[len(names)-1]))
	if err != nil || string(data) != last.Format(time.RFC3339) {
		t.Fatalf("newest copy holds %q (%v)", data, err)
	}
	if v := d.view(file); !strings.Contains(v, names[len(names)-1]) {
		t.Fatalf("view: %s", v)
	}
	// After a restart the newest copy's time comes from the folder: no new one yet.
	var again dailyCopies
	again.copyDaily(file, time.Now(), nil, nil)
	if n := dailyNames(filepath.Join(dir, dailyDir), "exchange"); len(n) != dailyKeep || n[len(n)-1] != names[len(names)-1] {
		t.Fatalf("after a restart: %v", n)
	}
	// Other files in the folder are left alone.
	other := filepath.Join(dir, dailyDir, "watchtower-2020-01-01.json")
	if err := os.WriteFile(other, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.copyDaily(file, last.Add(48*time.Hour), nil, nil)
	if _, err := os.Stat(other); err != nil {
		t.Fatal("another program's copy went")
	}
}
