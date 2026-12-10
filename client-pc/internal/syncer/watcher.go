package syncer

import (
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

// dirWatcher watches a tree recursively and coalesces events.
type dirWatcher struct {
	w        *fsnotify.Watcher
	root     string
	ignore   []string
	onChange func()
}

func newDirWatcher(root string, ignore []string, onChange func()) (*dirWatcher, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	dw := &dirWatcher{w: w, root: root, ignore: ignore, onChange: onChange}
	if err := dw.addTree(root); err != nil {
		w.Close()
		return nil, err
	}
	go dw.loop()
	return dw, nil
}

func (d *dirWatcher) addTree(root string) error {
	return filepath.WalkDir(root, func(p string, de os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if !de.IsDir() {
			return nil
		}
		if p != root {
			rel, relErr := filepath.Rel(d.root, p)
			if relErr == nil && ignored(d.ignore, filepath.ToSlash(rel), true) {
				return filepath.SkipDir
			}
		}
		_ = d.w.Add(p)
		return nil
	})
}

func (d *dirWatcher) loop() {
	var timer *time.Timer
	for {
		select {
		case ev, ok := <-d.w.Events:
			if !ok {
				return
			}
			if ev.Op&(fsnotify.Create|fsnotify.Write|fsnotify.Remove|fsnotify.Rename) == 0 {
				continue
			}
			if ev.Op&fsnotify.Create != 0 {
				if info, err := os.Stat(ev.Name); err == nil && info.IsDir() {
					_ = d.addTree(ev.Name)
				}
			}
			if d.onChange != nil {
				if timer != nil {
					timer.Stop()
				}
				timer = time.AfterFunc(time.Second, d.onChange)
			}
		case <-d.w.Errors:
			// Keep watching; transient errors are not fatal.
		}
	}
}

func (d *dirWatcher) Close() {
	_ = d.w.Close()
}
