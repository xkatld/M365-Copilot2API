package web

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gopkg.in/yaml.v3"
	"m365-copilot2api/internal/auth"
	"m365-copilot2api/internal/database"
)

type StorageConfig struct {
	Listen   string `yaml:"listen"`
	DataDir  string `yaml:"data_dir"`
	Database string `yaml:"database"`
}

func OpenStorage() error {
	cfg := StorageConfig{Database: "m365.db"}
	raw, err := os.ReadFile("config.yaml")
	if err == nil {
		if err = yaml.Unmarshal(raw, &cfg); err != nil {
			return fmt.Errorf("启动配置无效: %w", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if cfg.DataDir != "" {
		if err = os.Setenv("M365_DATA_DIR", cfg.DataDir); err != nil {
			return err
		}
	} else {
		cfg.DataDir = filepath.Dir(settingsPath())
	}
	if cfg.Listen != "" {
		if err = os.Setenv("M365_LISTEN", cfg.Listen); err != nil {
			return err
		}
	}
	if strings.TrimSpace(cfg.Database) == "" {
		return errors.New("数据库文件名不能为空")
	}
	if !filepath.IsAbs(cfg.Database) {
		cfg.Database = filepath.Join(cfg.DataDir, cfg.Database)
	}
	return database.Open(cfg.Database, migrate_storage)
}

func migrate_storage(tx *sql.Tx) error {
	if err := legacy_settings_env(); err != nil {
		return fmt.Errorf("旧配置解析失败: %w", err)
	}
	steps := []struct {
		name string
		run  func(*sql.Tx) error
	}{
		{"系统配置与代理", migrate_settings},
		{"账号与绑定", auth.MigrateSQLite},
		{"密钥与管理配置", migrate_admin},
		{"会话及统计", migrate_sessions},
	}
	for _, step := range steps {
		if err := step.run(tx); err != nil {
			return fmt.Errorf("%s迁移失败: %w", step.name, err)
		}
	}
	return nil
}
