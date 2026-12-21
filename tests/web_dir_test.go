package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/config"
	"build-to-deploy/internal/webbundle"
)

func TestConfigWebUploadMode(t *testing.T) {
	a := validApp()
	a.Type = config.TypeWeb
	a.WebDistDir = "dist"
	for _, mode := range []string{"", config.WebUploadModeArchive, config.WebUploadModeDir} {
		a.WebUploadMode = mode
		if err := config.ValidateApp(a); err != nil {
			t.Fatalf("合法 frontend uploadMode %q 不应报错: %v", mode, err)
		}
	}
	a.WebUploadMode = "bad"
	if err := config.ValidateApp(a); err == nil || !strings.Contains(err.Error(), "上传方式") {
		t.Fatalf("非法前端上传方式应报错: %v", err)
	}
}

func TestWebBundleValidateDirAndCommands(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "assets", "app.js"), []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}

	count, size, digest, err := webbundle.ValidateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || size != int64(len("hello")+len("console.log(1)")) || len(digest) != 64 {
		t.Fatalf("目录摘要不符合预期: count=%d size=%d digest=%s", count, size, digest)
	}

	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, changed, err := webbundle.ValidateDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if changed == digest {
		t.Fatal("目录内容变化后摘要必须变化")
	}

	cmd, err := webbundle.SyncDirCommand("/data/packages/demo/dist", "/data/build/demo", "web-dist")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"rm -rf '/data/build/demo/web-dist'",
		"mkdir -p '/data/build/demo/web-dist'",
		"cp -a '/data/packages/demo/dist/.' '/data/build/demo/web-dist/'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("目录同步命令缺少 %q: %s", want, cmd)
		}
	}
	if got := webbundle.DirDigestCommand("/data/packages/demo/dist"); !strings.Contains(got, "find . -type f -print0") ||
		!strings.Contains(got, "'/data/packages/demo/dist'") {
		t.Fatalf("目录摘要命令不正确: %s", got)
	}

	if err := os.MkdirAll(filepath.Join(dir, "empty"), 0o755); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty")
	if _, _, _, err := webbundle.ValidateDir(empty); err == nil || !strings.Contains(err.Error(), "空") {
		t.Fatalf("空目录应报错: %v", err)
	}
	if err := os.Symlink(filepath.Join(dir, "index.html"), filepath.Join(dir, "link.html")); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := webbundle.ValidateDir(dir); err == nil || !strings.Contains(err.Error(), "符号链接") {
		t.Fatalf("包含符号链接的目录应报错: %v", err)
	}
}
