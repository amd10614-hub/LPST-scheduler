package main

import (
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 找出資料夾裡檔名含機台碼的 PDF（吋表）
func findPdfs(dir, eq string) ([]string, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("找不到資料夾「%s」，請確認 S: 磁碟有連上，或到設定重新指定", dir)
	}
	key := strings.ToUpper(strings.TrimSpace(eq))
	var out []string
	deadline := time.Now().Add(25 * time.Second)
	filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if time.Now().After(deadline) || len(out) >= 20 {
			return filepath.SkipAll
		}
		if !d.IsDir() && strings.EqualFold(filepath.Ext(p), ".pdf") && strings.Contains(strings.ToUpper(d.Name()), key) {
			out = append(out, p)
		}
		return nil
	})
	return out, nil
}

func handleCopyPdf(w http.ResponseWriter, r *http.Request) {
	mu.Lock()
	dir := strings.TrimSpace(proj.Config.PdfDir)
	mu.Unlock()
	eq := strings.TrimSpace(r.URL.Query().Get("eq"))
	if eq == "" {
		jsonOut(w, map[string]interface{}{"error": "沒有機台碼"})
		return
	}
	if dir == "" {
		jsonOut(w, map[string]interface{}{"error": "NODIR"})
		return
	}
	files, err := findPdfs(dir, eq)
	if err != nil {
		jsonOut(w, map[string]interface{}{"error": err.Error()})
		return
	}
	if len(files) == 0 {
		jsonOut(w, map[string]interface{}{"error": "資料夾裡找不到檔名含 " + eq + " 的 PDF"})
		return
	}
	if err := copyFilesToClipboard(files); err != nil {
		jsonOut(w, map[string]interface{}{"error": err.Error(), "files": baseNames(files)})
		return
	}
	jsonOut(w, map[string]interface{}{"ok": true, "files": baseNames(files)})
}

func baseNames(f []string) []string {
	o := []string{}
	for _, x := range f {
		o = append(o, filepath.Base(x))
	}
	return o
}
