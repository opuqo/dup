package main

import (
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"math/bits"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/corona10/goimagehash"
	"github.com/gen2brain/h265/heic"
	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// decodePhoto декодирует изображение для перцептивного хеширования.
// HEIC/HEIF декодируются отдельным декодером, остальные форматы — image.Decode.
func decodePhoto(f *os.File, path string) (image.Image, error) {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".heic", ".heif":
		return heic.Decode(f, heic.Options{AutoRotate: true})
	}
	img, _, err := image.Decode(f)
	return img, err
}

// phashPool параллельно декодирует файлы и считает перцептивный хеш (pHash).
// Ошибки открытия считаются в errs, недекодируемые файлы — в skipped.
func phashPool(files []FileInfo, workers int) (hashes map[string]uint64, errs, skipped int) {
	if len(files) == 0 {
		return nil, 0, 0
	}
	var (
		mu       sync.Mutex
		hs       = make(map[string]uint64, len(files))
		errN     int64
		skippedN int64
		c        counter
	)
	stop := runProgress("pHash", len(files), true, &c)

	jobs := make(chan FileInfo, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fi := range jobs {
				f, err := os.Open(fi.Path)
				if err != nil {
					atomic.AddInt64(&errN, 1)
					fmt.Fprintf(os.Stderr, "dup: %s: %v\n", fi.Path, err)
					continue
				}
				img, err := decodePhoto(f, fi.Path)
				f.Close()
				if err != nil {
					atomic.AddInt64(&skippedN, 1)
					continue
				}
				ph, err := goimagehash.PerceptionHash(img)
				img = nil // освобождаем память сразу после хеширования
				if err != nil {
					atomic.AddInt64(&skippedN, 1)
					continue
				}
				mu.Lock()
				hs[fi.Path] = ph.GetHash()
				mu.Unlock()
				c.add(fi.Size)
			}
		}()
	}
	for _, fi := range files {
		jobs <- fi
	}
	close(jobs)
	wg.Wait()
	stop()
	return hs, int(errN), int(skippedN)
}

// groupSimilar объединяет индексы хешей с расстоянием Хэмминга <= threshold
// (транзитивно, через union-find) и возвращает группы размера >= 2.
func groupSimilar(hashes []uint64, threshold int) [][]int {
	parent := make([]int, len(hashes))
	for i := range parent {
		parent[i] = i
	}
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for i := 0; i < len(hashes); i++ {
		for j := i + 1; j < len(hashes); j++ {
			if bits.OnesCount64(hashes[i]^hashes[j]) <= threshold {
				ri, rj := find(i), find(j)
				if ri != rj {
					parent[rj] = ri
				}
			}
		}
	}
	byRoot := make(map[int][]int)
	for i := range hashes {
		r := find(i)
		byRoot[r] = append(byRoot[r], i)
	}
	var groups [][]int
	for _, g := range byRoot {
		if len(g) >= 2 {
			groups = append(groups, g)
		}
	}
	sort.Slice(groups, func(a, b int) bool { return groups[a][0] < groups[b][0] })
	return groups
}

func findSimilar(files []FileInfo, workers, threshold int) (groups []DupGroup, candidates int, errs int, skipped int) {
	if workers <= 0 {
		workers = runtime.NumCPU()
	}
	hashes, errs, skipped := phashPool(files, workers)
	candidates = len(hashes)
	if candidates < 2 {
		return nil, candidates, errs, skipped
	}

	var hashed []FileInfo
	for _, fi := range files {
		if _, ok := hashes[fi.Path]; ok {
			hashed = append(hashed, fi)
		}
	}
	vals := make([]uint64, len(hashed))
	for i, fi := range hashed {
		vals[i] = hashes[fi.Path]
	}

	for _, idxs := range groupSimilar(vals, threshold) {
		g := DupGroup{Files: make([]FileInfo, 0, len(idxs))}
		for _, i := range idxs {
			g.Files = append(g.Files, hashed[i])
		}
		sort.Slice(g.Files, func(i, j int) bool { return g.Files[i].Path < g.Files[j].Path })
		orig := pickOriginal(g.Files)
		g.Hash = fmt.Sprintf("p:%016x", hashes[orig.Path])
		g.Size = orig.Size
		groups = append(groups, g)
	}
	sort.Slice(groups, func(i, j int) bool {
		return pickOriginal(groups[i].Files).Path < pickOriginal(groups[j].Files).Path
	})
	return groups, candidates, errs, skipped
}
