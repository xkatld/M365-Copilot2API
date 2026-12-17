package web

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"unicode/utf8"

	"m365-copilot2api/internal/database"
)

const WHITELIST_KEY = "\x00whitelist"

func session_path(env, fallback string) string {
	if path := os.Getenv(env); path != "" {
		return path
	}
	return fallback
}

func session_sources() map[string]string {
	return map[string]string{
		"sessions": session_path("M365_SESSION_CACHE", filepath.Join(os.TempDir(), "m365-copilot2api-sessions.json")),
		"user_sessions": session_path("M365_USER_SESSION_CACHE", filepath.Join(os.TempDir(), "m365-copilot2api-user-sessions.json")),
		"session_mappings": session_path("M365_SESSION_CACHE", "sessions.json"),
		"conversations": session_path("M365_CONVERSATION_CACHE", "conversations.json"),
		"cache_stats": statsPath(),
	}
}

func migrate_sessions(tx *sql.Tx) error {
	if tx == nil {
		return fmt.Errorf("会话迁移缺少事务")
	}
	paths := session_sources()
	for table, path := range paths {
		shared := paths["sessions"] == paths["session_mappings"]
		if shared && table == "session_mappings" {
			continue
		}
		b, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		b = bytes.TrimSpace(b)
		if shared && table == "sessions" && bytes.HasPrefix(b, []byte("[")) {
			table = "session_mappings"
		}
		if err := migrate_session_table(tx, table, b); err != nil {
			return fmt.Errorf("迁移 %s 到 %s: %w", path, table, err)
		}
	}
	return nil
}

func migrate_session_table(tx *sql.Tx, table string, b []byte) error {
	if !utf8.Valid(b) {
		return fmt.Errorf("无效字符编码")
	}
	rows, err := session_rows(table, b)
	if err != nil {
		return err
	}
	if err := database.Replace(tx, table, rows); err != nil {
		return err
	}
	stored, err := database.Rows(tx, table)
	if err != nil {
		return err
	}
	if len(stored) != len(rows) {
		return fmt.Errorf("行数不符，预期 %d，实际 %d", len(rows), len(stored))
	}
	for key, value := range rows {
		if !bytes.Equal(stored[key], value) {
			return fmt.Errorf("写入内容不符")
		}
	}
	return nil
}

func session_object(b []byte) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') || !json.Valid(b) {
		return nil, fmt.Errorf("预期有效对象")
	}
	fields := make(map[string]json.RawMessage)
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("对象键重复")
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return nil, err
		}
		fields[key] = raw
	}
	return fields, nil
}

func session_rows(table string, b []byte) (map[string][]byte, error) {
	rows := make(map[string][]byte)
	if table == "session_mappings" {
		var list []json.RawMessage
		if err := json.Unmarshal(b, &list); err != nil || list == nil {
			return nil, fmt.Errorf("会话映射必须为数组")
		}
		for _, raw := range list {
			var binding sessionBinding
			if err := json.Unmarshal(raw, &binding); err != nil {
				return nil, err
			}
			if binding.SessionID == "" || rows[binding.SessionID] != nil {
				return nil, fmt.Errorf("会话标识为空或重复")
			}
			rows[binding.SessionID] = raw
		}
		return rows, nil
	}
	fields, err := session_object(b)
	if err != nil {
		return nil, err
	}
	switch table {
	case "cache_stats":
		var stats statsSnapshot
		if err := json.Unmarshal(b, &stats); err != nil {
			return nil, err
		}
		if stats.KeyStats == nil && (fields["total_requests"] == nil || string(fields["total_requests"]) == "null") {
			return nil, fmt.Errorf("统计快照缺少有效字段")
		}
		for _, entry := range stats.KeyStats {
			if entry == nil {
				return nil, fmt.Errorf("统计条目为空")
			}
		}
		rows["stats"] = b
		return rows, nil
	case "conversations":
		if nested, ok := fields["conversations"]; ok {
			if raw, ok := fields["whitelist"]; ok {
				var ids []string
				if err := json.Unmarshal(raw, &ids); err != nil || ids == nil {
					return nil, fmt.Errorf("白名单格式错误")
				}
				rows[WHITELIST_KEY] = raw
			}
			fields, err = session_object(nested)
			if err != nil {
				return nil, err
			}
		}
	}
	for key, raw := range fields {
		if err := validate_session_row(table, key, raw); err != nil {
			return nil, err
		}
		rows[key] = raw
	}
	return rows, nil
}

func validate_session_row(table, key string, raw []byte) error {
	if key == "" {
		return fmt.Errorf("记录键为空")
	}
	switch table {
	case "sessions":
		var v conversation
		if err := json.Unmarshal(raw, &v); err != nil || v.ID != key {
			return fmt.Errorf("会话记录或标识无效")
		}
	case "user_sessions":
		var v userSession
		if err := json.Unmarshal(raw, &v); err != nil || (v.ConversationID == "" && v.SessionID == "") {
			return fmt.Errorf("用户会话无效")
		}
	case "conversations":
		var v managedConversation
		if err := json.Unmarshal(raw, &v); err != nil || v.ID != key || key == WHITELIST_KEY {
			return fmt.Errorf("对话记录或标识无效")
		}
	default:
		return fmt.Errorf("未知会话表 %s", table)
	}
	return nil
}

func session_snapshot(table string, rows map[string][]byte) ([]byte, error) {
	if table == "cache_stats" {
		if len(rows) == 0 {
			return nil, os.ErrNotExist
		}
		if len(rows) != 1 || rows["stats"] == nil {
			return nil, fmt.Errorf("统计快照键无效")
		}
		_, err := session_rows(table, rows["stats"])
		return rows["stats"], err
	}
	if table == "session_mappings" {
		list := make([]json.RawMessage, 0, len(rows))
		for key, raw := range rows {
			var binding sessionBinding
			if err := json.Unmarshal(raw, &binding); err != nil || key == "" || binding.SessionID != key {
				return nil, fmt.Errorf("会话映射无效")
			}
			list = append(list, raw)
		}
		return json.Marshal(list)
	}
	items := make(map[string]json.RawMessage)
	var whitelist []string
	for key, raw := range rows {
		if table == "conversations" && key == WHITELIST_KEY {
			if err := json.Unmarshal(raw, &whitelist); err != nil || whitelist == nil {
				return nil, fmt.Errorf("白名单无效")
			}
			continue
		}
		if err := validate_session_row(table, key, raw); err != nil {
			return nil, err
		}
		items[key] = raw
	}
	if table == "conversations" {
		return json.Marshal(map[string]any{"conversations": items, "whitelist": whitelist})
	}
	return json.Marshal(items)
}

func read_session_data(table, path string, failure *error) ([]byte, error) {
	if !database.Active() {
		return os.ReadFile(path)
	}
	var rows map[string][]byte
	err := database.View(func(tx *sql.Tx) error {
		var err error
		rows, err = database.Rows(tx, table)
		return err
	})
	var b []byte
	if err == nil {
		b, err = session_snapshot(table, rows)
		if err == os.ErrNotExist {
			return nil, err
		}
	}
	if err != nil {
		*failure = fmt.Errorf("读取 %s 失败，禁止覆盖: %w", table, err)
		log.Print(*failure)
	}
	return b, err
}

func write_session_data(table string, b []byte, failure error) error {
	if failure != nil {
		return failure
	}
	rows, err := session_rows(table, b)
	if err != nil {
		return err
	}
	return database.Update(func(tx *sql.Tx) error {
		return database.Replace(tx, table, rows)
	})
}
