package auth

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"m365-copilot2api/internal/database"
)

type sqliteAccount struct {
	AccountToken
	Position     int `json:"position"`
	AccessToken  int `json:"accessToken,omitempty"`
	RefreshToken int `json:"refreshToken,omitempty"`
	ExpiresAt    int `json:"expiresAt,omitempty"`
	AutoProxy    int `json:"autoProxy,omitempty"`
	BoundProxy   int `json:"boundProxy,omitempty"`
}

type sqliteTokens struct {
	AccessToken  string    `json:"accessToken"`
	RefreshToken string    `json:"refreshToken"`
	ExpiresAt    time.Time `json:"expiresAt"`
}

type sqliteBinding struct {
	AutoProxy  bool   `json:"autoProxy"`
	BoundProxy string `json:"boundProxy"`
}

var cache_tables = [...]string{"accounts", "account_tokens", "proxy_bindings"}

func (s *Store) save_sqlite(tx *sql.Tx) error {
	var rows [len(cache_tables)]map[string][]byte
	for i := range rows {
		rows[i] = make(map[string][]byte, len(s.data.Accounts))
	}
	for pos, a := range s.data.Accounts {
		if strings.TrimSpace(a.ID) == "" || rows[0][a.ID] != nil {
			return errors.New("账号编号为空或重复")
		}
		enc, err := encryptRefreshToken(a.RefreshToken)
		if err != nil {
			return err
		}
		values := [...]any{
			sqliteAccount{AccountToken: a, Position: pos},
			sqliteTokens{a.AccessToken, enc, a.ExpiresAt},
			sqliteBinding{a.AutoProxy, a.BoundProxy},
		}
		for i, value := range values {
			rows[i][a.ID], err = json.Marshal(value)
			if err != nil {
				return err
			}
		}
	}
	for i, table := range cache_tables {
		if err := database.Replace(tx, table, rows[i]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) load_sqlite(tx *sql.Tx) error {
	var rows [len(cache_tables)]map[string][]byte
	for i, table := range cache_tables {
		data, err := database.Rows(tx, table)
		if err != nil {
			return err
		}
		rows[i] = data
		if len(data) != len(rows[0]) {
			return errors.New("账号关联表数量不一致")
		}
	}
	accounts := make([]AccountToken, len(rows[0]))
	for id := range rows[0] {
		meta := sqliteAccount{Position: -1}
		var tokens *sqliteTokens
		var binding *sqliteBinding
		for i, target := range [...]any{&meta, &tokens, &binding} {
			if err := json.Unmarshal(rows[i][id], target); err != nil {
				return err
			}
		}
		pos := meta.Position
		if strings.TrimSpace(id) == "" || meta.ID != id || tokens == nil || binding == nil ||
			pos < 0 || pos >= len(accounts) || accounts[pos].ID != "" {
			return errors.New("账号关联数据或顺序无效")
		}
		a := meta.AccountToken
		a.AccessToken, a.RefreshToken, a.ExpiresAt = tokens.AccessToken, tokens.RefreshToken, tokens.ExpiresAt
		a.AutoProxy, a.BoundProxy = binding.AutoProxy, binding.BoundProxy
		accounts[pos] = a
	}
	s.data.Accounts = accounts
	return nil
}

func MigrateSQLite(tx *sql.Tx) error {
	b, err := os.ReadFile(CachePath())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var source Store
	if err := json.Unmarshal(b, &source.data); err != nil {
		return err
	}
	if source.data.Accounts == nil {
		return errors.New("旧缓存缺少账号数组")
	}
	for i := range source.data.Accounts {
		a := &source.data.Accounts[i]
		if a.ID == "" {
			a.ID = a.OID
		}
		if a.OID == "" {
			a.OID = a.ID
		}
		if _, err := decryptRefreshToken(a.RefreshToken); err != nil {
			return err
		}
	}
	if err := source.save_sqlite(tx); err != nil {
		return err
	}
	var imported Store
	if err := imported.load_sqlite(tx); err != nil {
		return err
	}
	if len(imported.data.Accounts) != len(source.data.Accounts) {
		return errors.New("迁移账号数量不一致")
	}
	for i, a := range imported.data.Accounts {
		if a.ID != source.data.Accounts[i].ID {
			return errors.New("迁移账号编号不一致")
		}
	}
	return nil
}
