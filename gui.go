package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"time"

	_ "embed"
)

//go:embed static/index.html
var indexHTML []byte

type uiFile struct {
	Path     string    `json:"path"`
	Size     int64     `json:"size"`
	Mtime    time.Time `json:"mtime"`
	Original bool      `json:"original"`
	Trashed  bool      `json:"trashed"`
}

type uiGroup struct {
	ID       int      `json:"id"`
	Hash     string   `json:"hash"`
	Size     int64    `json:"size"`
	Files    []uiFile `json:"files"`
	Resolved bool     `json:"resolved"`
}

type guiStats struct {
	Scanned    int   `json:"scanned"`
	TotalBytes int64 `json:"totalBytes"`
	Candidates int   `json:"candidates"`
	Groups     int   `json:"groups"`
	Dups       int   `json:"dups"`
	Reclaim    int64 `json:"reclaim"`
	Errors     int   `json:"errors"`
	Skipped    int   `json:"skipped"`
}

type guiState struct {
	mu         sync.Mutex
	root       string
	status     string
	label      string
	files      int64
	total      int
	bytes      int64
	errText    string
	groups     []uiGroup
	allowed    map[string]bool
	trashing   map[string]bool
	stats      guiStats
	reportPath string

	outPath   string
	allFiles  bool
	minSize   int64
	workers   int
	similar   bool
	threshold int
	decodeSem chan struct{}
}

func runGUI(root, addr, outPath string, allFiles bool, minSize int64, workers int, similar bool, threshold int) error {
	st := &guiState{
		root:      root,
		status:    "idle",
		allowed:   map[string]bool{},
		trashing:  map[string]bool{},
		decodeSem: make(chan struct{}, 4),
		outPath:   outPath,
		allFiles:  allFiles,
		minSize:   minSize,
		workers:   workers,
		similar:   similar,
		threshold: threshold,
	}
	progressHook = func(label string, files, bytes int64, total int) {
		st.mu.Lock()
		st.label, st.files, st.bytes, st.total = label, files, bytes, total
		st.mu.Unlock()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", st.handleIndex)
	mux.HandleFunc("/api/scan", st.handleScan)
	mux.HandleFunc("/api/status", st.handleStatus)
	mux.HandleFunc("/api/groups", st.handleGroups)
	mux.HandleFunc("/api/image", st.handleImage)
	mux.HandleFunc("/api/trash", st.handleTrash)
	mux.HandleFunc("/api/trash-all", st.handleTrashAll)
	mux.HandleFunc("/api/reveal", st.handleReveal)
	mux.HandleFunc("/api/report", st.handleReport)

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	url := "http://" + ln.Addr().String() + "/"
	fmt.Println("Веб-интерфейс:", url)
	fmt.Println("Остановка: Ctrl+C")
	if os.Getenv("DUP_NO_BROWSER") == "" {
		openBrowser(url)
	}
	srv := &http.Server{Handler: mux}
	return srv.Serve(ln)
}

func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func revealInFileManager(path string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", "-R", path)
	case "windows":
		cmd = exec.Command("explorer", "/select,"+path)
	default:
		cmd = exec.Command("xdg-open", filepath.Dir(path))
	}
	return cmd.Start()
}

func (st *guiState) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(indexHTML)
}

type scanReq struct {
	Root      string `json:"root"`
	All       *bool  `json:"all"`
	Similar   *bool  `json:"similar"`
	Threshold *int   `json:"threshold"`
}

func (st *guiState) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	var req scanReq
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "некорректный запрос", http.StatusBadRequest)
		return
	}
	root := req.Root
	if root == "" {
		st.mu.Lock()
		root = st.root
		st.mu.Unlock()
	}
	if root == "" {
		http.Error(w, "укажите каталог", http.StatusBadRequest)
		return
	}
	abs, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	info, err := os.Stat(abs)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if !info.IsDir() {
		http.Error(w, "не каталог: "+root, http.StatusBadRequest)
		return
	}
	all := st.allFiles
	if req.All != nil {
		all = *req.All
	}
	similar := st.similar
	if req.Similar != nil {
		similar = *req.Similar
	}
	threshold := st.threshold
	if req.Threshold != nil {
		threshold = *req.Threshold
	}
	if threshold < 0 || threshold > 64 {
		http.Error(w, "порог должен быть от 0 до 64", http.StatusBadRequest)
		return
	}

	st.mu.Lock()
	if st.status == "scanning" {
		st.mu.Unlock()
		http.Error(w, "сканирование уже идёт", http.StatusConflict)
		return
	}
	st.status = "scanning"
	st.root = abs
	st.label = ""
	st.errText = ""
	st.groups = nil
	st.allowed = map[string]bool{}
	st.trashing = map[string]bool{}
	st.stats = guiStats{}
	st.reportPath = ""
	st.similar = similar
	st.threshold = threshold
	st.mu.Unlock()

	go st.runScan(abs, all, similar, threshold)
	w.WriteHeader(http.StatusAccepted)
}

func (st *guiState) runScan(root string, all bool, similar bool, threshold int) {
	files, scanErrs, err := walkPhotos(root, all, st.minSize)
	if err != nil {
		st.fail(err)
		return
	}
	var totalBytes int64
	for _, fi := range files {
		totalBytes += fi.Size
	}
	var (
		groups     []DupGroup
		candidates int
		hashErrs   int
		skipped    int
	)
	hashCol := "sha256"
	if similar {
		groups, candidates, hashErrs, skipped = findSimilar(files, st.workers, threshold)
		hashCol = "phash"
	} else {
		groups, candidates, hashErrs = findDuplicates(files, st.workers)
	}

	dups, reclaim, err := writeReport(st.outPath, groups, hashCol)
	if err != nil {
		st.fail(err)
		return
	}
	reportPath, _ := filepath.Abs(st.outPath)

	ui := make([]uiGroup, 0, len(groups))
	allowed := make(map[string]bool)
	for i, g := range groups {
		orig := pickOriginal(g.Files)
		ug := uiGroup{ID: i + 1, Hash: g.Hash, Size: g.Size}
		for _, fi := range g.Files {
			ug.Files = append(ug.Files, uiFile{
				Path:     fi.Path,
				Size:     fi.Size,
				Mtime:    fi.Mtime,
				Original: fi.Path == orig.Path,
			})
			allowed[fi.Path] = true
		}
		ui = append(ui, ug)
	}

	st.mu.Lock()
	st.groups = ui
	st.allowed = allowed
	st.stats = guiStats{
		Scanned:    len(files),
		TotalBytes: totalBytes,
		Candidates: candidates,
		Groups:     len(groups),
		Dups:       dups,
		Reclaim:    reclaim,
		Errors:     scanErrs + hashErrs,
		Skipped:    skipped,
	}
	st.reportPath = reportPath
	st.status = "done"
	st.mu.Unlock()
}

func (st *guiState) fail(err error) {
	st.mu.Lock()
	st.status = "error"
	st.errText = err.Error()
	st.mu.Unlock()
}

func (st *guiState) handleStatus(w http.ResponseWriter, r *http.Request) {
	st.mu.Lock()
	resp := struct {
		Status    string    `json:"status"`
		Root      string    `json:"root"`
		Label     string    `json:"label"`
		Files     int64     `json:"files"`
		Total     int       `json:"total"`
		Bytes     int64     `json:"bytes"`
		Similar   bool      `json:"similar"`
		Threshold int       `json:"threshold"`
		Error     string    `json:"error,omitempty"`
		Report    string    `json:"report,omitempty"`
		Stats     *guiStats `json:"stats,omitempty"`
	}{
		Status:    st.status,
		Root:      st.root,
		Label:     st.label,
		Files:     st.files,
		Total:     st.total,
		Bytes:     st.bytes,
		Similar:   st.similar,
		Threshold: st.threshold,
		Error:     st.errText,
		Report:    st.reportPath,
	}
	if st.status == "done" {
		s := st.stats
		resp.Stats = &s
	}
	st.mu.Unlock()
	writeJSON(w, resp)
}

func (st *guiState) handleGroups(w http.ResponseWriter, r *http.Request) {
	st.mu.Lock()
	groups := make([]uiGroup, len(st.groups))
	copy(groups, st.groups)
	st.mu.Unlock()
	for i := range groups {
		live := 0
		for j := range groups[i].Files {
			if !groups[i].Files[j].Trashed {
				live++
			}
		}
		groups[i].Resolved = live <= 1
	}
	writeJSON(w, map[string]any{"groups": groups})
}

func (st *guiState) handleImage(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Query().Get("path")
	st.mu.Lock()
	allowed := st.allowed[path]
	st.mu.Unlock()
	if !allowed {
		http.Error(w, "путь недоступен", http.StatusForbidden)
		return
	}
	w.Header().Set("Cache-Control", "public, max-age=3600")
	width := 1200
	if s := r.URL.Query().Get("w"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n >= 0 {
			width = n
		}
	}
	if width == 0 {
		st.serveRaw(w, r, path)
		return
	}
	st.servePreview(w, r, path, width)
}

func (st *guiState) servePreview(w http.ResponseWriter, r *http.Request, path string, maxDim int) {
	st.decodeSem <- struct{}{}
	img, err := decodePreview(path)
	<-st.decodeSem
	if err != nil {
		st.serveRaw(w, r, path)
		return
	}
	w.Header().Set("Content-Type", "image/jpeg")
	jpeg.Encode(w, scaleImage(img, maxDim), &jpeg.Options{Quality: 85})
}

func decodePreview(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return decodePhoto(f, path)
}

func (st *guiState) serveRaw(w http.ResponseWriter, r *http.Request, path string) {
	f, err := os.Open(path)
	if err != nil {
		http.Error(w, err.Error(), http.StatusNotFound)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	http.ServeContent(w, r, filepath.Base(path), fi.ModTime(), f)
}

func scaleImage(src image.Image, maxDim int) image.Image {
	rb := src.Bounds()
	w, h := rb.Dx(), rb.Dy()
	if w <= 0 || h <= 0 || (w <= maxDim && h <= maxDim) {
		return src
	}
	if _, ok := src.(*image.RGBA); !ok {
		tmp := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.Draw(tmp, tmp.Bounds(), src, rb.Min, draw.Src)
		src = tmp
	}
	rgba := src.(*image.RGBA)
	s := float64(maxDim) / float64(w)
	if h > w {
		s = float64(maxDim) / float64(h)
	}
	nw := int(float64(w)*s + 0.5)
	nh := int(float64(h)*s + 0.5)
	if nw < 1 {
		nw = 1
	}
	if nh < 1 {
		nh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy0 := y * h / nh
		sy1 := (y + 1) * h / nh
		if sy1 <= sy0 {
			sy1 = sy0 + 1
		}
		if sy1 > h {
			sy1 = h
		}
		for x := 0; x < nw; x++ {
			sx0 := x * w / nw
			sx1 := (x + 1) * w / nw
			if sx1 <= sx0 {
				sx1 = sx0 + 1
			}
			if sx1 > w {
				sx1 = w
			}
			var rr, gg, bb, aa, n uint64
			for sy := sy0; sy < sy1; sy++ {
				off := sy*rgba.Stride + sx0*4
				for sx := sx0; sx < sx1; sx++ {
					rr += uint64(rgba.Pix[off])
					gg += uint64(rgba.Pix[off+1])
					bb += uint64(rgba.Pix[off+2])
					aa += uint64(rgba.Pix[off+3])
					n++
					off += 4
				}
			}
			rr, gg, bb, aa = rr/n, gg/n, bb/n, aa/n
			off := y*dst.Stride + x*4
			dst.Pix[off] = clamp255(rr + 255 - aa)
			dst.Pix[off+1] = clamp255(gg + 255 - aa)
			dst.Pix[off+2] = clamp255(bb + 255 - aa)
			dst.Pix[off+3] = 255
		}
	}
	return dst
}

func clamp255(v uint64) uint8 {
	if v > 255 {
		return 255
	}
	return uint8(v)
}

func (st *guiState) handleTrash(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "некорректный запрос", http.StatusBadRequest)
		return
	}
	st.mu.Lock()
	if !st.allowed[req.Path] {
		st.mu.Unlock()
		http.Error(w, "путь недоступен", http.StatusForbidden)
		return
	}
	busy := st.trashing[req.Path]
	if !busy {
		st.trashing[req.Path] = true
	}
	st.mu.Unlock()
	if busy {
		http.Error(w, "файл уже обрабатывается", http.StatusConflict)
		return
	}

	err := trashFile(req.Path)

	st.mu.Lock()
	delete(st.trashing, req.Path)
	if err == nil {
		for i := range st.groups {
			for j := range st.groups[i].Files {
				if st.groups[i].Files[j].Path == req.Path {
					st.groups[i].Files[j].Trashed = true
				}
			}
		}
	}
	st.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

func trashAllTargets(groups []uiGroup) []string {
	var targets []string
	for _, g := range groups {
		keeper := -1
		for i, f := range g.Files {
			if f.Original && !f.Trashed {
				keeper = i
				break
			}
		}
		if keeper < 0 {
			for i, f := range g.Files {
				if !f.Trashed {
					keeper = i
					break
				}
			}
		}
		if keeper < 0 {
			continue
		}
		for i, f := range g.Files {
			if i != keeper && !f.Trashed {
				targets = append(targets, f.Path)
			}
		}
	}
	return targets
}

func (st *guiState) handleTrashAll(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	st.mu.Lock()
	if st.similar {
		st.mu.Unlock()
		http.Error(w, "доступно только для точных дубликатов", http.StatusConflict)
		return
	}
	if st.status != "done" {
		st.mu.Unlock()
		http.Error(w, "сканирование не завершено", http.StatusConflict)
		return
	}
	var targets []string
	for _, path := range trashAllTargets(st.groups) {
		if !st.trashing[path] {
			st.trashing[path] = true
			targets = append(targets, path)
		}
	}
	st.mu.Unlock()

	trashed := 0
	var errs []string
	for _, path := range targets {
		err := trashFile(path)
		st.mu.Lock()
		delete(st.trashing, path)
		if err == nil {
			for i := range st.groups {
				for j := range st.groups[i].Files {
					if st.groups[i].Files[j].Path == path {
						st.groups[i].Files[j].Trashed = true
					}
				}
			}
		}
		st.mu.Unlock()
		if err != nil {
			errs = append(errs, fmt.Sprintf("handleTrashAll: при удалении файла path='%s': %v", path, err))
			continue
		}
		trashed++
	}
	resp := map[string]any{"status": "ok", "trashed": trashed}
	if len(errs) > 0 {
		resp["errors"] = errs
	}
	writeJSON(w, resp)
}

func (st *guiState) handleReveal(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "метод не поддерживается", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		http.Error(w, "некорректный запрос", http.StatusBadRequest)
		return
	}
	st.mu.Lock()
	allowed := st.allowed[req.Path]
	st.mu.Unlock()
	if !allowed {
		http.Error(w, "путь недоступен", http.StatusForbidden)
		return
	}
	if err := revealInFileManager(req.Path); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]string{"status": "ok"})
}

func (st *guiState) handleReport(w http.ResponseWriter, r *http.Request) {
	st.mu.Lock()
	p := st.reportPath
	st.mu.Unlock()
	if p == "" {
		http.NotFound(w, r)
		return
	}
	http.ServeFile(w, r, p)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(v)
}
