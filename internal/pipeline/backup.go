package pipeline

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// 远程旧文件备份命名：<原文件名>.bak-<YYYYMMDDHHMMSS>，同秒冲突追加 -2、-3...
const backupTimeLayout = "20060102150405"

// remoteFileExists 检查远程路径是否存在
func (r *pipelineRunner) remoteFileExists(ctx context.Context, remotePath string) (bool, error) {
	cmd := fmt.Sprintf("if [ -e %s ]; then echo 1; else echo 0; fi", shellQuote(remotePath))
	out, err := r.engine.SSH.ExecuteOutput(ctx, r.srv, cmd)
	if err != nil {
		return false, err
	}
	return strings.TrimSpace(out) == "1", nil
}

// nextRemoteBackupPath 生成不与现有文件冲突的备份路径
func (r *pipelineRunner) nextRemoteBackupPath(ctx context.Context, remotePath string, now time.Time) (string, error) {
	base := fmt.Sprintf("%s.bak-%s", remotePath, now.Format(backupTimeLayout))
	for i := 1; i <= 1000; i++ {
		cand := base
		if i > 1 {
			cand = fmt.Sprintf("%s-%d", base, i)
		}
		exists, err := r.remoteFileExists(ctx, cand)
		if err != nil {
			return "", fmt.Errorf("检查远程备份文件名 (%s) 失败: %w", cand, err)
		}
		if !exists {
			return cand, nil
		}
	}
	return "", fmt.Errorf("无法为 %s 生成不冲突的备份文件名", remotePath)
}

// renameRemoteToBackup 把远程文件重命名为 .bak-时间戳 备份（服务器端强制备份）
func (r *pipelineRunner) renameRemoteToBackup(ctx context.Context, w io.Writer, remotePath string, now time.Time) (string, error) {
	backupPath, err := r.nextRemoteBackupPath(ctx, remotePath, now)
	if err != nil {
		return "", err
	}
	cmd := fmt.Sprintf("mv %s %s", shellQuote(remotePath), shellQuote(backupPath))
	if err := r.engine.SSH.RunCommand(ctx, r.srv, cmd, w); err != nil {
		return "", fmt.Errorf("重命名远程旧文件 (%s) 为备份失败: %w", remotePath, err)
	}
	fmt.Fprintf(w, "✔ 已将远程旧文件重命名备份: %s -> %s\n", remotePath, backupPath)
	return backupPath, nil
}

// backupExistingRemoteArtifact 上传新产物前处理同名旧产物：服务器端创建备份并保留原文件；
// 开启本地备份时先把旧产物下载到本地 dataDir/artifact-backups/<appId>/ 再创建服务器端备份。
func (r *pipelineRunner) backupExistingRemoteArtifact(w io.Writer, remotePath string) error {
	exists, err := r.remoteFileExists(r.ctx, remotePath)
	if err != nil {
		return fmt.Errorf("检查远程同名产物 (%s) 失败: %w", remotePath, err)
	}
	if !exists {
		return nil
	}
	backupPath, err := r.nextRemoteBackupPath(r.ctx, remotePath, time.Now())
	if err != nil {
		return err
	}
	if r.app.LocalBackupEnabled() {
		dir := filepath.Join(r.engine.DataDir, "artifact-backups", r.app.ID)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("创建本地产物备份目录失败: %w", err)
		}
		localPath := filepath.Join(dir, filepath.Base(backupPath))
		if err := r.engine.SSH.DownloadFile(r.srv, remotePath, localPath); err != nil {
			return fmt.Errorf("保存旧产物本地备份失败: %w", err)
		}
		fmt.Fprintf(w, "✔ 已保存旧产物本地备份: %s\n", localPath)
	} else {
		fmt.Fprintln(w, "本机备份已关闭，跳过下载旧产物副本")
	}
	// 备份期间保留原文件，避免后续上传失败时生产路径缺失；新产物由 SFTP
	// 先写临时文件再原子替换，替换完成后备份仍保留旧内容。
	cmd := fmt.Sprintf("if [ -f %s ] && [ ! -L %s ]; then ln %s %s || cp -p %s %s; else cp -p %s %s; fi",
		shellQuote(remotePath), shellQuote(remotePath),
		shellQuote(remotePath), shellQuote(backupPath),
		shellQuote(remotePath), shellQuote(backupPath),
		shellQuote(remotePath), shellQuote(backupPath))
	if err := r.engine.SSH.RunCommand(r.ctx, r.srv, cmd, w); err != nil {
		return fmt.Errorf("备份远程同名旧产物 (%s) 失败: %w", remotePath, err)
	}
	fmt.Fprintf(w, "✔ 已备份远程同名旧产物: %s -> %s\n", remotePath, backupPath)
	return nil
}

// backupExistingRemoteDir 目录直传前备份同名旧目录：服务器端完整复制一份，旧目录在新目录
// 上传并原子替换前保持可用；目录不逐文件下载到本机备份目录，避免大前端目录重复传输。
func (r *pipelineRunner) backupExistingRemoteDir(w io.Writer, remotePath string) error {
	exists, err := r.remoteFileExists(r.ctx, remotePath)
	if err != nil {
		return fmt.Errorf("检查远程同名产物目录 (%s) 失败: %w", remotePath, err)
	}
	if !exists {
		return nil
	}
	backupPath, err := r.nextRemoteBackupPath(r.ctx, remotePath, time.Now())
	if err != nil {
		return err
	}
	if r.app.LocalBackupEnabled() {
		fmt.Fprintln(w, "目录产物跳过本机逐文件备份，已保留服务器端完整备份")
	} else {
		fmt.Fprintln(w, "本机备份已关闭，跳过下载旧产物副本")
	}
	cmd := fmt.Sprintf("cp -a %s %s", shellQuote(remotePath), shellQuote(backupPath))
	if err := r.engine.SSH.RunCommand(r.ctx, r.srv, cmd, w); err != nil {
		return fmt.Errorf("备份远程同名旧产物目录 (%s) 失败: %w", remotePath, err)
	}
	fmt.Fprintf(w, "✔ 已备份远程同名旧产物目录: %s -> %s\n", remotePath, backupPath)
	return nil
}

// remoteFileMode 读取远程文件的八进制权限位（如 600）；读不到或格式异常返回空串
func (r *pipelineRunner) remoteFileMode(ctx context.Context, remotePath string) string {
	out, err := r.engine.SSH.ExecuteOutput(ctx, r.srv, fmt.Sprintf("stat -c '%%a' %s", shellQuote(remotePath)))
	if err != nil {
		return ""
	}
	mode := strings.TrimSpace(out)
	if len(mode) < 3 || len(mode) > 4 {
		return ""
	}
	for _, c := range mode {
		if c < '0' || c > '7' {
			return ""
		}
	}
	return mode
}

// restoreRemoteFileMode 写完新内容后恢复原文件权限（旧文件被重命名后原路径新建文件会变成默认权限）
func (r *pipelineRunner) restoreRemoteFileMode(ctx context.Context, w io.Writer, remotePath, mode string) {
	if mode == "" {
		return
	}
	cmd := fmt.Sprintf("chmod %s %s", shellQuote(mode), shellQuote(remotePath))
	if err := r.engine.SSH.RunCommand(ctx, r.srv, cmd, w); err != nil {
		fmt.Fprintf(w, "[警告] 恢复远程文件权限 (%s) 失败: %v\n", remotePath, err)
	}
}

// backupRemoteYaml 改写远程 YAML 前：按本地备份开关保存本地快照，并强制把远程旧 YAML 重命名备份。
// 任一步失败都返回错误，由调用方中止，不出现"线上已改、备份缺失"的情况。
// 返回值 mode 为原文件权限，写入新内容后由调用方 restoreRemoteFileMode 恢复。
func (r *pipelineRunner) backupRemoteYaml(ctx context.Context, w io.Writer, rawYaml, yamlPath, targetImage, suffix string) (backupPath, mode string, err error) {
	if r.app.LocalBackupEnabled() {
		if _, err := r.saveYamlSnapshot(w, rawYaml, yamlPath, targetImage, suffix); err != nil {
			return "", "", err
		}
	} else {
		fmt.Fprintln(w, "本机备份已关闭，跳过保存本地 YAML 快照")
	}
	mode = r.remoteFileMode(ctx, yamlPath)
	backupPath, err = r.renameRemoteToBackup(ctx, w, yamlPath, time.Now())
	return backupPath, mode, err
}
