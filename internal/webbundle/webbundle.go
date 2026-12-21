// Package webbundle 校验前端静态压缩包并生成远程解压命令。
// 压缩包来自用户上传，解压前必须先确认格式与成员路径，避免写出构建目录。
package webbundle

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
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
	return ValidateNamed(filepath.Base(filePath), filePath)
}

// ValidateNamed 按 name 判断扩展名、按 filePath 读取内容。
// 分片上传的临时文件名为 <id>.part，格式判定必须依据原始文件名。
func ValidateNamed(name, filePath string) (Kind, int, error) {
	kind, ok := KindForName(name)
	if !ok {
		return "", 0, fmt.Errorf("前端产物必须是 .zip、.tar.gz 或 .tgz 压缩包 (当前: %s)", path.Base(name))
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
		// 空 zip 只有 22 字节的中央目录结束记录，魔数是 PK\x05\x06
		if m := string(head); m != "PK\x03\x04" && m != "PK\x05\x06" {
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
		mode := f.Mode()
		if mode&(os.ModeSymlink|os.ModeDevice|os.ModeCharDevice|os.ModeNamedPipe|os.ModeSocket) != 0 {
			return nil, fmt.Errorf("压缩包包含特殊条目 %q（链接、设备或管道），已拒绝", f.Name)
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
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA && h.Typeflag != tar.TypeDir {
			return nil, fmt.Errorf("压缩包包含不支持的条目 %q（仅允许普通文件与目录），已拒绝", h.Name)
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

// DirFile 目录产物中的单个普通文件（相对于产物目录的路径与字节数）。
type DirFile struct {
	Rel  string
	Size int64
}

// ListDirFiles 校验前端产物目录：只允许普通文件与目录，拒绝符号链接、特殊文件与非法路径。
func ListDirFiles(dir string) ([]DirFile, int64, error) {
	st, err := os.Stat(dir)
	if err != nil {
		return nil, 0, fmt.Errorf("读取前端产物目录失败: %w", err)
	}
	if !st.IsDir() {
		return nil, 0, fmt.Errorf("前端产物不是目录: %s", dir)
	}
	var files []DirFile
	var total int64
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == dir {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if !safeMemberName(relSlash) {
			return fmt.Errorf("前端产物目录包含非法路径 %q", relSlash)
		}
		if strings.ContainsFunc(relSlash, func(r rune) bool { return r < 0x20 || r == 0x7f || r == '\\' }) {
			return fmt.Errorf("前端产物目录包含控制字符或反斜杠，无法可靠上传与校验: %q", relSlash)
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("前端产物目录包含符号链接 %q，已拒绝", relSlash)
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("前端产物目录包含特殊文件 %q，已拒绝", relSlash)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		files = append(files, DirFile{Rel: relSlash, Size: info.Size()})
		total += info.Size()
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	return files, total, nil
}

// ValidateDir 校验前端目录产物并计算稳定摘要：与远端命令 DirDigestCommand 输出一致。
func ValidateDir(dir string) (fileCount int, totalSize int64, digest string, err error) {
	files, total, err := ListDirFiles(dir)
	if err != nil {
		return 0, 0, "", err
	}
	if len(files) == 0 {
		return 0, 0, "", errors.New("前端产物目录是空的，没有可部署的文件")
	}
	lines := make([]string, 0, len(files))
	for _, f := range files {
		sum, err := fileSHA256(filepath.Join(dir, filepath.FromSlash(f.Rel)))
		if err != nil {
			return 0, 0, "", fmt.Errorf("读取前端产物文件 %s 失败: %w", f.Rel, err)
		}
		lines = append(lines, fmt.Sprintf("%x  ./%s\n", sum, f.Rel))
	}
	sort.Strings(lines)
	h := sha256.New()
	for _, line := range lines {
		_, _ = io.WriteString(h, line)
	}
	return len(files), total, hex.EncodeToString(h.Sum(nil)), nil
}

func fileSHA256(filePath string) ([]byte, error) {
	f, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// DirDigestCommand 生成远端目录摘要命令，输出格式与 ValidateDir 的摘要口径一致。
func DirDigestCommand(remoteDir string) string {
	return fmt.Sprintf("cd %s && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 -r sha256sum | LC_ALL=C sort | sha256sum",
		sshpool.ShellQuote(strings.TrimRight(remoteDir, "/")))
}

func webTargetDir(buildDir, distName string) (string, error) {
	if strings.TrimSpace(distName) == "" {
		return "", errors.New("前端解压目录不能为空")
	}
	if strings.ContainsAny(distName, "/\\") {
		return "", fmt.Errorf("前端解压目录只能是单层目录名: %q", distName)
	}
	base := strings.TrimRight(buildDir, "/")
	target := path.Join(base, distName)
	if target != base+"/"+distName {
		return "", fmt.Errorf("前端解压目录越界: %q", distName)
	}
	return target, nil
}

// ExtractCommand 生成远程解压命令：只清理并重建 buildDir 下的 distName 子目录。
func ExtractCommand(archivePath, buildDir, distName string) (string, error) {
	kind, ok := KindForName(archivePath)
	if !ok {
		return "", fmt.Errorf("不支持的前端压缩包格式: %s", path.Base(archivePath))
	}
	target, err := webTargetDir(buildDir, distName)
	if err != nil {
		return "", err
	}
	reset := fmt.Sprintf("rm -rf %s && mkdir -p %s", sshpool.ShellQuote(target), sshpool.ShellQuote(target))
	switch kind {
	case KindZip:
		return fmt.Sprintf("%s && unzip -o -q %s -d %s", reset, sshpool.ShellQuote(archivePath), sshpool.ShellQuote(target)), nil
	default:
		return fmt.Sprintf("%s && tar -xzf %s -C %s", reset, sshpool.ShellQuote(archivePath), sshpool.ShellQuote(target)), nil
	}
}

// SyncDirCommand 生成目录直传的远端同步命令：清空构建目录下的目标目录后原样复制上传目录。
func SyncDirCommand(remoteDir, buildDir, distName string) (string, error) {
	target, err := webTargetDir(buildDir, distName)
	if err != nil {
		return "", err
	}
	src := strings.TrimRight(remoteDir, "/")
	if src == "" {
		return "", errors.New("远端产物目录不能为空")
	}
	return fmt.Sprintf("rm -rf %s && mkdir -p %s && cp -a %s %s",
		sshpool.ShellQuote(target), sshpool.ShellQuote(target),
		sshpool.ShellQuote(src+"/."), sshpool.ShellQuote(target+"/")), nil
}
