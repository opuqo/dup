package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type FileInfo struct {
	Path  string
	Size  int64
	Mtime time.Time
}

var photoExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".bmp": true,
	".tif": true, ".tiff": true, ".webp": true, ".svg": true,
	".heic": true, ".heif": true, ".avif": true,
	".cr2": true, ".cr3": true, ".nef": true, ".arw": true, ".dng": true,
	".orf": true, ".rw2": true, ".raf": true, ".pef": true, ".srw": true,
	".3fr": true, ".erf": true, ".kdc": true, ".dcr": true, ".mef": true,
	".mrw": true, ".x3f": true,
}

func walkPhotos(root string, allFiles bool, minSize int64) ([]FileInfo, int, error) {
	var (
		files []FileInfo
		errs  int
	)
	c := &counter{}
	stop := runProgress("Сканирование", 0, false, c)

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			errs++
			fmt.Fprintf(os.Stderr, "dup: %s: %v\n", path, err)
			if d != nil && d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Type() != 0 {
			return nil
		}
		if !allFiles && !photoExts[strings.ToLower(filepath.Ext(path))] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			errs++
			fmt.Fprintf(os.Stderr, "dup: %s: %v\n", path, err)
			return nil
		}
		if info.Size() < minSize {
			return nil
		}
		files = append(files, FileInfo{Path: path, Size: info.Size(), Mtime: info.ModTime()})
		c.add(0)
		return nil
	})

	stop()
	if err != nil {
		return nil, errs, err
	}
	return files, errs, nil
}
