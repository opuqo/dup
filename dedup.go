package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

const partialChunk = 64 * 1024

var progressHook func(label string, files, bytes int64, total int)

type DupGroup struct {
	Hash  string
	Size  int64
	Files []FileInfo
}

type counter struct {
	files int64
	bytes int64
}

func (c *counter) add(size int64) {
	atomic.AddInt64(&c.files, 1)
	atomic.AddInt64(&c.bytes, size)
}

func (c *counter) snapshot() (int64, int64) {
	return atomic.LoadInt64(&c.files), atomic.LoadInt64(&c.bytes)
}

func runProgress(label string, total int, withBytes bool, c *counter) (stop func()) {
	done := make(chan struct{})
	printLine := func(final bool) {
		if progressHook != nil {
			files, b := c.snapshot()
			progressHook(label, files, b, total)
		}
		end := "   "
		if final {
			end = "\n"
		}
		fmt.Printf("\r%s: %s%s", label, progressLine(total, withBytes, c), end)
	}
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				printLine(true)
				return
			case <-t.C:
				printLine(false)
			}
		}
	}()
	return func() { close(done) }
}

func progressLine(total int, withBytes bool, c *counter) string {
	files, bytes := c.snapshot()
	s := fmt.Sprintf("%d файлов", files)
	if total > 0 {
		s = fmt.Sprintf("%d/%d файлов", files, total)
	}
	if withBytes {
		s += fmt.Sprintf(" (%s)", humanBytes(bytes))
	}
	return s
}

func partialHash(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	n := partialChunk
	if size < int64(n) {
		n = int(size)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(f, buf); err != nil {
		return "", err
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:]), nil
}

func fullHash(path string, size int64) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

type hashFn func(path string, size int64) (string, error)

func hashPool(files []FileInfo, workers int, fn hashFn, label string) (map[string]string, int) {
	if len(files) == 0 {
		return nil, 0
	}
	var (
		mu     sync.Mutex
		hashes = make(map[string]string, len(files))
		errs   int64
		c      counter
	)
	stop := runProgress(label, len(files), true, &c)

	jobs := make(chan FileInfo, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fi := range jobs {
				sum, err := fn(fi.Path, fi.Size)
				if err != nil {
					atomic.AddInt64(&errs, 1)
					fmt.Fprintf(os.Stderr, "dup: %s: %v\n", fi.Path, err)
					continue
				}
				mu.Lock()
				hashes[fi.Path] = sum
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
	return hashes, int(errs)
}

func findDuplicates(files []FileInfo, workers int) (groups []DupGroup, candidates int, errs int) {
	bySize := make(map[int64][]FileInfo)
	for _, fi := range files {
		bySize[fi.Size] = append(bySize[fi.Size], fi)
	}
	var cand []FileInfo
	for _, g := range bySize {
		if len(g) > 1 {
			cand = append(cand, g...)
		}
	}
	candidates = len(cand)
	if candidates == 0 {
		return nil, 0, 0
	}

	hashes, hashErrs := hashPool(cand, workers, partialHash, "Частичный хеш")
	errs += hashErrs

	type key struct {
		size int64
		sum  string
	}
	partGroups := make(map[key][]FileInfo)
	for _, fi := range cand {
		if sum, ok := hashes[fi.Path]; ok {
			k := key{fi.Size, sum}
			partGroups[k] = append(partGroups[k], fi)
		}
	}

	var fullFiles []FileInfo
	for k, g := range partGroups {
		if len(g) < 2 {
			continue
		}
		if k.size <= partialChunk {
			groups = append(groups, DupGroup{Hash: k.sum, Size: k.size, Files: g})
		} else {
			fullFiles = append(fullFiles, g...)
		}
	}

	if len(fullFiles) > 0 {
		fullHashes, fullErrs := hashPool(fullFiles, workers, fullHash, "Полный хеш")
		errs += fullErrs
		byHash := make(map[string][]FileInfo)
		for _, fi := range fullFiles {
			if sum, ok := fullHashes[fi.Path]; ok {
				byHash[sum] = append(byHash[sum], fi)
			}
		}
		for sum, g := range byHash {
			if len(g) > 1 {
				groups = append(groups, DupGroup{Hash: sum, Size: g[0].Size, Files: g})
			}
		}
	}
	return groups, candidates, errs
}
