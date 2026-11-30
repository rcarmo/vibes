package db

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

type KeychainEntry struct {
	Name      string `json:"name"`
	Type      string `json:"type"`
	Username  string `json:"username,omitempty"`
	Secret    string `json:"secret,omitempty"`
	UserNote  string `json:"user_note,omitempty"`
	AgentNote string `json:"agent_note,omitempty"`
}

func keychainKey(db *DB) ([]byte, error) {
	var raw []byte
	err := db.QueryRow(`SELECT value FROM keychain_meta WHERE name='master_key'`).Scan(&raw)
	if err == nil {
		return raw, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	key := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	if _, err := db.Exec(`INSERT INTO keychain_meta(name,value) VALUES('master_key',?)`, key); err != nil {
		return nil, err
	}
	return key, nil
}

func seal(key, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return gcm.Seal(nonce, nonce, plaintext, nil), nil
}
func open(key, ciphertext []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	if len(ciphertext) < gcm.NonceSize() {
		return nil, errors.New("invalid encrypted value")
	}
	return gcm.Open(nil, ciphertext[:gcm.NonceSize()], ciphertext[gcm.NonceSize():], nil)
}

func (db *DB) ListKeychainEntries() ([]KeychainEntry, error) {
	rows, err := db.Query(`SELECT name,type,COALESCE(username,''),COALESCE(user_note,''),COALESCE(agent_note,'') FROM keychain_entries ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := []KeychainEntry{}
	for rows.Next() {
		var item KeychainEntry
		if err := rows.Scan(&item.Name, &item.Type, &item.Username, &item.UserNote, &item.AgentNote); err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}
func (db *DB) PutKeychainEntry(entry KeychainEntry) error {
	key, err := keychainKey(db)
	if err != nil {
		return err
	}
	ciphertext, err := seal(key, []byte(entry.Secret))
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO keychain_entries(name,type,username,secret_encrypted,user_note,agent_note) VALUES(?,?,?,?,?,?) ON CONFLICT(name) DO UPDATE SET type=excluded.type,username=excluded.username,secret_encrypted=excluded.secret_encrypted,user_note=excluded.user_note,agent_note=excluded.agent_note,updated_at=CURRENT_TIMESTAMP`, entry.Name, entry.Type, entry.Username, ciphertext, entry.UserNote, entry.AgentNote)
	return err
}
func (db *DB) RevealKeychainEntry(name string) (KeychainEntry, error) {
	var item KeychainEntry
	var ciphertext []byte
	if err := db.QueryRow(`SELECT name,type,COALESCE(username,''),secret_encrypted,COALESCE(user_note,''),COALESCE(agent_note,'') FROM keychain_entries WHERE name=?`, name).Scan(&item.Name, &item.Type, &item.Username, &ciphertext, &item.UserNote, &item.AgentNote); err != nil {
		return item, err
	}
	key, err := keychainKey(db)
	if err != nil {
		return item, err
	}
	plain, err := open(key, ciphertext)
	if err != nil {
		return item, err
	}
	item.Secret = string(plain)
	return item, nil
}
func (db *DB) DeleteKeychainEntry(name string) error {
	_, err := db.Exec(`DELETE FROM keychain_entries WHERE name=?`, name)
	return err
}
func (db *DB) ResolveKeychainText(text string) (string, error) {
	items, err := db.ListKeychainEntries()
	if err != nil {
		return "", err
	}
	for _, item := range items {
		if !strings.Contains(text, "keychain:"+item.Name) {
			continue
		}
		entry, err := db.RevealKeychainEntry(item.Name)
		if err != nil {
			return "", err
		}
		text = strings.ReplaceAll(text, "keychain:"+item.Name+":username", entry.Username)
		text = strings.ReplaceAll(text, "keychain:"+item.Name+":user", entry.Username)
		text = strings.ReplaceAll(text, "keychain:"+item.Name+":secret", entry.Secret)
		text = strings.ReplaceAll(text, "keychain:"+item.Name+":password", entry.Secret)
		text = strings.ReplaceAll(text, "keychain:"+item.Name+":token", entry.Secret)
		text = strings.ReplaceAll(text, "keychain:"+item.Name, entry.Secret)
	}
	return text, nil
}

func (db *DB) KeychainEnvironment(text string) (map[string]string, error) {
	items, err := db.ListKeychainEntries()
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, item := range items {
		name := envNameForKeychain(item.Name)
		if name == "" || (!containsReference(text, name) && !containsToken(text, "keychain:"+item.Name)) {
			continue
		}
		entry, err := db.RevealKeychainEntry(item.Name)
		if err != nil {
			return nil, err
		}
		out[name] = entry.Secret
		if strings.Contains(text, "keychain:"+item.Name) {
			text = strings.ReplaceAll(text, "keychain:"+item.Name+":username", entry.Username)
			text = strings.ReplaceAll(text, "keychain:"+item.Name+":user", entry.Username)
			text = strings.ReplaceAll(text, "keychain:"+item.Name+":secret", entry.Secret)
			text = strings.ReplaceAll(text, "keychain:"+item.Name+":password", entry.Secret)
			text = strings.ReplaceAll(text, "keychain:"+item.Name+":token", entry.Secret)
			text = strings.ReplaceAll(text, "keychain:"+item.Name, entry.Secret)
		}
	}
	return out, nil
}
func containsReference(text, name string) bool {
	return len(name) > 0 && (containsToken(text, "$"+name) || containsToken(text, "${"+name+"}"))
}
func containsToken(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
func envNameForKeychain(name string) string {
	b := []byte{}
	for _, r := range name {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || (r == '_') {
			if r >= 'a' && r <= 'z' {
				r -= 32
			}
			b = append(b, byte(r))
		} else if r == '/' || r == '-' || r == '.' {
			b = append(b, '_')
		}
	}
	if len(b) == 0 || (b[0] >= '0' && b[0] <= '9') {
		return ""
	}
	return string(b)
}
func keychainFingerprint(name, value string) string {
	sum := sha256.Sum256([]byte(name + "\x00" + value))
	raw, _ := json.Marshal(sum)
	return string(raw)
}
