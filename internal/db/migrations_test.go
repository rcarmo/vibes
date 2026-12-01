package db

import (
	"database/sql"
	"path/filepath"
	"testing"
)

func TestParityMigrationsFreshAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parity.db")
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	version := 0
	if err := database.QueryRow("SELECT version FROM schema_version").Scan(&version); err != nil {
		t.Fatal(err)
	}
	if schemaVersion != 18 {
		t.Fatalf("Go durability version = %d, want 18", schemaVersion)
	}
	if version != 18 {
		t.Fatalf("database schema version = %d", version)
	}
	tables := []string{"chat_sessions", "chat_session_backends", "model_preferences", "session_plans", "followup_queue", "keychain_meta", "keychain_entries", "environment_overrides", "prompt_receipts", "compaction_operations", "instance_settings", "active_turns", "turn_events", "session_plan_receipts"}
	for _, table := range tables {
		var count int
		if err := database.QueryRow("SELECT COUNT(*) FROM sqlite_schema WHERE type='table' AND name=?", table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Errorf("missing table %s", table)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if err := database.QueryRow("SELECT COUNT(*) FROM chat_sessions WHERE id='default'").Scan(&version); err != nil || version != 1 {
		t.Fatalf("default session = %d, err=%v", version, err)
	}
}

func TestMigrateV4ToParityRepairsArchivedMetadata(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL); INSERT INTO schema_version VALUES(4); CREATE TABLE chat_sessions(id TEXT PRIMARY KEY,name TEXT,parent_id TEXT,archived INTEGER,pinned INTEGER,created_at TEXT,updated_at TEXT); INSERT INTO chat_sessions VALUES('old','Old',NULL,1,0,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	raw.Close()
	// Restore a genuine v4 base before applying v5+. This fixture intentionally
	// tests partial legacy sessions and idempotent v15 archive metadata repair.
	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = raw.Exec(`CREATE TABLE interactions(id INTEGER PRIMARY KEY AUTOINCREMENT,timestamp DATETIME,data JSON,type TEXT,thread_id INTEGER,agent_id TEXT); CREATE TABLE media(id INTEGER PRIMARY KEY,filename TEXT,content_type TEXT,data BLOB,thumbnail BLOB,metadata JSON,created_at DATETIME); CREATE TABLE whitelist(id INTEGER PRIMARY KEY,pattern TEXT,description TEXT,created_at DATETIME); CREATE TABLE settings(key TEXT PRIMARY KEY,value JSON,updated_at DATETIME); CREATE TABLE thread_metadata(thread_id INTEGER PRIMARY KEY,backend JSON,backend_generation INTEGER,updated_at DATETIME); CREATE TABLE local_service_audit(id INTEGER PRIMARY KEY,timestamp DATETIME,type TEXT,provider_id TEXT,session_id TEXT,method TEXT,request_id TEXT,target TEXT,decision TEXT,reason TEXT,bytes INTEGER,metadata JSON); DROP TABLE chat_sessions; CREATE TABLE chat_sessions(id TEXT PRIMARY KEY,name TEXT,parent_id TEXT,archived INTEGER,pinned INTEGER,created_at TEXT,updated_at TEXT); INSERT INTO chat_sessions VALUES('old','Old',NULL,1,0,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)`)
	rows, _ := raw.Query(`SELECT name FROM pragma_table_info('chat_sessions')`)
	for rows.Next() {
		var name string
		rows.Scan(&name)
		if name == "archived_at" {
			t.Fatal("legacy fixture unexpectedly already upgraded")
		}
	}
	rows.Close()
	raw.Close()
	database, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var source string
	var archivedAt sql.NullString
	if err := database.QueryRow("SELECT archived_at, archived_at_source FROM chat_sessions WHERE id='old'").Scan(&archivedAt, &source); err != nil {
		t.Fatal(err)
	}
	if !archivedAt.Valid || archivedAt.String == "" || source != "migration-observed" {
		t.Fatalf("archive repair: %q %q", archivedAt.String, source)
	}
}

func TestRejectNewerSchemaWithoutMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "newer.db")
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = raw.Exec(`CREATE TABLE schema_version(version INTEGER NOT NULL); INSERT INTO schema_version VALUES(99)`)
	raw.Close()
	if err != nil {
		t.Fatal(err)
	}
	if database, err := Open(path); err == nil {
		database.Close()
		t.Fatal("newer schema accepted")
	}
	var version int
	raw, err = sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if err := raw.QueryRow("SELECT MAX(version) FROM schema_version").Scan(&version); err != nil || version != 99 {
		t.Fatalf("newer schema changed: %d, %v", version, err)
	}
}
