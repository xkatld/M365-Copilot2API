package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"m365-copilot2api/internal/outbound"
)

func proxy_id(raw string) string {
	hash := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(hash[:])
}

func (s *Server) proxy_summary(result map[string]any) {
	rows := outbound.ProxyPoolStatus()
	bound := map[string][]string{}
	waiting := 0
	if s.tokens != nil {
		required := s.proxy_required()
		for _, a := range s.tokens.List() {
			if a.BoundProxy != "" {
				bound[a.BoundProxy] = append(bound[a.BoundProxy], a.ID)
			} else if required && !a.ScheduleDisabled {
				waiting++
			}
		}
	}
	for _, row := range rows {
		raw, _ := row["url"].(string)
		row["id"] = proxy_id(raw)
		row["accounts"] = append([]string{}, bound[raw]...)
	}
	result["proxies"] = rows
	result["policy"] = s.settings.get().proxy_rules()
	result["waiting"] = waiting
}

func (s *Server) proxyPool(w http.ResponseWriter, r *http.Request) {
	action := r.URL.Query().Get("action")
	if r.Method == http.MethodPut && action == "check" {
		s.probe_proxies(r.Context(), true)
	}
	s.proxy_mu.Lock()
	defer s.proxy_mu.Unlock()
	s.settings.writer.Lock()
	defer s.settings.writer.Unlock()
	result := map[string]any{"ok": true}
	v := s.settings.get()
	policy := v.proxy_rules()
	current := []string{}
	for _, row := range outbound.ProxyPoolStatus() {
		if raw, ok := row["url"].(string); ok {
			current = append(current, raw)
		}
	}
	changed := false
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2<<20))
	switch r.Method {
	case http.MethodGet:
	case http.MethodPut:
		switch action {
		case "check":
		case "assign", "rebalance":
			if !policy.Enabled {
				writeOpenAIError(w, 400, "invalid_request_error", "请先开启自动分配")
				return
			}
			if err := s.schedule_proxies(action == "rebalance"); err != nil {
				writeOpenAIError(w, 500, "storage_error", "代理绑定保存失败")
				return
			}
		case "policy":
			if decoder.Decode(&policy) != nil || !policy.valid() {
				writeOpenAIError(w, 400, "invalid_request_error", "请检查分配模式与策略参数，检测间隔为10至86400秒")
				return
			}
			changed = true
		case "preview":
		default:
			writeOpenAIError(w, 400, "invalid_request_error", "不支持的代理操作")
			return
		}
		if action != "preview" {
			break
		}
		fallthrough
	case http.MethodPost:
		var body struct {
			URL  string   `json:"url"`
			URLs []string `json:"urls"`
		}
		if decoder.Decode(&body) != nil {
			writeOpenAIError(w, 400, "invalid_request_error", "请输入代理列表，请求大小不能超过2兆字节")
			return
		}
		if body.URL != "" {
			body.URLs = append(body.URLs, body.URL)
		}
		added, duplicates, issues := parse_proxy_import(body.URLs, current)
		if len(added)+duplicates+len(issues) == 0 {
			writeOpenAIError(w, 400, "invalid_request_error", "请输入代理地址")
			return
		}
		result["added"], result["duplicates"], result["failed"] = len(added), duplicates, len(issues)
		result["errors"] = append([]proxy_import_issue{}, issues...)
		if r.Method == http.MethodPut {
			jsonOut(w, result)
			return
		}
		current = append(current, added...)
		changed = len(added) > 0
	case http.MethodDelete:
		query := r.URL.Query()
		id := query.Get("id")
		raw := strings.TrimSpace(query.Get("url"))
		if query.Has("id") && (len(query["id"]) != 1 || id == "" || query.Has("url")) || id == "" && raw == "" {
			writeOpenAIError(w, 400, "invalid_request_error", "请指定一个代理")
			return
		}
		kept := []string{}
		for _, item := range current {
			if !changed && (id != "" && proxy_id(item) == id || id == "" && item == raw) {
				changed = true
				continue
			}
			kept = append(kept, item)
		}
		if !changed {
			writeOpenAIError(w, 404, "invalid_request_error", "代理不存在")
			return
		}
		current = kept
	default:
		writeOpenAIError(w, 405, "invalid_request_error", "不支持的请求方法")
		return
	}
	if changed {
		if r.Method == http.MethodPut {
			v.ProxyPolicy = &policy
		} else {
			v.ProxyPool = current
		}
		if err := validateSettings(v); err != nil {
			writeOpenAIError(w, 400, "invalid_request_error", err.Error())
			return
		}
		if err := s.settings.save_locked(v); err != nil {
			writeOpenAIError(w, 500, "storage_error", "代理配置保存失败")
			return
		}
		if r.Method != http.MethodPut {
			if err := outbound.ConfigurePool(current); err != nil {
				writeOpenAIError(w, 500, "proxy_error", "代理池加载失败")
				return
			}
		}
		s.assign_proxies()
		s.wake_proxy_loop()
	}
	s.proxy_summary(result)
	jsonOut(w, result)
}
