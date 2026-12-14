# 前端静态压缩包部署实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 新增 `web` 应用类型，把 zip / tar.gz 前端压缩包上传到服务器，解压到 `buildDir/<webDistDir>` 后沿用现有 Docker 构建与部署流程。

**Architecture:** 配置层新增 `web` 类型与 `webDistDir`；新增独立包 `internal/webbundle` 负责压缩包校验（扩展名、魔数、成员路径、链接）和远程解压命令生成；流水线只在 `validate` 与 `sync` 两处按类型分支，构建、一致性确认、部署、回滚完全复用。Dockerfile 由用户维护，平台不生成。

**Tech Stack:** Go 1.22（`archive/zip`、`compress/gzip`、`archive/tar`）、原生 JS 前端、现有 `shellrun.Runner` 假执行器测试。

**Spec:** `docs/superpowers/specs/2026-12-14-frontend-static-bundle-design.md`

## Global Constraints

- 测试文件统一放在根目录 `tests/`，包内未导出逻辑通过 `*ForTest` 暴露。
- 验证命令：`go build ./... && go vet ./...`。
- 全量测试：`go test ./tests -coverpkg=./internal/... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1`，覆盖率需 ≥ 80%。
- 进入远程 shell 的变量必须白名单校验并用 `sshpool.ShellQuote` / `pipeline.shellQuote`。
- 面向用户的日志、错误使用中文。
- 不引入模拟/dry-run 分支。
- 未获用户明确要求不执行 `git commit`；每个任务以“测试通过 + 汇报”结束。

---

## 文件结构

| 文件 | 职责 |
| --- | --- |
| `internal/config/config.go` | `TypeWeb` 常量、`WebDistDir` 字段、类型与目录名校验、默认值 |
| `internal/webbundle/webbundle.go` | 压缩包格式判断、魔数/成员路径/链接校验、解压命令生成 |
| `internal/pipeline/engine.go` | `validateArtifact` 的 web 分支、`sync` 阶段的解压分支 |
| `web/static/index.html` | 类型下拉、解压目录输入框、上传提示文案 |
| `web/static/app.js` | 表单联动、字段读写、发布页提示 |
| `configs/config.example.yaml` | web 类型配置示例与注释 |
| `tests/validation_test.go` | 配置校验用例 |
| `tests/webbundle_test.go` | 压缩包校验与命令生成用例（新建） |
| `tests/pipeline_web_test.go` | web 类型发布流程集成测试（新建） |

---

### Task 1: 配置支持 web 类型与解压目录

**Files:**
- Modify: `internal/config/config.go`（`AppConfig` 约 38-64 行、`ValidateApp` 约 140 行、`normalizeApp` 约 288 行、正则定义约 125 行）
- Modify: `configs/config.example.yaml`（`type` 注释处，约 26 行）
- Test: `tests/validation_test.go`

**Interfaces:**
- Consumes: 无
- Produces:
  - `const config.TypeWeb = "web"`
  - `func (a *AppConfig) WebDistDirOrDefault() string`（空值返回 `"dist"`）
  - `AppConfig.WebDistDir string`（yaml/json 均为 `webDistDir`）

- [ ] **Step 1: 写失败测试**

在 `tests/validation_test.go` 末尾追加：

```go
// TestValidateAppWebType web 类型与解压目录白名单：目录名会被拼入远程路径
func TestValidateAppWebType(t *testing.T) {
	a := validApp()
	a.Type = config.TypeWeb
	a.WebDistDir = "dist"
	if err := config.ValidateApp(a); err != nil {
		t.Fatalf("合法的 web 配置不应报错: %v", err)
	}
	if a.WebDistDirOrDefault() != "dist" {
		t.Fatalf("WebDistDirOrDefault = %q", a.WebDistDirOrDefault())
	}

	for _, bad := range []string{"../dist", "a/b", "a b", "a;b", ".", ".."} {
		a := validApp()
		a.Type = config.TypeWeb
		a.WebDistDir = bad
		if err := config.ValidateApp(a); err == nil {
			t.Errorf("解压目录 %q 应该报错", bad)
		}
	}

	a = validApp()
	a.Type = "node"
	if err := config.ValidateApp(a); err == nil || !strings.Contains(err.Error(), "产物类型") {
		t.Fatalf("未知类型应报错, 实际: %v", err)
	}

	// 空类型视同 jar，保持旧配置兼容
	a = validApp()
	a.Type = ""
	if err := config.ValidateApp(a); err != nil {
		t.Fatalf("空类型不应报错: %v", err)
	}
}
```

在 `tests/config_test.go` 追加默认值测试：

```go
// TestConfigNormalizeWebDistDir web 类型未填解压目录时默认 dist
func TestConfigNormalizeWebDistDir(t *testing.T) {
	cfg, err := config.Load(writeCfg(t, strings.Replace(sampleCfg, `type: "jar"`, `type: "web"`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.FindApp("a1")
	if app.Type != config.TypeWeb || app.WebDistDir != "dist" {
		t.Fatalf("web 默认值不正确: type=%q webDistDir=%q", app.Type, app.WebDistDir)
	}
}
```

`tests/config_test.go` 需要新增 `strings` import。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./tests -run 'TestValidateAppWebType|TestConfigNormalizeWebDistDir' -count=1`
Expected: 编译失败，提示 `config.TypeWeb`、`WebDistDir`、`WebDistDirOrDefault` 未定义。

- [ ] **Step 3: 实现配置**

在 `internal/config/config.go` 的正则定义区追加：

```go
// WebDistDirRe 前端解压目录：只允许构建目录下的单层目录名
var WebDistDirRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// TypeWeb 前端静态压缩包类型
const TypeWeb = "web"
```

在 `AppConfig` 的 `DeployMode` 字段附近追加：

```go
	// WebDistDir web 类型的解压目录名（相对于 BuildDir），默认 dist。
	// 压缩包原样解压到这里，用户 Dockerfile 用 COPY <WebDistDir> ... 引用。
	WebDistDir string `yaml:"webDistDir" json:"webDistDir"`
```

在 `ResolveLocalArtifactPath` 等既有方法附近追加：

```go
// WebDistDirOrDefault 返回前端解压目录；未配置时使用 dist。
func (a *AppConfig) WebDistDirOrDefault() string {
	if a == nil || strings.TrimSpace(a.WebDistDir) == "" {
		return "dist"
	}
	return a.WebDistDir
}
```

在 `ValidateApp` 的 ID 校验之后、命名空间校验之前追加：

```go
	switch a.Type {
	case "", "jar", "go", "binary", TypeWeb:
	default:
		return fmt.Errorf("产物类型只能是 jar、go、binary 或 web (当前: %q)", a.Type)
	}
	if a.WebDistDir == "." || a.WebDistDir == ".." ||
		(a.WebDistDir != "" && !WebDistDirRe.MatchString(a.WebDistDir)) {
		return fmt.Errorf("前端解压目录只能是构建目录下的单层目录名，只允许字母、数字、. _ - (当前: %q)", a.WebDistDir)
	}
```

在 `normalizeApp` 开头追加：

```go
	if app.Type == "" {
		app.Type = "jar"
	}
	if app.Type == TypeWeb && strings.TrimSpace(app.WebDistDir) == "" {
		app.WebDistDir = "dist"
	}
```

在 `configs/config.example.yaml` 的 `type` 行改为：

```yaml
    type: "jar"             # jar / go / binary / web（web = 前端静态压缩包）
    # web 类型专用：压缩包原样解压到 buildDir/webDistDir，Dockerfile 里 COPY 该目录
    # webDistDir: "dist"
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./tests -run 'TestValidateAppWebType|TestConfigNormalizeWebDistDir|TestConfigValidateApp|TestValidateApp' -count=1`
Expected: PASS。

- [ ] **Step 5: 汇报**

说明改动文件与测试结果，等待下一个任务。

---

### Task 2: 新增 webbundle 包（校验与解压命令）

**Files:**
- Create: `internal/webbundle/webbundle.go`
- Test: `tests/webbundle_test.go`

**Interfaces:**
- Consumes: `sshpool.ShellQuote`
- Produces:
  - `type Kind string`，常量 `KindZip`、`KindTarGz`
  - `func KindForName(name string) (Kind, bool)`
  - `func Validate(filePath string) (Kind, int, error)`（格式、成员数）
  - `func ExtractCommand(archivePath, buildDir, distName string) (string, error)`

- [ ] **Step 1: 写失败测试**

新建 `tests/webbundle_test.go`：

```go
package tests

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/webbundle"
)

func writeZipFiles(t *testing.T, p string, files map[string]string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	for name, body := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func writeTarGzFiles(t *testing.T, p string, files map[string]string) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, body := range files {
		h := &tar.Header{Name: name, Mode: 0o644, Size: int64(len(body))}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWebBundleValidateAndCommand(t *testing.T) {
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "site.zip")
	writeZipFiles(t, zipPath, map[string]string{"index.html": "<html></html>", "assets/app.js": "js"})
	kind, count, err := webbundle.Validate(zipPath)
	if err != nil || kind != webbundle.KindZip || count != 2 {
		t.Fatalf("zip 校验失败: kind=%v count=%d err=%v", kind, count, err)
	}

	tgzPath := filepath.Join(dir, "site.tar.gz")
	writeTarGzFiles(t, tgzPath, map[string]string{"index.html": "<html></html>"})
	kind, count, err = webbundle.Validate(tgzPath)
	if err != nil || kind != webbundle.KindTarGz || count != 1 {
		t.Fatalf("tar.gz 校验失败: kind=%v count=%d err=%v", kind, count, err)
	}

	cmd, err := webbundle.ExtractCommand(zipPath, "/data/build/demo", "web-dist")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"rm -rf '/data/build/demo/web-dist'",
		"mkdir -p '/data/build/demo/web-dist'",
		"unzip -o -q '" + zipPath + "' -d '/data/build/demo/web-dist'",
	} {
		if !strings.Contains(cmd, want) {
			t.Fatalf("解压命令缺少 %q:\n%s", want, cmd)
		}
	}

	cmd, err = webbundle.ExtractCommand(tgzPath, "/data/build/demo", "dist")
	if err != nil || !strings.Contains(cmd, "tar -xzf") || !strings.Contains(cmd, "--no-same-owner") {
		t.Fatalf("tar 解压命令不正确: %s %v", cmd, err)
	}
}

func TestWebBundleRejectsBadArchives(t *testing.T) {
	dir := t.TempDir()

	// 扩展名不在白名单
	bad := filepath.Join(dir, "site.rar")
	os.WriteFile(bad, []byte("PK\x03\x04xxxx"), 0o644)
	if _, _, err := webbundle.Validate(bad); err == nil || !strings.Contains(err.Error(), ".zip") {
		t.Fatalf("不支持的扩展名应报错: %v", err)
	}

	// 扩展名是 zip，内容不是
	fake := filepath.Join(dir, "fake.zip")
	os.WriteFile(fake, []byte("not a zip file"), 0o644)
	if _, _, err := webbundle.Validate(fake); err == nil || !strings.Contains(err.Error(), "魔数") {
		t.Fatalf("伪造 zip 应报错: %v", err)
	}

	// 目录穿越
	traversal := filepath.Join(dir, "traversal.zip")
	writeZipFiles(t, traversal, map[string]string{"../evil.txt": "x"})
	if _, _, err := webbundle.Validate(traversal); err == nil || !strings.Contains(err.Error(), "非法路径") {
		t.Fatalf("目录穿越应报错: %v", err)
	}

	// 绝对路径
	absolute := filepath.Join(dir, "absolute.tar.gz")
	writeTarGzFiles(t, absolute, map[string]string{"/etc/passwd": "x"})
	if _, _, err := webbundle.Validate(absolute); err == nil || !strings.Contains(err.Error(), "非法路径") {
		t.Fatalf("绝对路径应报错: %v", err)
	}

	// 空压缩包
	empty := filepath.Join(dir, "empty.zip")
	writeZipFiles(t, empty, map[string]string{})
	if _, _, err := webbundle.Validate(empty); err == nil || !strings.Contains(err.Error(), "空") {
		t.Fatalf("空压缩包应报错: %v", err)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./tests -run TestWebBundle -count=1`
Expected: 编译失败，`build-to-deploy/internal/webbundle` 不存在。

- [ ] **Step 3: 实现 webbundle**

新建 `internal/webbundle/webbundle.go`：

```go
// Package webbundle 校验前端静态压缩包并生成远程解压命令。
// 压缩包来自用户上传，解压前必须先确认格式与成员路径，避免写出构建目录。
package webbundle

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"

	"build-to-deploy/internal/sshpool"
)

// Kind 压缩格式
type Kind string

const (
	KindZip   Kind = "zip"
	KindTarGz Kind = "tar.gz"
)

// KindForName 按扩展名判断压缩格式（不区分大小写）。
func KindForName(name string) (Kind, bool) {
	lower := strings.ToLower(name)
	switch {
	case strings.HasSuffix(lower, ".zip"):
		return KindZip, true
	case strings.HasSuffix(lower, ".tar.gz"), strings.HasSuffix(lower, ".tgz"):
		return KindTarGz, true
	}
	return "", false
}

// Validate 校验扩展名、魔数与成员路径，返回格式和成员数量。
func Validate(filePath string) (Kind, int, error) {
	kind, ok := KindForName(filePath)
	if !ok {
		return "", 0, fmt.Errorf("前端产物必须是 .zip、.tar.gz 或 .tgz 压缩包 (当前: %s)", path.Base(filePath))
	}
	if err := checkMagic(filePath, kind); err != nil {
		return "", 0, err
	}

	var names []string
	var err error
	switch kind {
	case KindZip:
		names, err = zipNames(filePath)
	case KindTarGz:
		names, err = tarGzNames(filePath)
	}
	if err != nil {
		return "", 0, err
	}
	if len(names) == 0 {
		return "", 0, errors.New("压缩包是空的，没有可部署的文件")
	}
	for _, n := range names {
		if !safeMemberName(n) {
			return "", 0, fmt.Errorf("压缩包包含非法路径 %q：不允许绝对路径或 ..", n)
		}
	}
	return kind, len(names), nil
}

func checkMagic(filePath string, kind Kind) error {
	f, err := os.Open(filePath)
	if err != nil {
		return fmt.Errorf("无法读取压缩包: %w", err)
	}
	defer f.Close()
	head := make([]byte, 4)
	if _, err := io.ReadFull(f, head); err != nil {
		return errors.New("压缩包文件为空或太小")
	}
	switch kind {
	case KindZip:
		if string(head) != "PK\x03\x04" {
			return errors.New("扩展名为 .zip，但文件不是合法的 zip（魔数不匹配），请重新打包")
		}
	case KindTarGz:
		if head[0] != 0x1f || head[1] != 0x8b {
			return errors.New("扩展名为 .tar.gz/.tgz，但文件不是 gzip 压缩包（魔数不匹配），请重新打包")
		}
	}
	return nil
}

func zipNames(filePath string) ([]string, error) {
	r, err := zip.OpenReader(filePath)
	if err != nil {
		return nil, fmt.Errorf("无法解析 zip 压缩包: %w", err)
	}
	defer r.Close()
	names := make([]string, 0, len(r.File))
	for _, f := range r.File {
		if f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("压缩包包含符号链接 %q，已拒绝", f.Name)
		}
		names = append(names, f.Name)
	}
	return names, nil
}

func tarGzNames(filePath string) ([]string, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, fmt.Errorf("无法读取压缩包: %w", err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("无法解析 tar.gz 压缩包: %w", err)
	}
	defer gz.Close()
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("无法解析 tar.gz 压缩包: %w", err)
		}
		if h.Typeflag == tar.TypeSymlink || h.Typeflag == tar.TypeLink {
			return nil, fmt.Errorf("压缩包包含链接 %q，已拒绝", h.Name)
		}
		names = append(names, h.Name)
	}
	return names, nil
}

// safeMemberName 解压成员必须是压缩包内的相对路径，反斜杠按分隔符处理以兼容 Windows 打包。
func safeMemberName(name string) bool {
	n := strings.ReplaceAll(name, "\\", "/")
	if n == "" || strings.HasPrefix(n, "/") {
		return false
	}
	if len(n) >= 2 && n[1] == ':' {
		return false // Windows 盘符绝对路径
	}
	for _, part := range strings.Split(n, "/") {
		if part == ".." {
			return false
		}
	}
	return true
}

// ExtractCommand 生成远程解压命令：只清理并重建 buildDir 下的 distName 子目录。
func ExtractCommand(archivePath, buildDir, distName string) (string, error) {
	kind, ok := KindForName(archivePath)
	if !ok {
		return "", fmt.Errorf("不支持的前端压缩包格式: %s", path.Base(archivePath))
	}
	if strings.TrimSpace(distName) == "" {
		return "", errors.New("前端解压目录不能为空")
	}
	base := strings.TrimRight(buildDir, "/")
	target := path.Join(base, distName)
	if target != base+"/"+distName {
		return "", fmt.Errorf("前端解压目录越界: %q", distName)
	}
	reset := fmt.Sprintf("rm -rf %s && mkdir -p %s", sshpool.ShellQuote(target), sshpool.ShellQuote(target))
	switch kind {
	case KindZip:
		return fmt.Sprintf("%s && unzip -o -q %s -d %s", reset, sshpool.ShellQuote(archivePath), sshpool.ShellQuote(target)), nil
	default:
		return fmt.Sprintf("%s && tar -xzf %s -C %s --no-same-owner --no-same-permissions", reset, sshpool.ShellQuote(archivePath), sshpool.ShellQuote(target)), nil
	}
}
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./tests -run TestWebBundle -count=1 -v`
Expected: PASS。

- [ ] **Step 5: 汇报**

说明新包与测试结果。

---

### Task 3: 流水线接入 web 类型

**Files:**
- Modify: `internal/pipeline/engine.go`（`validateArtifact` 约 2219 行、`sync` 阶段约 1223 行、imports）
- Test: `tests/pipeline_web_test.go`

**Interfaces:**
- Consumes: `config.TypeWeb`、`app.WebDistDirOrDefault()`、`webbundle.Validate`、`webbundle.ExtractCommand`
- Produces: 无新导出接口

- [ ] **Step 1: 写失败测试**

新建 `tests/pipeline_web_test.go`：

```go
package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/config"
	"build-to-deploy/internal/pipeline"
	"build-to-deploy/internal/store"
)

// TestPEngineWebBundlePipeline web 类型：压缩包校验、解压到 buildDir/webDistDir，再走原有构建部署
func TestPEngineWebBundlePipeline(t *testing.T) {
	eng, cfg, st, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	zipPath := filepath.Join(t.TempDir(), "site.zip")
	writeZipFiles(t, zipPath, map[string]string{
		"index.html":    "<html>ok</html>",
		"assets/app.js": "console.log(1)",
	})

	app.Type = config.TypeWeb
	app.WebDistDir = "web-dist"
	app.LocalArtifactPath = zipPath
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	// Dockerfile 由用户维护，COPY 解压目录
	if err := os.WriteFile(filepath.Join(app.BuildDir, "Dockerfile"),
		[]byte("FROM nginx:alpine\nCOPY web-dist /usr/share/nginx/html\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	fake.addRules(
		scriptRule{"docker images -q", ""},
		scriptRule{"get deployment", "app/demo:v0.9.0"},
		scriptRule{"docker image inspect", builtSum + " []"},
		scriptRule{"docker images --no-trunc", "app/demo:v0.9.0 " + onlineSum + "\n"},
	)
	fake.prependRules(
		scriptRule{"kubectl -n 'prod' get pods", onlineSum + "\n"},
		scriptRule{"xargs -r docker image inspect", onlineSum + " []"},
		scriptRule{"docker image inspect -f '{{.Id}} {{json .RepoDigests}}' 'app/demo:v0.9.0'", onlineSum + " []"},
	)

	rel, err := eng.StartDeploy(pipeline.StartRequest{AppID: app.ID, Tag: "v2.0.0", UseLocalArtifact: true})
	if err != nil {
		t.Fatal(err)
	}
	done := waitDoneStrict(t, st, rel.ID)
	log := readLogFile(t, eng, rel.ID)
	if done.Status != store.StatusSuccess {
		t.Fatalf("状态 = %s, err=%s\n%s", done.Status, done.Error, log)
	}
	if !strings.Contains(log, "前端压缩包校验通过") {
		t.Fatalf("应记录压缩包校验日志:\n%s", log)
	}
	cmds := strings.Join(fake.snapshot(), "\n")
	wantDir := filepath.ToSlash(filepath.Join(app.BuildDir, "web-dist"))
	if !strings.Contains(cmds, "rm -rf '"+wantDir+"'") ||
		!strings.Contains(cmds, "unzip -o -q") ||
		!strings.Contains(cmds, "-d '"+wantDir+"'") {
		t.Fatalf("应清理并解压到 %s:\n%s", wantDir, cmds)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./tests -run TestPEngineWebBundlePipeline -count=1 -v`
Expected: FAIL，日志中 `validate` 阶段报“不是合法的…”，或解压命令未下发。

- [ ] **Step 3: 实现流水线分支**

在 `internal/pipeline/engine.go` imports 中加入：

```go
	"path"

	"build-to-deploy/internal/webbundle"
```

在 `validateArtifact` 的 `switch appType` 中，`case "go", "binary":` 之前追加：

```go
	case config.TypeWeb:
		kind, count, err := webbundle.Validate(path)
		if err != nil {
			return err
		}
		fmt.Fprintf(w, "✔ 前端压缩包校验通过（%s，共 %d 个成员）\n", kind, count)
```

注意：参数名 `path` 与 import 的 `path` 包重名。该函数签名是 `func validateArtifact(w io.Writer, appType, path string) error`，改用其他判断方式：

```go
	case config.TypeWeb:
		kind, count, err := webbundle.Validate(path)
		...
```

Go 中局部变量 `path` 会遮蔽 import 的 `path` 包，但 `validateArtifact` 内不使用 `path` 包，所以合法。`sync` 阶段使用 `path.Join` 在另一个函数里，不受影响。

在 `sync` 阶段的闭包开头、`targetName := templates.ArtifactName(...)` 之前追加：

```go
		if r.app.Type == config.TypeWeb {
			distName := r.app.WebDistDirOrDefault()
			distDir := path.Join(r.app.BuildDir, distName)
			cmd, err := webbundle.ExtractCommand(remoteArtifactPath, r.app.BuildDir, distName)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "解压前端压缩包: %s -> %s\n", remoteArtifactPath, distDir)
			return r.engine.SSH.RunCommand(r.ctx, r.srv, cmd, w)
		}
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./tests -run TestPEngineWebBundlePipeline -count=1 -v`
Expected: PASS。

- [ ] **Step 5: 回归现有流水线测试**

Run: `go test ./tests -run 'TestPEngine|TestPDocker|TestPMore' -count=1`
Expected: PASS。

- [ ] **Step 6: 汇报**

说明流水线改动与测试结果。

---

### Task 4: 前端表单与提示

**Files:**
- Modify: `web/static/index.html`（类型下拉约 589 行、服务器目录配置框约 640-670 行、上传提示约 130 行）
- Modify: `web/static/app.js`（事件绑定约 845 行、`openAppModal` 约 2633 行、`saveApp` 约 2743 行）
- Test: 浏览器预览手动验证

**Interfaces:**
- Consumes: 后端 `webDistDir` 字段
- Produces: DOM 元素 `editAppWebDistDir`、`webDistDirGroup`

- [ ] **Step 1: 修改页面结构**

`web/static/index.html` 类型下拉追加：

```html
            <option value="web">前端静态包 (zip / tar.gz)</option>
```

在“服务器目录配置”`highlight-config-box` 内、最后一行 `form-row` 之后追加：

```html
        <div class="form-group hidden" id="webDistDirGroup" style="margin-bottom:0;">
          <label>前端解压目录 (WebDistDir，仅前端静态包)</label>
          <input type="text" id="editAppWebDistDir" placeholder="如: dist 或 web-dist">
          <div class="hint">压缩包原样解压到 BuildDir/该目录，Dockerfile 里 COPY 同名目录；不同服务可以不同</div>
        </div>
```

上传提示改为：

```html
            <div class="drop-desc">支持 Jar 包、Linux Go ELF 二进制、前端 zip / tar.gz 压缩包 · 自动校验魔数与 SHA256</div>
```

- [ ] **Step 2: 增加表单联动**

在 `web/static/app.js` 的 `toggleDockerConfigBox` 函数之前追加：

```js
// 前端静态包专属字段：解压目录只在 type=web 时显示，并同步本地产物路径提示
function toggleWebDistDir() {
  const isWeb = $('editAppType').value === 'web';
  const group = $('webDistDirGroup');
  if (group) group.classList.toggle('hidden', !isWeb);

  const art = $('editAppLocalArtifactPath');
  if (art) {
    art.placeholder = isWeb
      ? '如: dist.zip 或 web-dist.tar.gz'
      : '如: target/order-service.jar 或 bin/app';
  }

  const cmd = $('editAppBuildCmd');
  if (cmd && isWeb && !cmd.value.trim()) {
    cmd.value = 'cd {{.BuildDir}} && docker build -t {{.Image}}:{{.Tag}} .';
  }
}
```

在事件绑定区（`editAppDeployMode` 绑定旁）追加：

```js
  if ($('editAppType')) $('editAppType').addEventListener('change', toggleWebDistDir);
```

在 `openAppModal` 中 `editAppType` 赋值之后追加：

```js
  $('editAppWebDistDir').value = app ? (app.webDistDir || 'dist') : 'dist';
```

在 `openAppModal` 末尾 `toggleDockerConfigBox();` 之后追加：

```js
  toggleWebDistDir();
```

在 `saveApp` 的 `type:` 字段之后追加：

```js
    webDistDir: $('editAppType').value === 'web' ? ($('editAppWebDistDir').value.trim() || 'dist') : '',
```

恢复默认 placeholder 的初始化：`toggleWebDistDir` 已在打开弹窗时调用，无需额外处理。

- [ ] **Step 3: 浏览器验证**

启动预览（`go run . -config configs/config.dev.yaml`），打开“应用配置”：

1. 类型选“前端静态包”，解压目录输入框出现，默认 `dist`，本地产物路径提示变为压缩包示例。
2. 类型切回“Java”，输入框隐藏，提示恢复。
3. 保存后重新打开，`webDistDir` 值保留；接口返回的应用 JSON 含该字段。
4. 发布页拖拽区文案包含 zip / tar.gz。

Expected: 以上四项全部符合。

- [ ] **Step 4: 汇报**

说明前端改动与预览结果。

---

### Task 5: 文档、全量验证与覆盖率

**Files:**
- Modify: `CLAUDE.md`（本地文件，已被 .gitignore；补充 web 类型说明）
- Modify: `docs/superpowers/specs/2026-12-14-frontend-static-bundle-design.md`（状态改为“已实现”）

**Interfaces:**
- Consumes: 前四个任务
- Produces: 无

- [ ] **Step 1: 更新项目说明**

在 `CLAUDE.md` 的“发布流水线”或“模块划分”中补充：

```markdown
- `web` 类型（前端静态包）：产物为 zip / tar.gz，`validate` 在本机校验魔数与成员路径，
  `sync` 阶段清理并解压到 `buildDir/<webDistDir>`（默认 `dist`），Dockerfile 由用户维护。
```

把规格文档首行状态改为 `状态：已实现`。

- [ ] **Step 2: 全量构建与静态检查**

Run: `go build ./... && go vet ./...`
Expected: 无输出、退出码 0。

- [ ] **Step 3: 全量测试与覆盖率**

Run: `go test ./tests -coverpkg=./internal/... -coverprofile=cover.out && go tool cover -func=cover.out | tail -1`
Expected: `ok`，`total: ... 80%` 以上。

- [ ] **Step 4: 清理临时产物**

Run: `rm -f cover.out`
Expected: 工作区无测试生成文件。

- [ ] **Step 5: 汇报**

汇总改动文件、测试与覆盖率结果；按会话规则不自动提交。

---

## Self-Review

- 规格覆盖：类型与配置（Task 1）、压缩包校验与解压命令（Task 2）、流水线接入（Task 3）、前端交互（Task 4）、文档与验证（Task 5）。
- 占位符：无 TBD / TODO；每个代码步骤给出了完整实现。
- 类型一致性：`TypeWeb`、`WebDistDir`、`WebDistDirOrDefault`、`webbundle.Validate`、`webbundle.ExtractCommand` 在任务间名称一致。
- 已知取舍：`validateArtifact` 的参数名 `path` 遮蔽 `path` 包，但该函数不使用 `path` 包；`sync` 在另一个函数里使用 `path.Join`，无冲突。
