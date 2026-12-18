package tests

import (
	"build-to-deploy/internal/config"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAPIBackupDiffPreview(t *testing.T) {
	srv, cfg, _, _ := newTestServer(t)
	h := srv.Handler()

	app := cfg.FindApp("demo")
	app.ArtifactDir = "/data/packages/demo-new"
	if err := cfg.UpdateApp(app); err != nil {
		t.Fatal(err)
	}
	backups, err := cfg.AppBackups()
	if err != nil || len(backups) == 0 {
		t.Fatalf("应有应用配置备份: %v", err)
	}
	var appBackupName string
	for _, b := range backups {
		if b.AppID == "demo" {
			appBackupName = b.Name
			break
		}
	}
	if appBackupName == "" {
		t.Fatal("未找到 demo 配置备份")
	}
	rec := do(t, h, "GET", "/api/config/app-backups/diff?name="+url.QueryEscape(appBackupName), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("配置 Diff = %d %s", rec.Code, rec.Body.String())
	}
	var appDiff struct {
		Diff string `json:"diff"`
	}
	decode(t, rec, &appDiff)
	if !strings.Contains(appDiff.Diff, "-") || !strings.Contains(appDiff.Diff, "+") ||
		!strings.Contains(appDiff.Diff, "artifactDir") || !strings.Contains(appDiff.Diff, "demo-new") {
		t.Fatalf("配置 Diff 内容不完整:\n%s", appDiff.Diff)
	}

	backupDir := filepath.Join(cfg.ServerSettingsSnapshot().YamlBackupDir, "demo")
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		t.Fatal(err)
	}
	yamlName := "20260101000000-demo.yaml"
	if err := os.WriteFile(filepath.Join(backupDir, yamlName), []byte("kind: Deployment\nspec:\n  containers:\n  - image: app/demo:v1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "GET", "/api/config/yaml-backups/diff?appId=demo&name="+url.QueryEscape(yamlName), "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("YAML Diff = %d %s", rec.Code, rec.Body.String())
	}
	var yamlDiff struct {
		Path string `json:"path"`
		Diff string `json:"diff"`
	}
	decode(t, rec, &yamlDiff)
	if yamlDiff.Path == "" || !strings.Contains(yamlDiff.Diff, "+kind: Deployment") ||
		!strings.Contains(yamlDiff.Diff, "+  - image: app/demo:v1") {
		t.Fatalf("YAML Diff 内容不正确: %+v", yamlDiff)
	}
}

func TestConfigAppBackupDiffKeepsCurrentAndBackupSeparate(t *testing.T) {
	cfg, err := config.Load(writeCfg(t, sampleCfg))
	if err != nil {
		t.Fatal(err)
	}
	app := cfg.FindApp("a1")
	app.ArtifactDir = "/data/a1-new"
	if err := cfg.UpdateApp(app); err != nil {
		t.Fatal(err)
	}
	backups, err := cfg.AppBackups()
	if err != nil || len(backups) == 0 {
		t.Fatal(err)
	}
	before, after, err := cfg.AppBackupDiff(backups[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(before, "/data/a1-new") || !strings.Contains(after, "/data/a1") {
		t.Fatalf("Diff 前后内容不正确:\nbefore=%s\nafter=%s", before, after)
	}
}
