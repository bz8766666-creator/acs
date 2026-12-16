package db

import (
	"context"
	"encoding/json"

	"github.com/Autumn-27/artex/internal/secretbox"
)

// EncryptLegacySecrets migrates existing plaintext credential values to the
// application-encrypted representation. It is idempotent and called once at
// startup after the process secret key is installed.
func (d *DB) EncryptLegacySecrets() error {
	if !secretbox.Enabled() {
		return nil
	}
	return d.EncryptLegacySecretsContext(context.Background())
}

func (d *DB) EncryptLegacySecretsContext(ctx context.Context) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck

	type update struct {
		id  int64
		val string
	}
	// LLM profile API keys.
	rows, err := tx.QueryContext(ctx, `SELECT id, COALESCE(api_key,'') FROM llm_profiles WHERE COALESCE(api_key,'') <> ''`)
	if err != nil {
		return err
	}
	var llmUpdates []update
	for rows.Next() {
		var u update
		if err := rows.Scan(&u.id, &u.val); err != nil {
			rows.Close()
			return err
		}
		enc, err := secretbox.EncryptString(u.val)
		if err != nil {
			rows.Close()
			return err
		}
		if enc != u.val {
			u.val = enc
			llmUpdates = append(llmUpdates, u)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, u := range llmUpdates {
		if _, err := tx.ExecContext(ctx, `UPDATE llm_profiles SET api_key=$2 WHERE id=$1`, u.id, u.val); err != nil {
			return err
		}
	}

	type jsonUpdate struct {
		key string
		val string
	}
	// Notification channel configs, MCP server env and custom tool exec specs.
	for _, q := range []struct {
		table, column, keyColumn string
	}{
		{"notification_channels", "config", "id"},
		{"mcp_servers", "env", "id"},
		{"tools", "exec", "key"},
	} {
		rows, err := tx.QueryContext(ctx, `SELECT `+q.keyColumn+`::text, `+q.column+`::text FROM `+q.table)
		if err != nil {
			return err
		}
		var updates []jsonUpdate
		for rows.Next() {
			var u jsonUpdate
			if err := rows.Scan(&u.key, &u.val); err != nil {
				rows.Close()
				return err
			}
			enc, err := secretbox.EncryptJSON(json.RawMessage(u.val))
			if err != nil {
				rows.Close()
				return err
			}
			if string(enc) != u.val {
				u.val = string(enc)
				updates = append(updates, u)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, u := range updates {
			if _, err := tx.ExecContext(ctx, `UPDATE `+q.table+` SET `+q.column+`=$2::jsonb WHERE `+q.keyColumn+`=$1`, u.key, u.val); err != nil {
				return err
			}
		}
	}

	// Sensitive settings.
	rows, err = tx.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return err
	}
	type settingUpdate struct{ key, val string }
	var settingUpdates []settingUpdate
	for rows.Next() {
		var key, val string
		if err := rows.Scan(&key, &val); err != nil {
			rows.Close()
			return err
		}
		if !isSensitiveSettingKey(key) {
			continue
		}
		enc, err := secretbox.EncryptString(val)
		if err != nil {
			rows.Close()
			return err
		}
		if enc != val {
			settingUpdates = append(settingUpdates, settingUpdate{key: key, val: enc})
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, u := range settingUpdates {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value=$2 WHERE key=$1`, u.key, u.val); err != nil {
			return err
		}
	}
	return tx.Commit()
}
