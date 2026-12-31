//go:build windows

package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
)

// 把檔案放進剪貼簿（跟在檔案總管按 Ctrl+C 一樣，可以直接貼到資料夾或郵件）
func copyFilesToClipboard(files []string) error {
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-STA", "-Command",
		`$p = $env:SCHED_PDFS -split "\|"; Set-Clipboard -LiteralPath $p`)
	cmd.Env = append(os.Environ(), "SCHED_PDFS="+strings.Join(files, "|"))
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("複製到剪貼簿失敗：%v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}
