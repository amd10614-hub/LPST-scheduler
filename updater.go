package main

import (
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// 版本標記：建置時用 -ldflags "-X main.verMark=@@VER:yyyymmddHHMM@@" 寫進 exe
var verMark = "@@VER:0@@"

var verRe = regexp.MustCompile(`@@VER:([0-9.]+)@@`)

func myVersion() string {
	m := verRe.FindStringSubmatch(verMark)
	if m == nil {
		return "0"
	}
	return m[1]
}

// 版本比較：1.10 > 1.9；回傳 a>b
func verGreater(a, b string) bool {
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(pa) || i < len(pb); i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			return x > y
		}
	}
	return false
}

const ghRepo = "amd10614-hub/LPST-scheduler"
const assetName = "SchedHelper.exe"

func updateBase() string {
	if b := os.Getenv("SCHED_UPDATE_BASE"); b != "" {
		return b
	}
	return "https://github.com/" + ghRepo
}

// 問 GitHub 最新的版本 tag（例如 v1.7）；失敗回傳空字串
func latestTag() string {
	cli := &http.Client{Timeout: 4 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := cli.Get(updateBase() + "/releases/latest")
	if err != nil {
		return ""
	}
	resp.Body.Close()
	loc := resp.Header.Get("Location")
	i := strings.LastIndex(loc, "/tag/v")
	if i < 0 {
		return ""
	}
	return loc[i+len("/tag/"):]
}

var newerTag string // 背景檢查到的較新版本（空白＝沒有）

// 檢查一次；回傳較新的 tag（沒有則空白）
func checkNewer() string {
	my := myVersion()
	if my == "0" {
		return ""
	}
	tag := latestTag()
	if tag != "" && verGreater(strings.TrimPrefix(tag, "v"), my) {
		newerTag = tag
	} else if tag != "" {
		newerTag = ""
	}
	return newerTag
}

// 開著的時候每 10 分鐘背景檢查一次
func watchUpdates() {
	for {
		time.Sleep(10 * time.Minute)
		checkNewer()
	}
}

// 到 GitHub Releases 看有沒有較新的版本；有就下載、換掉自己並重新啟動。回傳 true＝已交棒，應結束目前程式
func selfUpdate() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	os.Remove(self + ".old")
	my := myVersion()
	if my == "0" { // 開發版不更新
		return false
	}
	tag := latestTag()
	if tag == "" || !verGreater(strings.TrimPrefix(tag, "v"), my) {
		return false
	}
	dl := &http.Client{Timeout: 90 * time.Second}
	r2, err := dl.Get(updateBase() + "/releases/download/" + tag + "/" + assetName)
	if err != nil {
		return false
	}
	defer r2.Body.Close()
	if r2.StatusCode != 200 {
		return false
	}
	tmp := self + ".new"
	f, err := os.Create(tmp)
	if err != nil {
		return false
	}
	n, err := io.Copy(f, r2.Body)
	f.Close()
	if err != nil || n < 1<<20 {
		os.Remove(tmp)
		return false
	}
	// 執行中的 exe 不能覆蓋，但可以改名：先改名，再把新版放到原位置
	if os.Rename(self, self+".old") != nil {
		os.Remove(tmp)
		return false
	}
	if os.Rename(tmp, self) != nil {
		os.Rename(self+".old", self)
		os.Remove(tmp)
		return false
	}
	os.Chmod(self, 0755)
	cmd := exec.Command(self, os.Args[1:]...)
	cmd.Env = append(os.Environ(), "SCHED_RELAUNCH=1") // 新程式要等舊視窗完全關掉後再開自己的視窗
	if cmd.Start() != nil {
		os.Remove(self)
		os.Rename(self+".old", self)
		return false
	}
	return true
}
