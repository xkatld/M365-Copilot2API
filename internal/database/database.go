package database

import (
	"bytes"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"

	_ "github.com/ncruces/go-sqlite3/driver"
	_ "github.com/ncruces/go-sqlite3/embed"
)

var connection atomic.Pointer[sql.DB]
var tables = strings.Fields("settings accounts account_tokens api_keys proxies proxy_bindings proxy_policies sessions user_sessions session_mappings conversations cache_stats admin_settings deployments")

func Active() bool { return connection.Load() != nil }

func Open(path string, migrate func(*sql.Tx) error) error {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(absolute), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(absolute, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	uri := url.URL{Scheme: "file", Path: filepath.ToSlash(absolute), RawQuery: "_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_txlock=immediate"}
	db, err := sql.Open("sqlite3", uri.String())
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	var mode string
	if err = db.QueryRow("PRAGMA journal_mode=WAL").Scan(&mode); err == nil && mode != "wal" {
		err = errors.New("无法启用预写日志")
	}
	if err == nil {
		err = transaction(db, func(tx *sql.Tx) error { return initialize(tx, migrate) })
	}
	if err != nil {
		db.Close()
		return err
	}
	if !connection.CompareAndSwap(nil, db) {
		db.Close()
		return errors.New("数据库已初始化")
	}
	return nil
}

func initialize(tx *sql.Tx, migrate func(*sql.Tx) error) error {
	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP)`); err != nil {
		return err
	}
	var version int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(version),0) FROM schema_migrations`).Scan(&version); err != nil {
		return err
	}
	if version > 1 {
		return fmt.Errorf("数据库版本过高: %d", version)
	}
	for _, table := range tables {
		if version == 0 {
			constraint := ""
			if table == "account_tokens" || table == "proxy_bindings" {
				constraint = ", FOREIGN KEY(id) REFERENCES accounts(id) DEFERRABLE INITIALLY DEFERRED"
			}
			if _, err := tx.Exec(`CREATE TABLE ` + table + ` (id TEXT PRIMARY KEY NOT NULL,value BLOB NOT NULL` + constraint + `) WITHOUT ROWID`); err != nil {
				return err
			}
		} else if _, err := tx.Exec(`SELECT id,value FROM ` + table + ` LIMIT 0`); err != nil {
			return err
		}
	}
	if version == 1 {
		return nil
	}
	if err := migrate(tx); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO schema_migrations(version) VALUES(1)`)
	return err
}

func Close() error {
	if db := connection.Load(); db != nil {
		return db.Close()
	}
	return nil
}

func transaction(db *sql.DB, fn func(*sql.Tx) error) error {
	if db == nil {
		return errors.New("数据库未打开")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func Update(fn func(*sql.Tx) error) error { return transaction(connection.Load(), fn) }

func View(fn func(*sql.Tx) error) error {
	db := connection.Load()
	if db == nil {
		return errors.New("数据库未打开")
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return fn(tx)
}

func validate(table string) error {
	for _, name := range tables {
		if name == table {
			return nil
		}
	}
	return fmt.Errorf("未知数据表: %s", table)
}

func Put(tx *sql.Tx, table, key string, value []byte) error {
	if err := validate(table); err != nil {
		return err
	}
	_, err := tx.Exec(`INSERT INTO `+table+` (id,value) VALUES(?,?) ON CONFLICT(id) DO UPDATE SET value=excluded.value WHERE value IS NOT excluded.value`, key, value)
	return err
}

func Get(tx *sql.Tx, table, key string) ([]byte, error) {
	if err := validate(table); err != nil {
		return nil, err
	}
	var value []byte
	err := tx.QueryRow(`SELECT value FROM `+table+` WHERE id=?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, os.ErrNotExist
	}
	return value, err
}

func Rows(tx *sql.Tx, table string) (map[string][]byte, error) {
	if err := validate(table); err != nil {
		return nil, err
	}
	rows, err := tx.Query(`SELECT id,value FROM ` + table + ` ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := map[string][]byte{}
	for rows.Next() {
		var key string
		var value []byte
		if err = rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, rows.Err()
}

func Replace(tx *sql.Tx, table string, rows map[string][]byte) error {
	old, err := Rows(tx, table)
	if err != nil {
		return err
	}
	for key, value := range rows {
		if prior, ok := old[key]; !ok || !bytes.Equal(prior, value) {
			if err = Put(tx, table, key, value); err != nil {
				return err
			}
		}
		delete(old, key)
	}
	for key := range old {
		if _, err = tx.Exec(`DELETE FROM `+table+` WHERE id=?`, key); err != nil {
			return err
		}
	}
	return nil
}

func Read(table, key string) (value []byte, err error) {
	err = View(func(tx *sql.Tx) error { var e error; value, e = Get(tx, table, key); return e })
	return
}

func Write(table, key string, value []byte) error {
	return Update(func(tx *sql.Tx) error { return Put(tx, table, key, value) })
}
