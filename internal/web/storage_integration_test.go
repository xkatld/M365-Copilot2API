package web

import (
	"database/sql"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"m365-copilot2api/internal/auth"
	"m365-copilot2api/internal/database"
)

func TestStorageIsolation(t *testing.T) {
	if phase := os.Getenv("TEST_SQLITE_PHASE"); phase != "" {
		if os.Getenv("M365_DATA_DIR") != os.Getenv("HOME") || !strings.HasPrefix(filepath.Base(filepath.Dir(os.Getenv("HOME"))), "TestStorageIsolation") {
			t.Fatal("非隔离路径")
		}
		storage_phase(t, phase)
		return
	}
	dir := t.TempDir()
	write := func(name, value string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	run := func(phase string) {
		cmd := exec.Command(os.Args[0], "-test.run=^TestStorageIsolation$", "-test.v")
		cmd.Dir = dir
		cmd.Env = []string{"HOME=" + dir, "M365_DATA_DIR=" + dir, "TMPDIR=" + dir, "TEST_SQLITE_PHASE=" + phase, "M365_API_KEYS=" + filepath.Join(dir, "api-keys.json")}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%s: %v %s", phase, err, out)
		}
		t.Log(phase)
	}
	write("settings.json", `{"chatTimeoutSeconds":121,"proxyPool":["http://127.0.0.1:8123"]}`)
	write("accounts.json", `{"accounts":[{"id":"sample","accessToken":"fixture"}]}`)
	write("api-keys.json", `{`)
	run("回滚")
	write("api-keys.json", `{"keys":[]}`)
	run("迁移与并发写入")
	run("重启")
}

func storage_phase(t *testing.T, phase string) {
	err := OpenStorage()
	if phase == "回滚" {
		if err == nil || !strings.Contains(err.Error(), "api_keys") {
			t.Fatalf("未触发预期迁移错误: %v", err)
		}
		db, e := sql.Open("sqlite3", "m365.db")
		if e != nil {
			t.Fatal(e)
		}
		defer db.Close()
		var n int
		if e = db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table'`).Scan(&n); e != nil || n != 0 {
			t.Fatalf("回滚失败 %d %v", n, e)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	store, err := auth.OpenStore("")
	if err != nil {
		t.Fatal(err)
	}
	acc, ok := store.Get("sample")
	if !ok || acc.AccessToken != "fixture" {
		t.Fatal("账号迁移失败")
	}
	s := &Server{settings: openSettingsStore(), tokens: store}
	v := s.settings.get()
	if len(v.ProxyPool) != 1 || v.ProxyPool[0] != "http://127.0.0.1:8123" {
		t.Fatal("代理池未恢复")
	}
	if phase == "重启" {
		if v.ChatTimeoutSeconds != 135 || v.ImageTimeoutSeconds != 145 || acc.BoundProxy != v.ProxyPool[0] || !acc.AutoProxy {
			t.Fatal("重启后配置或代理绑定丢失")
		}
		return
	}
	if v.ChatTimeoutSeconds != 121 {
		t.Fatal("原配置迁移失败")
	}
	if err := store.AssignProxies(map[string]string{"sample": v.ProxyPool[0]}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for _, body := range []string{`{"chatTimeoutSeconds":135}`, `{"imageTimeoutSeconds":145}`} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			s.adminSettings(w, httptest.NewRequest("PUT", "/api/admin/settings", strings.NewReader(body)))
			if w.Code != 200 {
				t.Errorf("设置保存失败 %d", w.Code)
			}
		}()
	}
	wg.Wait()
}
