package tests

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/config"
	"build-to-deploy/internal/pipeline"
	"build-to-deploy/internal/store"
	"build-to-deploy/internal/webbundle"
)

func addWebPassingRules(fake *scriptedRunner) {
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
}

// TestPEngineWebDirDirectUpload 前端目录直传：构建前删除旧产物目录，递归上传目录，远端复制到 WebDistDir。
func TestPEngineWebDirDirectUpload(t *testing.T) {
	eng, cfg, st, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	proj := t.TempDir()
	if err := os.MkdirAll(filepath.Join(proj, "dist"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "dist", "stale.txt"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}

	app.Type = config.TypeWeb
	app.WebDistDir = "web-dist"
	app.WebUploadMode = config.WebUploadModeDir
	app.LocalProjectDir = proj
	app.LocalBuildCmd = "mkdir -p dist/assets && printf '<html>ok</html>' > dist/index.html && printf 'console.log(1)' > dist/assets/app.js"
	app.LocalArtifactPath = "dist"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.BuildDir, "Dockerfile"),
		[]byte("FROM nginx:alpine\nCOPY web-dist /usr/share/nginx/html\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ref := t.TempDir()
	os.MkdirAll(filepath.Join(ref, "assets"), 0o755)
	os.WriteFile(filepath.Join(ref, "index.html"), []byte("<html>ok</html>"), 0o644)
	os.WriteFile(filepath.Join(ref, "assets", "app.js"), []byte("console.log(1)"), 0o644)
	_, _, digest, err := webbundle.ValidateDir(ref)
	if err != nil {
		t.Fatal(err)
	}
	addWebPassingRules(fake)
	fake.addRules(scriptRule{"find . -type f -print0", digest + "  -\n"})

	rel, err := eng.StartDeploy(pipeline.StartRequest{AppID: app.ID, Tag: "v2.2.0", RunLocalBuild: true})
	if err != nil {
		t.Fatal(err)
	}
	done := waitDoneStrict(t, st, rel.ID)
	log := readLogFile(t, eng, rel.ID)
	if done.Status != store.StatusSuccess {
		t.Fatalf("状态 = %s, err=%s\n%s", done.Status, done.Error, log)
	}
	if _, err := os.Stat(filepath.Join(proj, "dist", "stale.txt")); !os.IsNotExist(err) {
		t.Fatalf("构建前应删除上次产物目录中的旧文件: %v", err)
	}
	if !strings.Contains(log, "已删除上次前端构建产物目录") || !strings.Contains(log, "前端目录产物校验通过") {
		t.Fatalf("日志缺少目录清理/校验记录:\n%s", log)
	}

	cmds := strings.Join(fake.snapshot(), "\n")
	if !strings.Contains(cmds, "sftp-upload ") || !strings.Contains(cmds, "index.html") || !strings.Contains(cmds, "app.js") {
		t.Fatalf("目录直传应逐文件上传:\n%s", cmds)
	}
	wantDir := filepath.ToSlash(filepath.Join(app.BuildDir, "web-dist"))
	wantRemote := filepath.ToSlash(filepath.Join(app.ArtifactDir, "dist"))
	if !strings.Contains(cmds, "cp -a '"+wantRemote+"/.' '"+wantDir+"/'") {
		t.Fatalf("应把目录直传产物同步到 %s:\n%s", wantDir, cmds)
	}
}

// TestPEngineWebArchiveCompressAfterBuild 前端口压缩包模式：构建完成后先精确删除旧压缩包，再执行压缩命令。
func TestPEngineWebArchiveCompressAfterBuild(t *testing.T) {
	eng, cfg, st, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	proj := t.TempDir()
	fixtureZip := filepath.Join(t.TempDir(), "fixture.zip")
	writeZipFiles(t, fixtureZip, map[string]string{"index.html": "<html>ok</html>"})
	staleArchive := filepath.Join(proj, "dist.zip")
	if err := os.WriteFile(staleArchive, []byte("stale-archive"), 0o644); err != nil {
		t.Fatal(err)
	}

	app.Type = config.TypeWeb
	app.WebDistDir = "web-dist"
	app.WebUploadMode = config.WebUploadModeArchive
	app.LocalProjectDir = proj
	app.LocalBuildCmd = "rm -rf dist && mkdir -p dist && printf '<html>ok</html>' > dist/index.html"
	app.LocalArtifactPath = "dist"
	app.WebArchivePath = "dist.zip"
	app.WebCompressCmd = "test ! -e {{.ArchivePath}} && cp " + fixtureZip + " {{.ArchivePath}}"
	if err := cfg.Save(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(app.BuildDir, "Dockerfile"),
		[]byte("FROM nginx:alpine\nCOPY web-dist /usr/share/nginx/html\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	addWebPassingRules(fake)

	rel, err := eng.StartDeploy(pipeline.StartRequest{AppID: app.ID, Tag: "v2.3.0", RunLocalBuild: true})
	if err != nil {
		t.Fatal(err)
	}
	done := waitDoneStrict(t, st, rel.ID)
	log := readLogFile(t, eng, rel.ID)
	if done.Status != store.StatusSuccess {
		t.Fatalf("状态 = %s, err=%s\n%s", done.Status, done.Error, log)
	}
	if !strings.Contains(log, "已删除旧前端压缩包") || !strings.Contains(log, "前端压缩完成") ||
		!strings.Contains(log, "前端压缩包校验通过") {
		t.Fatalf("日志缺少删旧包/压缩/校验记录:\n%s", log)
	}
	if _, err := os.Stat(staleArchive); err != nil {
		t.Fatalf("压缩后应生成新的压缩包: %v", err)
	}
	cmds := strings.Join(fake.snapshot(), "\n")
	remoteArchive := filepath.ToSlash(filepath.Join(app.ArtifactDir, "dist.zip"))
	if !strings.Contains(cmds, "unzip -o -q '"+remoteArchive+"'") {
		t.Fatalf("压缩包应上传后在远端解压:\n%s", cmds)
	}
}
