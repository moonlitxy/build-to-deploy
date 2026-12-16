package api

import (
	"fmt"
	"mime"
	"net/http"
	"os"

	"build-to-deploy/internal/pipeline"
)

// listArtifactBackups 列出本机保存的旧产物备份，不访问目标服务器
func (s *Server) listArtifactBackups(w http.ResponseWriter, r *http.Request) {
	list, err := pipeline.ListArtifactBackups(s.cfg)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// downloadArtifactBackup 下载指定应用的一份本地产物备份；只接受纯文件名，拒绝路径穿越
func (s *Server) downloadArtifactBackup(w http.ResponseWriter, r *http.Request) {
	appID := r.URL.Query().Get("appId")
	name := r.URL.Query().Get("name")
	_, full, err := pipeline.ArtifactBackupFile(s.cfg, appID, name)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	f, err := os.Open(full)
	if err != nil {
		writeErr(w, http.StatusBadRequest, fmt.Sprintf("打开备份文件失败: %v", err))
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, fmt.Sprintf("读取备份文件信息失败: %v", err))
		return
	}
	// 产物通常较大，交给 ServeContent 流式输出（支持 Range），不整份读入内存
	w.Header().Set("Content-Type", "application/octet-stream")
	if cd := mime.FormatMediaType("attachment", map[string]string{"filename": name}); cd != "" {
		w.Header().Set("Content-Disposition", cd)
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, info.ModTime(), f)
}

// deleteArtifactBackup 删除一份本地产物备份
func (s *Server) deleteArtifactBackup(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AppID string `json:"appId"`
		Name  string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := pipeline.DeleteArtifactBackup(s.cfg, req.AppID, req.Name); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// clearArtifactBackups 清空某个应用的本地产物备份
func (s *Server) clearArtifactBackups(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AppID string `json:"appId"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	removed, err := pipeline.ClearArtifactBackups(s.cfg, req.AppID)
	if err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}
