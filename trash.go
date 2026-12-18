package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

func trashFile(path string) error {
	if _, err := os.Stat(path); err != nil {
		return err
	}
	switch runtime.GOOS {
	case "darwin":
		return trashDarwin(path)
	case "windows":
		return trashWindows(path)
	default:
		return trashLinux(path)
	}
}

func trashDarwin(path string) error {
	script := "tell application \"Finder\" to delete POSIX file " + appleString(path)
	out, err := exec.Command("osascript", "-e", script).CombinedOutput()
	if err != nil {
		return fmt.Errorf("Finder: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func appleString(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	return `"` + r.Replace(s) + `"`
}

func trashWindows(path string) error {
	ps := fmt.Sprintf("Add-Type -AssemblyName Microsoft.VisualBasic; [Microsoft.VisualBasic.FileIO.FileSystem]::DeleteFile('%s','OnlyErrorDialogs','SendToRecycleBin')", strings.ReplaceAll(path, "'", "''"))
	out, err := exec.Command("powershell", "-NoProfile", "-Command", ps).CombinedOutput()
	if err != nil {
		return fmt.Errorf("powershell: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

func trashLinux(path string) error {
	tools := [][]string{{"gio", "trash"}, {"trash-put"}, {"kioclient", "move"}}
	var lastErr error
	for _, t := range tools {
		if _, err := exec.LookPath(t[0]); err != nil {
			continue
		}
		args := append(append([]string{}, t[1:]...), path)
		out, err := exec.Command(t[0], args...).CombinedOutput()
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%s: %v: %s", t[0], err, strings.TrimSpace(string(out)))
	}
	if lastErr != nil {
		return lastErr
	}
	return fmt.Errorf("не найдена утилита корзины (gio, trash-put или kioclient)")
}
