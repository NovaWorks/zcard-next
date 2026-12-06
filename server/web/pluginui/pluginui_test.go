package pluginui

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"testing"
)

// 加载脚本 = 通道宿主 + 加载脚本，包进同一个闭包；沙箱属性固定为 allow-scripts allow-forms，代码里不出现 allow-same-origin。
func TestLoaderBundle(t *testing.T) {
	if !bytes.HasPrefix(LoaderJS, []byte("(function () {\n'use strict';\n")) || !bytes.HasSuffix(LoaderJS, []byte("})();\n")) {
		t.Fatal("没有包进闭包")
	}
	if !bytes.Contains(LoaderJS, []byte("function zcardBridgeHost(o)")) || !bytes.Contains(LoaderJS, []byte("zcardBridgeHost({")) {
		t.Fatal("缺少通道宿主")
	}
	if !bytes.Contains(LoaderJS, []byte(`frame.setAttribute('sandbox', 'allow-scripts allow-forms');`)) {
		t.Fatal("沙箱属性变了")
	}
	// 去掉注释后不得出现 allow-same-origin（注释里说明“不给”的话不算）。
	code := regexp.MustCompile(`(?s)/\*.*?\*/|//[^\n]*`).ReplaceAll(LoaderJS, nil)
	if bytes.Contains(code, []byte("allow-same-origin")) {
		t.Fatal("代码里出现了 allow-same-origin")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("没有 node，跳过语法检查")
	}
	file := filepath.Join(t.TempDir(), "loader.js")
	if err := writeFile(file, LoaderJS); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(node, "--check", file).CombinedOutput(); err != nil {
		t.Fatalf("语法错误: %s", out)
	}
}

func writeFile(name string, b []byte) error { return os.WriteFile(name, b, 0o600) }
