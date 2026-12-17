package web

import (
	"bytes"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"m365-copilot2api/internal/database"
)

const ADMIN_PASSWORD_KEY = "password"

var bcrypt_format = regexp.MustCompile(`^\$2[aby]\$[0-9]{2}\$[./A-Za-z0-9]{53}$`)

func validate_admin_data(data adminPasswordData) error {
	for _, hash := range append([]string{data.Hash}, data.History...) {
		if !bcrypt_format.MatchString(hash) {
			return errors.New("管理员密码或历史摘要格式错误")
		}
		if _, err := bcrypt.Cost([]byte(hash)); err != nil {
			return errors.New("管理员密码摘要参数错误")
		}
	}
	return nil
}

func decode_admin_data(b []byte) (adminPasswordData, error) {
	var data adminPasswordData
	if json.Unmarshal(b, &data) != nil {
		return data, errors.New("管理员密码记录损坏")
	}
	return data, validate_admin_data(data)
}

func read_admin_database() (adminPasswordData, error) {
	b, err := database.Read("admin_settings", ADMIN_PASSWORD_KEY)
	if err != nil {
		return adminPasswordData{}, err
	}
	return decode_admin_data(b)
}

func legacy_admin_rows() (map[string][]byte, error) {
	primary, legacy := adminPasswordPaths()
	for _, path := range []string{primary, legacy} {
		if path == "" {
			continue
		}
		b, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		text := strings.TrimSpace(string(b))
		var data adminPasswordData
		switch {
		case text == "" || !utf8.Valid(b):
			return nil, errors.New("管理员密码文件无效")
		case strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") || text == "null":
			data, err = decode_admin_data(b)
		case strings.HasPrefix(text, "$2"):
			data.Hash = text
			err = validate_admin_data(data)
		case path == primary && legacy != "":
			return nil, errors.New("管理员密码文件结构错误")
		default:
			data.Hash, err = hashPassword(text)
		}
		if err != nil {
			return nil, err
		}
		value, err := json.Marshal(data)
		return map[string][]byte{ADMIN_PASSWORD_KEY: value}, err
	}
	return nil, nil
}

func key_record_id(r *apiKeyRecord) (string, error) {
	if r.Raw != "" {
		hash := keyHash(r.Raw)
		if r.Hash != "" && r.Hash != hash {
			return "", errors.New("密钥摘要不匹配")
		}
		r.Hash, r.Raw = hash, ""
	}
	if hash, err := hex.DecodeString(r.Hash); err != nil || len(hash) != 32 {
		return "", errors.New("密钥摘要无效")
	}
	return r.ID, nil
}

func deployment_record_id(d *deployment) (string, error) {
	if strings.TrimSpace(d.Provider) == "" || strings.TrimSpace(d.Name) == "" {
		return "", errors.New("部署记录缺少服务商或名称")
	}
	return d.ID, nil
}

func admin_rows[T any](items []T, identify func(*T) (string, error)) (map[string][]byte, error) {
	rows := make(map[string][]byte, len(items))
	for i, item := range items {
		id, err := identify(&item)
		if err != nil {
			return nil, fmt.Errorf("记录 %d: %w", i, err)
		}
		if strings.TrimSpace(id) == "" || rows[id] != nil {
			return nil, fmt.Errorf("记录 %d 标识为空或重复", i)
		}
		rows[id], err = json.Marshal(item)
		if err != nil {
			return nil, err
		}
	}
	return rows, nil
}

func legacy_list_rows[T any](path, field string, identify func(*T) (string, error)) (map[string][]byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var obj map[string]json.RawMessage
	var items []T
	if !utf8.Valid(b) || json.Unmarshal(b, &obj) != nil || json.Unmarshal(obj[field], &items) != nil || items == nil {
		return nil, fmt.Errorf("%s 列表结构错误", field)
	}
	return admin_rows(items, identify)
}

func migrate_admin_table(tx *sql.Tx, table string, rows map[string][]byte) error {
	if rows == nil {
		return nil
	}
	if err := database.Replace(tx, table, rows); err != nil {
		return err
	}
	actual, err := database.Rows(tx, table)
	if err != nil {
		return err
	}
	if len(actual) != len(rows) {
		return fmt.Errorf("迁移数量不符: 预期 %d 实际 %d", len(rows), len(actual))
	}
	for id, value := range rows {
		if !bytes.Equal(actual[id], value) {
			return errors.New("迁移内容不符")
		}
	}
	return nil
}

func migrate_admin(tx *sql.Tx) error {
	if tx == nil {
		return errors.New("缺少迁移事务")
	}
	keys, err := legacy_list_rows(api_keys_path(), "keys", key_record_id)
	if err != nil {
		return fmt.Errorf("api_keys: %w", err)
	}
	settings, err := legacy_admin_rows()
	if err != nil {
		return fmt.Errorf("admin_settings: %w", err)
	}
	items, err := legacy_list_rows(deployments_path(), "items", deployment_record_id)
	if err != nil {
		return fmt.Errorf("deployments: %w", err)
	}
	for table, rows := range map[string]map[string][]byte{"api_keys": keys, "admin_settings": settings, "deployments": items} {
		if err := migrate_admin_table(tx, table, rows); err != nil {
			return fmt.Errorf("%s: %w", table, err)
		}
	}
	return nil
}

func load_admin_list[T any](table string, identify func(*T) (string, error)) ([]T, error) {
	var rows map[string][]byte
	err := database.View(func(tx *sql.Tx) error {
		var err error
		rows, err = database.Rows(tx, table)
		return err
	})
	if err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(rows))
	for id := range rows {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	items := make([]T, len(ids))
	for i, id := range ids {
		if err := json.Unmarshal(rows[id], &items[i]); err != nil {
			return nil, err
		}
		if key, err := identify(&items[i]); err != nil || key != id || strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("%s 记录损坏", table)
		}
	}
	return items, nil
}

func save_admin_list[T any](table string, items []T, identify func(*T) (string, error)) error {
	rows, err := admin_rows(items, identify)
	if err != nil {
		return err
	}
	return database.Update(func(tx *sql.Tx) error {
		return database.Replace(tx, table, rows)
	})
}
