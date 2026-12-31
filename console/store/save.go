package store

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

const SaveVersion = 1

// Saved files are read and written through these two. The browser wallet
// (app_browser_js.go) points them at the browser's own storage instead of a disk.
var (
	ReadStored  = os.ReadFile
	WriteStored = WriteDisk
	AddStored   = AddDisk // for the changes files (store/save_changes.go), which only the exchange and the watchtower have
)

// WriteFile saves data at path (on the disk, or in the browser wallet's storage).
func WriteFile(path string, data []byte) error { return WriteStored(path, data) }

// WriteDisk writes data next to path and then renames it into place, so a
// crash never leaves a half-written file.
func WriteDisk(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// AddDisk adds data to the end of the file at path. (It isn't made if it's
// missing: then something is wrong with it.)
func AddDisk(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}

// SetAside renames an old save file (or folder) out of the way instead of
// deleting it, for -fresh.
func SetAside(path string) (string, error) {
	if _, err := os.Stat(path); err != nil {
		return "", nil
	}
	to := path + ".old-" + time.Now().Format("20060102-150405")
	if err := os.Rename(path, to); err != nil {
		return "", err
	}
	if _, err := os.Stat(ChangesFile(path)); err == nil {
		return to, os.Rename(ChangesFile(path), ChangesFile(to))
	}
	return to, nil
}

// DataDir is where the separate programs keep their files by default.
func DataDir() string {
	if h, err := os.UserHomeDir(); err == nil {
		return filepath.Join(h, "castlekeep-data")
	}
	return "castlekeep-data"
}

// StartFile loads a program's saved file (after moving it aside for -fresh).
// It stops the program with a plain message if the file can't be used.
func StartFile(path string, fresh bool, load func(string) (bool, error)) bool {
	if fresh {
		if old, err := SetAside(path); err != nil {
			fmt.Println("Couldn't move the old file aside:", err)
			os.Exit(1)
		} else if old != "" {
			fmt.Println("Started fresh. The old file is now", old)
		}
	}
	loaded, err := load(path)
	if err != nil {
		fmt.Println("Couldn't load the saved data:", err)
		os.Exit(1)
	}
	if loaded {
		fmt.Println("Carrying on from", path)
	}
	return loaded
}
