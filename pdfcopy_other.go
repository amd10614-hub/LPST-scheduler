//go:build !windows

package main

import "fmt"

func copyFilesToClipboard(files []string) error {
	return fmt.Errorf("只有 Windows 版可以把檔案複製到剪貼簿")
}
