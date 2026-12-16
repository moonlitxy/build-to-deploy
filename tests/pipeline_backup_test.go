package tests

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"build-to-deploy/internal/config"
	"build-to-deploy/internal/pipeline"
	"build-to-deploy/internal/store"

	"gopkg.in/yaml.v3"
)

func boolPtr(v bool) *bool { return &v }

// addPassingDeployRules 让假执行器可以完整跑通一次发布
func addPassingDeployRules(fake *scriptedRunner) {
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

func newBackupRunner(t *testing.T, eng *pipeline.Engine, cfg *config.Config, app *config.AppConfig, relID string) *pipeline.RunnerLike {
	t.Helper()
	hub := pipeline.NewHub(filepath.Join(t.TempDir(), "test.log"))
	t.Cleanup(hub.Close)
	rel := &store.Release{ID: relID, App: app.ID, Kind: "deploy", Tag: "v2.0.0", Image: app.Image + ":v2.0.0", Status: store.StatusRunning}
	return pipeline.NewRunnerLike(eng, context.Background(), rel, app, cfg.FindServer(app.ServerID), hub, "", nil)
}

func countFilesWithSuffix(dir, suffix string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), suffix) {
			n++
		}
	}
	return n
}

// 上传同名旧产物：服务器端保留原文件并创建备份 + 本机默认保存一份旧产物副本，且备份发生在实际上传之前
func TestUploadBackupExistingArtifact(t *testing.T) {
	eng, cfg, st, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	addPassingDeployRules(fake)
	remoteArtifact := fmt.Sprintf("%s/%s", app.ArtifactDir, "app.jar")
	fake.existing = map[string]bool{remoteArtifact: true}
	fake.files[remoteArtifact] = "old-artifact-content"

	rel, err := eng.StartDeploy(pipeline.StartRequest{AppID: app.ID, Tag: "v2.0.0", UseLocalArtifact: true})
	if err != nil {
		t.Fatal(err)
	}
	done := waitDoneStrict(t, st, rel.ID)
	log := readLogFile(t, eng, rel.ID)
	if done.Status != store.StatusSuccess {
		t.Fatalf("状态 = %s, err=%s\n%s", done.Status, done.Error, log)
	}

	cmds := fake.snapshot()
	backupIdx, uploadIdx := -1, -1
	for i, c := range cmds {
		if strings.Contains(c, remoteArtifact+".bak-") && !strings.HasPrefix(c, "sftp-upload ") {
			backupIdx = i
		}
		if strings.HasPrefix(c, "sftp-upload ") && strings.Contains(c, remoteArtifact) {
			uploadIdx = i
		}
	}
	if backupIdx < 0 {
		t.Fatalf("应备份同名旧产物:\n%s", strings.Join(cmds, "\n"))
	}
	if uploadIdx < 0 || backupIdx > uploadIdx {
		t.Fatalf("备份必须先于上传: backupIdx=%d uploadIdx=%d\n%s", backupIdx, uploadIdx, strings.Join(cmds, "\n"))
	}
	if strings.Contains(cmds[backupIdx], "mv '") ||
		(!strings.Contains(cmds[backupIdx], "ln '") && !strings.Contains(cmds[backupIdx], "cp -p '")) {
		t.Fatalf("备份必须保留原文件，不能提前移走: %s", cmds[backupIdx])
	}
	if !strings.Contains(log, "已备份远程同名旧产物") || !strings.Contains(log, "已保存旧产物本地备份") {
		t.Fatalf("日志缺少备份记录:\n%s", log)
	}

	dir := filepath.Join(cfg.Server.DataDir, "artifact-backups", app.ID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("读取本地产物备份目录失败: %v", err)
	}
	if len(entries) != 1 || !strings.Contains(entries[0].Name(), ".bak-") {
		t.Fatalf("应保存一份本地产物备份，实际: %v", entries)
	}
	b, _ := os.ReadFile(filepath.Join(dir, entries[0].Name()))
	if string(b) != "old-artifact-content" {
		t.Fatalf("本地备份内容 = %q", b)
	}
}

// 同名备份同秒冲突时追加 -2
func TestUploadBackupCollisionSuffix(t *testing.T) {
	eng, cfg, _, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	remoteArtifact := fmt.Sprintf("%s/%s", app.ArtifactDir, "app.jar")
	fake.existing = map[string]bool{remoteArtifact: true}
	fake.existsFn = func(p string) bool {
		return strings.Contains(p, ".bak-") && !strings.HasSuffix(p, "-2")
	}

	r := newBackupRunner(t, eng, cfg, app, "rel-collision")
	var buf bytes.Buffer
	if err := pipeline.BackupExistingArtifactForTest(r, &buf, remoteArtifact); err != nil {
		t.Fatal(err)
	}
	cmds := fake.snapshot()
	found := false
	for _, c := range cmds {
		if strings.Contains(c, remoteArtifact+".bak-") && strings.Contains(c, "-2'") {
			found = true
		}
	}
	if !found {
		t.Fatalf("冲突时应使用 -2 后缀:\n%s", strings.Join(cmds, "\n"))
	}
}

// 关闭本机备份：仍重命名备份服务器旧产物，但不再下载到本机
func TestUploadBackupLocalDisabled(t *testing.T) {
	eng, cfg, _, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	app.LocalBackup = boolPtr(false)
	remoteArtifact := fmt.Sprintf("%s/%s", app.ArtifactDir, "app.jar")
	fake.existing = map[string]bool{remoteArtifact: true}

	r := newBackupRunner(t, eng, cfg, app, "rel-local-off")
	var buf bytes.Buffer
	if err := pipeline.BackupExistingArtifactForTest(r, &buf, remoteArtifact); err != nil {
		t.Fatal(err)
	}
	var hasBackup, hasDownload bool
	for _, c := range fake.snapshot() {
		if strings.Contains(c, remoteArtifact+".bak-") && !strings.HasPrefix(c, "sftp-upload ") {
			hasBackup = true
		}
		if strings.HasPrefix(c, "sftp-download ") {
			hasDownload = true
		}
	}
	if !hasBackup {
		t.Fatalf("关闭本地备份也必须备份服务器旧文件:\n%s", strings.Join(fake.snapshot(), "\n"))
	}
	if hasDownload {
		t.Fatal("关闭本地备份后不应下载旧产物")
	}
	dir := filepath.Join(cfg.Server.DataDir, "artifact-backups", app.ID)
	if entries, err := os.ReadDir(dir); err == nil && len(entries) > 0 {
		t.Fatalf("关闭本地备份后不应生成本地文件: %v", entries)
	}
	if !strings.Contains(buf.String(), "本机备份已关闭") {
		t.Fatalf("日志应说明跳过本地备份:\n%s", buf.String())
	}
}

// 改写远程 YAML：默认也保存本地快照，并把服务器旧 YAML 重命名备份
func TestYamlBackupRenamesRemoteAndSavesLocal(t *testing.T) {
	eng, cfg, _, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	fake.addRules(scriptRule{"stat -c '%a'", "600\n"})
	yamlPath := filepath.ToSlash(filepath.Join(app.K8sYamlDir, app.K8sYamlFile))

	r := newBackupRunner(t, eng, cfg, app, "rel-yaml-1")
	var buf bytes.Buffer
	if err := pipeline.UpdateRemoteYamlForTest(r, &buf, "app/demo:v2.0.0"); err != nil {
		t.Fatal(err)
	}
	if got := fake.files[yamlPath]; !strings.Contains(got, "app/demo:v2.0.0") {
		t.Fatalf("远程 YAML 未写入新镜像: %s", got)
	}
	cmds := strings.Join(fake.snapshot(), "\n")
	if !strings.Contains(cmds, "mv '"+yamlPath+"' '"+yamlPath+".bak-") {
		t.Fatalf("应重命名备份远程旧 YAML:\n%s", cmds)
	}
	// 重命名后原路径新建文件会丢权限，必须按修改前权限 chmod 回去
	if !strings.Contains(cmds, "chmod '600' '"+yamlPath+"'") {
		t.Fatalf("应恢复原 YAML 权限:\n%s", cmds)
	}
	backupDir := filepath.Join(cfg.ServerSettingsSnapshot().YamlBackupDir, app.ID)
	if n := countFilesWithSuffix(backupDir, ".yaml"); n != 1 {
		t.Fatalf("默认应保存一份本地 YAML 快照，实际 %d 份", n)
	}
	if !strings.Contains(buf.String(), "已将远程旧文件重命名备份") {
		t.Fatalf("日志缺少远程备份提示:\n%s", buf.String())
	}
}

// 关闭本机备份：不保存本地 YAML 快照，但远程 YAML 仍重命名备份
func TestYamlBackupLocalDisabled(t *testing.T) {
	eng, cfg, _, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	app.LocalBackup = boolPtr(false)
	yamlPath := filepath.ToSlash(filepath.Join(app.K8sYamlDir, app.K8sYamlFile))

	r := newBackupRunner(t, eng, cfg, app, "rel-yaml-off")
	var buf bytes.Buffer
	if err := pipeline.UpdateRemoteYamlForTest(r, &buf, "app/demo:v2.0.0"); err != nil {
		t.Fatal(err)
	}
	cmds := strings.Join(fake.snapshot(), "\n")
	if !strings.Contains(cmds, "mv '"+yamlPath+"' '"+yamlPath+".bak-") {
		t.Fatalf("关闭本地备份也必须重命名备份远程 YAML:\n%s", cmds)
	}
	backupDir := filepath.Join(cfg.ServerSettingsSnapshot().YamlBackupDir, app.ID)
	if n := countFilesWithSuffix(backupDir, ".yaml"); n != 0 {
		t.Fatalf("关闭本地备份后不应写本地 YAML 快照，实际 %d 份", n)
	}
	if !strings.Contains(buf.String(), "本机备份已关闭") {
		t.Fatalf("日志应说明跳过本地备份:\n%s", buf.String())
	}
}

// YAML 备份文件名同秒冲突时追加 -2
func TestYamlBackupCollisionSuffix(t *testing.T) {
	eng, cfg, _, fake, app := newScriptedEnv(t, config.DeployModeK8s)
	fake.existsFn = func(p string) bool {
		return strings.Contains(p, ".bak-") && !strings.HasSuffix(p, "-2")
	}
	r := newBackupRunner(t, eng, cfg, app, "rel-yaml-collision")
	var buf bytes.Buffer
	if err := pipeline.UpdateRemoteYamlForTest(r, &buf, "app/demo:v2.0.0"); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, c := range fake.snapshot() {
		if strings.HasPrefix(c, "mv '") && strings.Contains(c, ".bak-") && strings.Contains(c, "-2'") {
			found = true
		}
	}
	if !found {
		t.Fatalf("冲突时应使用 -2 后缀:\n%s", strings.Join(fake.snapshot(), "\n"))
	}
}

// 本地备份开关：未配置默认开启，显式 false 关闭，YAML / JSON 往返保持一致
func TestConfigLocalBackup(t *testing.T) {
	var a config.AppConfig
	if !a.LocalBackupEnabled() {
		t.Fatal("未配置 localBackup 时应默认开启")
	}
	a.LocalBackup = boolPtr(false)
	if a.LocalBackupEnabled() {
		t.Fatal("显式 false 应关闭本地备份")
	}
	a.LocalBackup = boolPtr(true)
	if !a.LocalBackupEnabled() {
		t.Fatal("显式 true 应开启本地备份")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	yamlText := "server:\n  listen: \"127.0.0.1:0\"\n  dataDir: " + fmt.Sprintf("%q", filepath.Join(dir, "data")) + "\napps:\n  - id: demo\n    name: demo\n    serverId: s1\n    localBackup: false\n  - id: demo2\n    name: demo2\n    serverId: s1\n"
	if err := os.WriteFile(path, []byte(yamlText), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Apps[0].LocalBackupEnabled() {
		t.Fatal("YAML 中 localBackup: false 应生效")
	}
	if !cfg.Apps[1].LocalBackupEnabled() {
		t.Fatal("未写 localBackup 的旧应用应默认开启")
	}

	b, err := json.Marshal(struct {
		LocalBackup *bool `json:"localBackup"`
	}{LocalBackup: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	var parsed config.AppConfig
	if err := json.Unmarshal(b, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.LocalBackupEnabled() {
		t.Fatal("JSON localBackup=false 应关闭本地备份")
	}

	// 未配置时不序列化 localBackup，避免把旧配置改写成 localBackup: null
	out, err := yaml.Marshal(&config.AppConfig{ID: "demo", Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "localBackup") {
		t.Fatalf("nil localBackup 不应写入 YAML:\n%s", out)
	}
	out, err = yaml.Marshal(&config.AppConfig{ID: "demo", Name: "demo", LocalBackup: boolPtr(false)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "localBackup: false") {
		t.Fatalf("显式 false 应写入 YAML:\n%s", out)
	}
	jb, err := json.Marshal(config.AppConfig{ID: "demo", Name: "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(jb), "localBackup") {
		t.Fatalf("nil localBackup 不应写入 JSON: %s", jb)
	}
}
