package tests

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"build-to-deploy/internal/pipeline"
)

func writeArtifactBackupFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// 本地产物备份：列出、下载、删除单个、清空该应用；非法路径与文件名被拒绝
func TestArtifactBackupAPI(t *testing.T) {
	srv, cfg, _, _ := newTestServer(t)
	h := srv.Handler()
	root := pipeline.ArtifactBackupRoot(cfg)
	demoDir := filepath.Join(root, "demo")
	old1 := writeArtifactBackupFile(t, demoDir, "app.jar.bak-20261216120000", "old-artifact")
	writeArtifactBackupFile(t, demoDir, "app.jar.bak-20261216120000-2", "second-artifact")
	notes := writeArtifactBackupFile(t, demoDir, "notes.txt", "keep-me")
	// 非备份命名的目录/文件不参与列表与清理
	if err := os.MkdirAll(filepath.Join(demoDir, "sub.bak-20261216120000"), 0o700); err != nil {
		t.Fatal(err)
	}
	// 应用配置已删除时仍能列出其历史备份
	orphanDir := filepath.Join(root, "gone-app")
	orphanFile := writeArtifactBackupFile(t, orphanDir, "bundle.tar.gz.bak-20261215101010", "orphan")

	// 列表
	rec := do(t, h, "GET", "/api/config/artifact-backups", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("列表状态 = %d: %s", rec.Code, rec.Body.String())
	}
	var list []pipeline.ArtifactBackupMeta
	if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 3 {
		t.Fatalf("应列出 3 份备份，实际 %d: %+v", len(list), list)
	}
	byName := map[string]pipeline.ArtifactBackupMeta{}
	for _, b := range list {
		byName[b.Name] = b
	}
	b1, ok := byName["app.jar.bak-20261216120000"]
	if !ok {
		t.Fatalf("缺少 app.jar 备份: %+v", list)
	}
	if b1.AppID != "demo" || b1.AppName != "demo" || b1.OriginalName != "app.jar" || b1.Size != int64(len("old-artifact")) {
		t.Fatalf("备份元信息不正确: %+v", b1)
	}
	if b1.CreatedAt.Format("20060102150405") != "20261216120000" || b1.Dir != demoDir {
		t.Fatalf("时间/目录不正确: %+v", b1)
	}
	b2 := byName["app.jar.bak-20261216120000-2"]
	if b2.OriginalName != "app.jar" || b2.CreatedAt.Format("20060102150405") != "20261216120000" {
		t.Fatalf("带 -2 后缀的备份解析不正确: %+v", b2)
	}
	bo, ok := byName["bundle.tar.gz.bak-20261215101010"]
	if !ok || bo.AppID != "gone-app" || bo.AppName != "" || bo.OriginalName != "bundle.tar.gz" {
		t.Fatalf("孤儿应用备份不正确: %+v", bo)
	}
	if !list[0].CreatedAt.After(list[len(list)-1].CreatedAt) {
		t.Fatalf("列表应按时间倒序: %+v", list)
	}

	// 下载
	rec = do(t, h, "GET", "/api/config/artifact-backups/download?appId=demo&name="+url.QueryEscape("app.jar.bak-20261216120000"), "", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "old-artifact" {
		t.Fatalf("下载 = %d %q", rec.Code, rec.Body.String())
	}
	if cd := rec.Header().Get("Content-Disposition"); !strings.Contains(cd, "attachment") || !strings.Contains(cd, "app.jar.bak-20261216120000") {
		t.Fatalf("下载响应头缺少附件信息: %q", cd)
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("下载应带 nosniff")
	}

	// 非法参数与不存在的备份
	badCases := []string{
		"/api/config/artifact-backups/download?appId=demo&name=" + url.QueryEscape("../demo/app.jar.bak-20261216120000"),
		"/api/config/artifact-backups/download?appId=" + url.QueryEscape("../demo") + "&name=app.jar.bak-20261216120000",
		"/api/config/artifact-backups/download?appId=demo&name=notes.txt",
		"/api/config/artifact-backups/download?appId=demo&name=app.jar.bak-20990101000000",
		"/api/config/artifact-backups/download?appId=demo&name=",
	}
	for _, path := range badCases {
		if rec := do(t, h, "GET", path, "", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s 应返回 400，实际 %d: %s", path, rec.Code, rec.Body.String())
		}
	}

	// 删除单个
	rec = do(t, h, "POST", "/api/config/artifact-backups/delete", `{"appId":"demo","name":"app.jar.bak-20261216120000"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("删除状态 = %d: %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(old1); !os.IsNotExist(err) {
		t.Fatalf("删除后文件应不存在: %v", err)
	}
	// 重复删除、非法删除
	rec = do(t, h, "POST", "/api/config/artifact-backups/delete", `{"appId":"demo","name":"app.jar.bak-20261216120000"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("重复删除应返回 400，实际 %d", rec.Code)
	}
	rec = do(t, h, "POST", "/api/config/artifact-backups/delete", `{"appId":"demo","name":"notes.txt"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("删除非备份文件应返回 400，实际 %d", rec.Code)
	}
	if _, err := os.Stat(notes); err != nil {
		t.Fatalf("非备份文件不应被删: %v", err)
	}

	// 清空该应用：只删备份命名的普通文件，其他文件与目录保留
	rec = do(t, h, "POST", "/api/config/artifact-backups/clear", `{"appId":"demo"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("清空状态 = %d: %s", rec.Code, rec.Body.String())
	}
	var clearResp struct {
		OK      bool `json:"ok"`
		Removed int  `json:"removed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &clearResp); err != nil {
		t.Fatal(err)
	}
	if !clearResp.OK || clearResp.Removed != 1 {
		t.Fatalf("应清理 1 份剩余备份，实际 %+v", clearResp)
	}
	if _, err := os.Stat(notes); err != nil {
		t.Fatalf("清空不应删除非备份文件: %v", err)
	}
	if _, err := os.Stat(filepath.Join(demoDir, "sub.bak-20261216120000")); err != nil {
		t.Fatalf("清空不应删除目录: %v", err)
	}
	if _, err := os.Stat(orphanFile); err != nil {
		t.Fatalf("清空不应影响其他应用: %v", err)
	}
	// 重复清空返回 0；非法 appId 被拒绝
	rec = do(t, h, "POST", "/api/config/artifact-backups/clear", `{"appId":"demo"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"removed":0`) {
		t.Fatalf("重复清空应返回 removed=0: %s", rec.Body.String())
	}
	rec = do(t, h, "POST", "/api/config/artifact-backups/clear", `{"appId":"../demo"}`, map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 appId 清空应返回 400，实际 %d", rec.Code)
	}
}

// 无备份目录时列表返回空数组；非法命名与符号链接不参与列表、下载与清理
func TestArtifactBackupEmptyAndInvalidNames(t *testing.T) {
	srv, cfg, _, _ := newTestServer(t)
	h := srv.Handler()
	rec := do(t, h, "GET", "/api/config/artifact-backups", "", nil)
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("空列表应返回 []，实际 %d %s", rec.Code, rec.Body.String())
	}
	root := pipeline.ArtifactBackupRoot(cfg)
	dir := filepath.Join(root, "demo")
	for _, name := range []string{
		"app.jar",
		".bak-20261216120000",
		"app.jar.bak-20261216",
		"app.jar.bak-2026121612000x",
		"app.jar.bak-20261216120000-",
		"app.jar.bak-20261216120000-x",
		"app.jar.bak-20261216120000-2-3",
	} {
		writeArtifactBackupFile(t, dir, name, "x")
	}
	if runtime.GOOS != "windows" {
		outside := writeArtifactBackupFile(t, t.TempDir(), "secret.txt", "secret")
		if err := os.Symlink(outside, filepath.Join(dir, "link.jar.bak-20261216120000")); err != nil {
			t.Fatal(err)
		}
	}
	rec = do(t, h, "GET", "/api/config/artifact-backups", "", nil)
	if strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("非法命名与符号链接不应出现在列表: %s", rec.Body.String())
	}
	if runtime.GOOS != "windows" {
		p := "/api/config/artifact-backups/download?appId=demo&name=" + url.QueryEscape("link.jar.bak-20261216120000")
		if rec := do(t, h, "GET", p, "", nil); rec.Code != http.StatusBadRequest {
			t.Fatalf("符号链接应被拒绝下载，实际 %d: %s", rec.Code, rec.Body.String())
		}
	}
	n, err := pipeline.ClearArtifactBackups(cfg, "demo")
	if err != nil || n != 0 {
		t.Fatalf("非法命名不应被清空: n=%d err=%v", n, err)
	}
}
