package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"m365-copilot2api/internal/database"
)

type ProxyRecord struct {
	URL   string `json:"url"`
	Index *int   `json:"index"`
}

func legacy_settings() (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(settingsPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(data) || json.Unmarshal(data, &fields) != nil || fields == nil {
		return nil, fmt.Errorf("旧设置必须为有效的 JSON 对象")
	}
	return fields, nil
}

func legacy_settings_env() error {
	fields, err := legacy_settings()
	if err != nil {
		return err
	}
	for key, env := range map[string]string{"tokenCachePath": "M365_TOKEN_CACHE", "sessionCachePath": "M365_SESSION_CACHE"} {
		raw, found := fields[key]
		if !found {
			continue
		}
		var path string
		if json.Unmarshal(raw, &path) != nil || string(raw) == "null" {
			return fmt.Errorf("旧设置 %s 路径无效", key)
		}
		if _, exists := os.LookupEnv(env); !exists && strings.TrimSpace(path) != "" {
			if err := os.Setenv(env, path); err != nil {
				return err
			}
		}
	}
	return nil
}

func settings_fields(v runtimeSettings) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	err = json.Unmarshal(data, &fields)
	return fields, err
}

func decode_settings(fields map[string]json.RawMessage) (runtimeSettings, error) {
	v := defaultRuntimeSettings()
	for key, value := range fields {
		if string(value) == "null" && key != "modelMappings" && key != "proxyPolicy" && key != "proxyPool" {
			return v, fmt.Errorf("设置 %s 不能为空", key)
		}
	}
	data, err := json.Marshal(fields)
	if err != nil {
		return v, err
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return v, err
	}
	return v, validateSettings(v)
}

func proxy_rows(pool []string) (map[string][]byte, error) {
	rows := make(map[string][]byte, len(pool))
	for i, raw := range pool {
		id := proxy_id(raw)
		if strings.TrimSpace(raw) == "" || rows[id] != nil {
			return nil, fmt.Errorf("代理地址为空或重复")
		}
		data, err := json.Marshal(ProxyRecord{URL: raw, Index: &i})
		if err != nil {
			return nil, err
		}
		rows[id] = data
	}
	return rows, nil
}

func load_settings(tx *sql.Tx) (runtimeSettings, error) {
	var empty runtimeSettings
	rows, err := database.Rows(tx, "settings")
	if err != nil {
		return empty, err
	}
	fields := make(map[string]json.RawMessage, len(rows)+2)
	for key, data := range rows {
		if strings.EqualFold(key, "proxyPool") || strings.EqualFold(key, "proxyPolicy") {
			return empty, fmt.Errorf("代理设置未分表")
		}
		fields[key] = data
	}
	policies, err := database.Rows(tx, "proxy_policies")
	if err != nil {
		return empty, err
	}
	if len(policies) != 0 {
		if len(policies) != 1 || policies["default"] == nil || string(policies["default"]) == "null" {
			return empty, fmt.Errorf("代理策略结构无效")
		}
		fields["proxyPolicy"] = policies["default"]
	}
	proxies, err := database.Rows(tx, "proxies")
	if err != nil {
		return empty, err
	}
	pool := make([]string, len(proxies))
	for id, data := range proxies {
		var row ProxyRecord
		if json.Unmarshal(data, &row) != nil || row.Index == nil || *row.Index < 0 || *row.Index >= len(pool) || pool[*row.Index] != "" || strings.TrimSpace(row.URL) == "" || proxy_id(row.URL) != id {
			return empty, fmt.Errorf("代理记录结构无效")
		}
		pool[*row.Index] = row.URL
	}
	if len(pool) > 0 {
		fields["proxyPool"], err = json.Marshal(pool)
		if err != nil {
			return empty, err
		}
	}
	return decode_settings(fields)
}

func write_settings(tx *sql.Tx, before, after map[string]json.RawMessage, v runtimeSettings) error {
	for key, data := range after {
		if key == "proxyPool" || key == "proxyPolicy" || key == "autoStart" || bytes.Equal(before[key], data) {
			continue
		}
		if err := database.Put(tx, "settings", key, data); err != nil {
			return err
		}
	}
	if !bytes.Equal(before["proxyPool"], after["proxyPool"]) {
		rows, err := proxy_rows(v.ProxyPool)
		if err != nil {
			return err
		}
		if err := database.Replace(tx, "proxies", rows); err != nil {
			return err
		}
	}
	if !bytes.Equal(before["proxyPolicy"], after["proxyPolicy"]) {
		rows := map[string][]byte{}
		if v.ProxyPolicy != nil {
			rows["default"] = after["proxyPolicy"]
		}
		return database.Replace(tx, "proxy_policies", rows)
	}
	return nil
}

func persist_settings(old, next runtimeSettings) error {
	before, err := settings_fields(old)
	if err != nil {
		return err
	}
	after, err := settings_fields(next)
	if err != nil {
		return err
	}
	return database.Update(func(tx *sql.Tx) error {
		return write_settings(tx, before, after, next)
	})
}

func migrate_settings(tx *sql.Tx) error {
	fields, err := legacy_settings()
	if err != nil || fields == nil {
		return err
	}
	v, err := decode_settings(fields)
	if err != nil {
		return err
	}
	delete(fields, "autoStart")
	if err := write_settings(tx, nil, fields, v); err != nil {
		return err
	}
	delete(fields, "proxyPool")
	delete(fields, "proxyPolicy")
	rows, err := database.Rows(tx, "settings")
	if err != nil {
		return err
	}
	if len(rows) != len(fields) {
		return fmt.Errorf("设置迁移数量不符")
	}
	for key, data := range fields {
		if !bytes.Equal(data, rows[key]) {
			return fmt.Errorf("设置 %s 迁移不符", key)
		}
	}
	loaded, err := load_settings(tx)
	if err != nil {
		return err
	}
	expected, err := settings_fields(v)
	if err != nil {
		return err
	}
	actual, err := settings_fields(loaded)
	if err != nil {
		return err
	}
	for _, key := range []string{"proxyPool", "proxyPolicy"} {
		if !bytes.Equal(expected[key], actual[key]) {
			return fmt.Errorf("%s 迁移数量或内容不符", key)
		}
	}
	return nil
}
