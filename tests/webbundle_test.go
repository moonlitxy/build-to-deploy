package tests

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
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

// unixModeForTest 把 os.FileMode 转成 zip 中央目录里的 Unix st_mode。
// Go 的 zip writer 不支持写入设备节点（ModeCharDevice 会被当成普通文件），
// 因此测试写完后直接改 ExternalAttrs，模拟恶意打包工具产出的特殊条目。
func unixModeForTest(mode os.FileMode) uint32 {
	perm := uint32(mode.Perm())
	switch {
	case mode&os.ModeSymlink != 0:
		return 0xA000 | perm
	case mode&os.ModeCharDevice != 0:
		return 0x2000 | perm
	case mode&os.ModeDevice != 0:
		return 0x6000 | perm
	case mode&os.ModeNamedPipe != 0:
		return 0x1000 | perm
	case mode&os.ModeSocket != 0:
		return 0xC000 | perm
	default:
		return 0x8000 | perm
	}
}

func writeZipHeader(t *testing.T, p, name string, mode os.FileMode) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	h := &zip.FileHeader{Name: name, Method: zip.Store}
	h.SetMode(mode)
	w, err := zw.CreateHeader(h)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	// ExternalAttrs 位于中央目录头（PK\x01\x02）偏移 38 处的 4 字节小端整数
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	off := bytes.LastIndex(data, []byte("PK\x01\x02"))
	if off < 0 || off+42 > len(data) {
		t.Fatal("找不到 zip 中央目录头")
	}
	binary.LittleEndian.PutUint32(data[off+38:off+42], unixModeForTest(mode)<<16)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTarGzHeader(t *testing.T, p, name string, typflag byte) {
	t.Helper()
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	h := &tar.Header{Name: name, Mode: 0o644, Typeflag: typflag}
	if typflag == tar.TypeChar {
		h.Devmajor, h.Devminor = 1, 3
	}
	if err := tw.WriteHeader(h); err != nil {
		t.Fatal(err)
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

func TestWebBundleRejectsSpecialEntries(t *testing.T) {
	cases := []struct {
		name  string
		build func(p string)
		want  string
	}{
		{"tar fifo", func(p string) { writeTarGzHeader(t, p, "pipe", tar.TypeFifo) }, "已拒绝"},
		{"tar char device", func(p string) { writeTarGzHeader(t, p, "dev/null", tar.TypeChar) }, "已拒绝"},
		{"tar symlink", func(p string) { writeTarGzHeader(t, p, "link", tar.TypeSymlink) }, "已拒绝"},
		{"zip symlink", func(p string) { writeZipHeader(t, p, "link", os.ModeSymlink|0o777) }, "已拒绝"},
		{"zip device", func(p string) { writeZipHeader(t, p, "dev", os.ModeDevice|0o644) }, "已拒绝"},
		{"zip char device", func(p string) { writeZipHeader(t, p, "chardev", os.ModeCharDevice|0o644) }, "已拒绝"},
		{"zip fifo", func(p string) { writeZipHeader(t, p, "fifo", os.ModeNamedPipe|0o644) }, "已拒绝"},
		{"zip socket", func(p string) { writeZipHeader(t, p, "sock", os.ModeSocket|0o644) }, "已拒绝"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ext := ".tar.gz"
			if strings.HasPrefix(tc.name, "zip") {
				ext = ".zip"
			}
			p := filepath.Join(t.TempDir(), "entry"+ext)
			tc.build(p)
			if _, _, err := webbundle.Validate(p); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s 条目应被拒绝: %v", tc.name, err)
			}
		})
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
	if err != nil || !strings.Contains(cmd, "tar -xzf") || strings.Contains(cmd, "--no-same-owner") {
		t.Fatalf("tar 解压命令不正确: %s %v", cmd, err)
	}

	// 解压目录只能是单层目录名：带分隔符会被拼进更深路径，必须拒绝
	for _, bad := range []string{"a/b", `a\b`} {
		if _, err := webbundle.ExtractCommand(zipPath, "/data/build/demo", bad); err == nil {
			t.Fatalf("多层解压目录 %q 应被拒绝", bad)
		}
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

	// 空压缩包（空 zip 的魔数是 PK\x05\x06，应通过魔数校验后报“空”）
	empty := filepath.Join(dir, "empty.zip")
	writeZipFiles(t, empty, map[string]string{})
	if _, _, err := webbundle.Validate(empty); err == nil || !strings.Contains(err.Error(), "空") {
		t.Fatalf("空压缩包应报错: %v", err)
	}
}
