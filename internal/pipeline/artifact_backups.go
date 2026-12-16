package pipeline

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"build-to-deploy/internal/config"
)

// ArtifactBackupMeta 本地产物备份（上传前旧产物的本机副本）的元信息。
// 备份文件位于 dataDir/artifact-backups/<appId>/<原文件名>.bak-<时间戳>[-序号]。
type ArtifactBackupMeta struct {
	AppID        string    `json:"appId"`
	AppName      string    `json:"appName,omitempty"`
	Name         string    `json:"name"`         // 备份文件名，下载/删除时使用
	OriginalName string    `json:"originalName"` // 原产物文件名
	Size         int64     `json:"size"`
	CreatedAt    time.Time `json:"createdAt"`
	Dir          string    `json:"dir,omitempty"` // 本机目录，方便定位
}

// ArtifactBackupRoot 本地产物备份根目录
func ArtifactBackupRoot(cfg *config.Config) string {
	return filepath.Join(cfg.ServerSettingsSnapshot().DataDir, "artifact-backups")
}

// parseArtifactBackupName 解析 <原文件名>.bak-<YYYYMMDDHHMMSS>[-序号]，
// 不符合备份命名的文件不参与列表、下载与清理。
func parseArtifactBackupName(name string) (original string, created time.Time, ok bool) {
	idx := strings.LastIndex(name, ".bak-")
	if idx <= 0 {
		return "", time.Time{}, false
	}
	suffix := name[idx+len(".bak-"):]
	parts := strings.Split(suffix, "-")
	if len(parts) > 2 || len(parts[0]) != len(backupTimeLayout) {
		return "", time.Time{}, false
	}
	if !allDigits(parts[0]) || (len(parts) == 2 && (parts[1] == "" || !allDigits(parts[1]))) {
		return "", time.Time{}, false
	}
	created, err := time.ParseInLocation(backupTimeLayout, parts[0], time.Local)
	if err != nil {
		return "", time.Time{}, false
	}
	return name[:idx], created, true
}

func allDigits(s string) bool {
	for _, c := range s {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// ListArtifactBackups 列出全部应用的本地产物备份（只读本机目录，不访问服务器）
func ListArtifactBackups(cfg *config.Config) ([]ArtifactBackupMeta, error) {
	root := ArtifactBackupRoot(cfg)
	entries, err := os.ReadDir(root)
	if err != nil {
		if os.IsNotExist(err) {
			return []ArtifactBackupMeta{}, nil
		}
		return nil, err
	}
	out := make([]ArtifactBackupMeta, 0)
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		out = append(out, listArtifactBackupsForApp(cfg, e.Name())...)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].CreatedAt.After(out[j].CreatedAt)
		}
		return out[i].Name > out[j].Name
	})
	return out, nil
}

func listArtifactBackupsForApp(cfg *config.Config, appID string) []ArtifactBackupMeta {
	dir := filepath.Join(ArtifactBackupRoot(cfg), appID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	appName := ""
	// 应用可能已被删除，仍保留其历史备份供查看/清理
	if app := cfg.FindApp(appID); app != nil {
		appName = app.Name
	}
	out := make([]ArtifactBackupMeta, 0, len(entries))
	for _, e := range entries {
		original, created, ok := parseArtifactBackupName(e.Name())
		if !ok {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if created.IsZero() {
			created = info.ModTime()
		}
		out = append(out, ArtifactBackupMeta{
			AppID:        appID,
			AppName:      appName,
			Name:         e.Name(),
			OriginalName: original,
			Size:         info.Size(),
			CreatedAt:    created,
			Dir:          dir,
		})
	}
	return out
}

// ValidateArtifactBackupRef 校验 appId 与备份文件名：只接受纯文件名，拒绝路径穿越。
func ValidateArtifactBackupRef(appID, name string) error {
	if !config.IDRe.MatchString(appID) {
		return errors.New("应用 ID 不合法")
	}
	if name == "" || filepath.Base(name) != name || name == "." || name == ".." {
		return errors.New("备份文件名不合法")
	}
	if _, _, ok := parseArtifactBackupName(name); !ok {
		return errors.New("备份文件名不合法")
	}
	return nil
}

// ArtifactBackupFile 返回一份本地产物备份的元信息与本地完整路径
func ArtifactBackupFile(cfg *config.Config, appID, name string) (ArtifactBackupMeta, string, error) {
	var meta ArtifactBackupMeta
	if err := ValidateArtifactBackupRef(appID, name); err != nil {
		return meta, "", err
	}
	dir := filepath.Join(ArtifactBackupRoot(cfg), appID)
	full := filepath.Join(dir, name)
	// Lstat：不跟随符号链接，只认普通文件
	info, err := os.Lstat(full)
	if err != nil {
		if os.IsNotExist(err) {
			return meta, "", errors.New("备份文件不存在或已被清理")
		}
		return meta, "", fmt.Errorf("读取备份文件失败: %w", err)
	}
	if !info.Mode().IsRegular() {
		return meta, "", errors.New("备份文件不存在或已被清理")
	}
	original, created, _ := parseArtifactBackupName(name)
	if created.IsZero() {
		created = info.ModTime()
	}
	meta = ArtifactBackupMeta{
		AppID:        appID,
		Name:         name,
		OriginalName: original,
		Size:         info.Size(),
		CreatedAt:    created,
		Dir:          dir,
	}
	if app := cfg.FindApp(appID); app != nil {
		meta.AppName = app.Name
	}
	return meta, full, nil
}

// DeleteArtifactBackup 删除一份本地产物备份
func DeleteArtifactBackup(cfg *config.Config, appID, name string) error {
	_, full, err := ArtifactBackupFile(cfg, appID, name)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil {
		if os.IsNotExist(err) {
			return errors.New("备份文件不存在或已被清理")
		}
		return fmt.Errorf("删除备份文件失败: %w", err)
	}
	return nil
}

// ClearArtifactBackups 清空某个应用的本地产物备份，只删除符合备份命名的普通文件
func ClearArtifactBackups(cfg *config.Config, appID string) (int, error) {
	if !config.IDRe.MatchString(appID) {
		return 0, errors.New("应用 ID 不合法")
	}
	dir := filepath.Join(ArtifactBackupRoot(cfg), appID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, fmt.Errorf("读取本地产物备份目录失败: %w", err)
	}
	removed := 0
	for _, e := range entries {
		if _, _, ok := parseArtifactBackupName(e.Name()); !ok {
			continue
		}
		info, err := e.Info()
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !os.IsNotExist(err) {
			return removed, fmt.Errorf("删除备份文件 %s 失败: %w", e.Name(), err)
		}
		removed++
	}
	return removed, nil
}
