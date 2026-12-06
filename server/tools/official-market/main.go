// Explicit official-market build; no placeholder origin or keys are shipped.
//
// 两种用法（档案路径都由环境变量 ZCARD_MARKET_PROFILE 指定，缺失或校验失败即非零退出）：
//
//	go run ./tools/official-market                 # 本机架构构建 ./bin/zcard-official
//	go run ./tools/official-market -print-ldflags  # 只校验档案并输出注入用的 -X 参数，由调用方拼进自己的 go build
package main

import (
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"

	"github.com/NovaWorks/zcard-next/server/internal/platform/marketprofile"
)

const prefix = "github.com/NovaWorks/zcard-next/server/internal/platform/marketprofile."

// profileFlags 复用 marketprofile 的官方校验，返回 RequireOfficial 与 EmbeddedBase64 两条 -X 注入。
func profileFlags() (string, error) {
	marketprofile.RequireOfficial = "true"
	p, e := marketprofile.Load()
	if e != nil {
		return "", e
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return "", e
	}
	return "-X " + prefix + "RequireOfficial=true -X " + prefix + "EmbeddedBase64=" + base64.StdEncoding.EncodeToString(raw), nil
}

func main() {
	printOnly := flag.Bool("print-ldflags", false, "只校验档案并输出官方市场的 -X 注入参数，不执行构建")
	flag.Parse()
	market, e := profileFlags()
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
	if *printOnly {
		fmt.Println(market)
		return
	}
	version := os.Getenv("VERSION")
	if version == "" {
		version = "dev"
	}
	if !regexp.MustCompile(`^[a-zA-Z0-9.+_-]+$`).MatchString(version) {
		fmt.Fprintln(os.Stderr, "invalid build version")
		os.Exit(1)
	}
	flags := "-X main.Version=" + version + " " + market
	args := []string{"build", "-ldflags", flags, "-o", "./bin/zcard-official", "./cmd/zcard"}
	if os.Getenv("FULLSTACK") == "true" {
		args = append([]string{"build", "-tags", "fullstack"}, args[1:]...)
	}
	cmd := exec.Command("go", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = os.Environ()
	if e = cmd.Run(); e != nil {
		os.Exit(1)
	}
}
