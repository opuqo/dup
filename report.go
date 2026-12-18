package main

import (
	"encoding/csv"
	"os"
	"sort"
	"strconv"
)

func pickOriginal(files []FileInfo) FileInfo {
	orig := files[0]
	for _, fi := range files[1:] {
		if fi.Mtime.Before(orig.Mtime) || (fi.Mtime.Equal(orig.Mtime) && len(fi.Path) < len(orig.Path)) {
			orig = fi
		}
	}
	return orig
}

func writeReport(path string, groups []DupGroup, hashCol string) (dups int, reclaim int64, err error) {
	for _, g := range groups {
		sort.Slice(g.Files, func(i, j int) bool { return g.Files[i].Path < g.Files[j].Path })
	}
	sort.Slice(groups, func(i, j int) bool {
		return pickOriginal(groups[i].Files).Path < pickOriginal(groups[j].Files).Path
	})

	f, err := os.Create(path)
	if err != nil {
		return 0, 0, err
	}
	w := csv.NewWriter(f)
	defer func() {
		w.Flush()
		f.Close()
	}()

	if err := w.Write([]string{"group", hashCol, "size_bytes", "original_path", "duplicate_path"}); err != nil {
		return 0, 0, err
	}
	for i, g := range groups {
		orig := pickOriginal(g.Files)
		for _, fi := range g.Files {
			if fi.Path == orig.Path {
				continue
			}
			dups++
			reclaim += fi.Size
			row := []string{
				strconv.Itoa(i + 1),
				g.Hash,
				strconv.FormatInt(g.Size, 10),
				orig.Path,
				fi.Path,
			}
			if err := w.Write(row); err != nil {
				return 0, 0, err
			}
		}
	}
	w.Flush()
	return dups, reclaim, w.Error()
}
