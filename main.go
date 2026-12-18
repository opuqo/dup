package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strings"
)

var errThresholdRange = errors.New("порог вне допустимого диапазона 0..64")

var valueFlags = map[string]bool{
	"out":       true,
	"workers":   true,
	"min-size":  true,
	"addr":      true,
	"threshold": true,
}

func reorderArgs(args []string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if len(a) > 1 && a[0] == '-' {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && valueFlags[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		rest = append(rest, a)
	}
	return append(flags, rest...)
}

func main() {
	var (
		outPath   = flag.String("out", "duplicates.csv", "путь к CSV-отчёту")
		workers   = flag.Int("workers", 0, "количество воркеров хеширования (0 = по числу CPU)")
		minSize   = flag.Int64("min-size", 1, "минимальный размер файла в байтах")
		allFiles  = flag.Bool("all", false, "искать среди всех файлов, а не только изображений")
		gui       = flag.Bool("gui", false, "открыть локальный веб-интерфейс: превью оригинала и дубликатов, удаление в корзину")
		addr      = flag.String("addr", "127.0.0.1:0", "адрес для веб-интерфейса (с -gui)")
		similar   = flag.Bool("similar", false, "искать почти похожие изображения (перцептивный хеш pHash)")
		threshold = flag.Int("threshold", 15, "порог расстояния Хэмминга для -similar (0..64)")
	)
	flag.Usage = usage
	if err := flag.CommandLine.Parse(reorderArgs(os.Args[1:])); err != nil {
		os.Exit(2)
	}
	if flag.NArg() > 1 {
		fatal(fmt.Errorf("лишние аргументы: %v", flag.Args()[1:]))
	}
	if *similar && (*threshold < 0 || *threshold > 64) {
		fatal(fmt.Errorf("main: при проверке threshold='%d': %w", *threshold, errThresholdRange))
	}

	w := *workers
	if w <= 0 {
		w = runtime.NumCPU()
	}

	if *gui {
		root := ""
		if flag.NArg() > 0 {
			root = flag.Arg(0)
		}
		if err := runGUI(root, *addr, *outPath, *allFiles, *minSize, w, *similar, *threshold); err != nil {
			fatal(err)
		}
		return
	}

	root := "."
	if flag.NArg() > 0 {
		root = flag.Arg(0)
	}
	st, err := os.Stat(root)
	if err != nil {
		fatal(err)
	}
	if !st.IsDir() {
		fatal(fmt.Errorf("%s: не каталог", root))
	}

	files, scanErrs, err := walkPhotos(root, *allFiles, *minSize)
	if err != nil {
		fatal(err)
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
	if *similar {
		groups, candidates, hashErrs, skipped = findSimilar(files, w, *threshold)
		hashCol = "phash"
	} else {
		groups, candidates, hashErrs = findDuplicates(files, w)
	}

	dups, reclaim, err := writeReport(*outPath, groups, hashCol)
	if err != nil {
		fatal(err)
	}

	fmt.Println("Просканировано файлов:    ", len(files), "("+humanBytes(totalBytes)+")")
	if *similar {
		fmt.Println("Захешировано файлов:      ", candidates)
	} else {
		fmt.Println("Кандидатов по размеру:    ", candidates)
	}
	fmt.Println("Групп дубликатов:         ", len(groups))
	fmt.Println("Дубликатов:               ", dups, "файлов")
	fmt.Println("Избыточный объём:         ", humanBytes(reclaim))
	if n := scanErrs + hashErrs; n > 0 {
		fmt.Println("Пропущено из-за ошибок:   ", n)
	}
	if *similar {
		fmt.Println("Пропущено (не декодируется):", skipped)
	}
	fmt.Println("Отчёт:                    ", *outPath)
}

func usage() {
	fmt.Fprintf(os.Stderr, "Использование: dup [флаги] <путь-к-каталогу>\n\n")
	fmt.Fprintf(os.Stderr, "Находит точные дубликаты изображений в дереве каталогов\n")
	fmt.Fprintf(os.Stderr, "и пишет CSV-отчёт. Оригиналом считается самый старый файл группы.\n")
	fmt.Fprintf(os.Stderr, "С флагом -gui открывается локальный веб-интерфейс: превью оригинала\n")
	fmt.Fprintf(os.Stderr, "и дубликатов рядом и удаление выбранных файлов в корзину.\n\n")
	fmt.Fprintf(os.Stderr, "Флаги:\n")
	flag.PrintDefaults()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "dup:", err)
	os.Exit(1)
}

func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
