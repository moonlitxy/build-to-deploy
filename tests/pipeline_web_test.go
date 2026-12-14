package tests

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/config"
	"build-to-deploy/internal/pipeline"
	"build-to-deploy/internal/store"
	"build-to-deploy/internal/upload"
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

// TestPEngineWebBundleUploadPipeline web 类型走分片上传：临时文件名是 <id>.part，
// 格式判定必须依据原始文件名（site.zip），不能按 .part 报错。
func TestPEngineWebBundleUploadPipeline(t *testing.T) {
	eng, cfg, st, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	zipPath := filepath.Join(t.TempDir(), "site.zip")
	writeZipFiles(t, zipPath, map[string]string{
		"index.html":    "<html>ok</html>",
		"assets/app.js": "console.log(1)",
	})
	data, err := os.ReadFile(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	// 上传目录必须与引擎读取 .part 的位置一致：<dataDir>/uploads
	ups, err := upload.NewManager(filepath.Join(eng.DataDir, "uploads"), 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	eng.Uploads = ups
	up, err := ups.Create("site.zip", int64(len(data)), "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ups.WriteChunk(up.ID, 0, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := ups.Complete(up.ID); err != nil {
		t.Fatal(err)
	}

	app.Type = config.TypeWeb
	app.WebDistDir = "web-dist"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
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

	rel, err := eng.StartDeploy(pipeline.StartRequest{AppID: app.ID, Tag: "v2.1.0", UploadID: up.ID})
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
	if !strings.Contains(cmds, "unzip -o -q") || !strings.Contains(cmds, "-d '"+wantDir+"'") {
		t.Fatalf("上传的压缩包应解压到 %s:\n%s", wantDir, cmds)
	}
}
