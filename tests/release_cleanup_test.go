package tests

import (
	"build-to-deploy/internal/api"
	"build-to-deploy/internal/store"
	"errors"
	"net/http"
	"os"
	"testing"
	"time"
)

func TestAPIReleaseDeleteAndCleanupProtection(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	eng := api.NewServerForTest(srv).Engine()
	h := srv.Handler()
	old := time.Now().AddDate(0, 0, -60)
	recent := time.Now().AddDate(0, 0, -1)
	add := func(id, status string, created time.Time) {
		t.Helper()
		r := &store.Release{ID: id, App: "demo", Tag: "v1.0.0", Image: "app/demo:v1.0.0", Status: status, CreatedAt: created}
		if err := eng.Store.Add(r); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(eng.LogPath(id), []byte("log-"+id), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	add("failed-old", store.StatusFailed, old)
	add("canceled-old", store.StatusCanceled, old)
	add("success-old", store.StatusSuccess, old)
	add("needs-old", store.StatusNeedsConfirm, old)
	add("failed-recent", store.StatusFailed, recent)

	rec := do(t, h, "DELETE", "/api/releases/failed-old", "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("删除失败记录 = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := eng.Store.Get("failed-old"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("记录应已删除: %v", err)
	}
	if _, err := os.Stat(eng.LogPath("failed-old")); !os.IsNotExist(err) {
		t.Fatalf("对应日志应已删除: %v", err)
	}

	for _, id := range []string{"success-old", "needs-old"} {
		rec = do(t, h, "DELETE", "/api/releases/"+id, "", nil)
		if rec.Code != http.StatusConflict {
			t.Fatalf("受保护记录 %s 应返回 409，实际 %d %s", id, rec.Code, rec.Body.String())
		}
		if _, err := eng.Store.Get(id); err != nil {
			t.Fatalf("受保护记录 %s 不应被删除: %v", id, err)
		}
	}

	rec = do(t, h, "POST", "/api/releases/cleanup", `{"appId":"demo","olderThanDays":30}`, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("批量清理 = %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		Removed int      `json:"removed"`
		Skipped int      `json:"skipped"`
		IDs     []string `json:"deletedIds"`
	}
	decode(t, rec, &result)
	if result.Removed != 1 || result.Skipped != 2 || len(result.IDs) != 1 || result.IDs[0] != "canceled-old" {
		t.Fatalf("批量清理结果不正确: %+v", result)
	}
	if _, err := eng.Store.Get("failed-recent"); err != nil {
		t.Fatalf("未超过时间范围的记录应保留: %v", err)
	}
	if _, err := os.Stat(eng.LogPath("canceled-old")); !os.IsNotExist(err) {
		t.Fatalf("批量清理应删除对应日志: %v", err)
	}
	if _, err := os.Stat(eng.LogPath("success-old")); err != nil {
		t.Fatalf("受保护记录的日志不应被删除: %v", err)
	}

	if rec = do(t, h, "POST", "/api/releases/cleanup", `{"appId":"bad$id"}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法 app 应 400，实际 %d", rec.Code)
	}
	if rec = do(t, h, "POST", "/api/releases/cleanup", `{"olderThanDays":-1}`, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("非法时间范围应 400，实际 %d", rec.Code)
	}
	if rec = do(t, h, "DELETE", "/api/releases/missing", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("删除不存在记录应 404，实际 %d", rec.Code)
	}
}

func TestAPIRetryReleaseValidation(t *testing.T) {
	srv, _, _, _ := newTestServer(t)
	eng := api.NewServerForTest(srv).Engine()
	h := srv.Handler()
	if err := eng.Store.Add(&store.Release{ID: "ok-1", App: "demo", Kind: "deploy", Tag: "v1", Image: "app/demo:v1", Status: store.StatusSuccess}); err != nil {
		t.Fatal(err)
	}
	rec := do(t, h, "POST", "/api/releases/ok-1/retry", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("成功记录不应允许重试: %d %s", rec.Code, rec.Body.String())
	}
	if err := eng.Store.Add(&store.Release{ID: "failed-no-stage", App: "demo", Kind: "deploy", Tag: "v2", Image: "app/demo:v2", Status: store.StatusFailed}); err != nil {
		t.Fatal(err)
	}
	rec = do(t, h, "POST", "/api/releases/failed-no-stage/retry", "", nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("缺少失败阶段应拒绝重试: %d %s", rec.Code, rec.Body.String())
	}
	if rec = do(t, h, "POST", "/api/releases/missing/retry", "", nil); rec.Code != http.StatusNotFound {
		t.Fatalf("不存在记录应 404，实际 %d", rec.Code)
	}
}
