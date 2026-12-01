package db

import (
	"database/sql"
	"fmt"
	"log/slog"
)

// schemaVersion starts from Python main's schema 16 and adds Go-owned durable
// turn-event sequencing plus revision-safe session-plan receipts.
const schemaVersion = 18

type migrationExec interface {
	Exec(query string, args ...any) (sql.Result, error)
	QueryRow(query string, args ...any) *sql.Row
}

func (db *DB) migrate() error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS schema_version (version INTEGER NOT NULL)`); err != nil {
		return err
	}
	var current int
	if err := tx.QueryRow("SELECT COALESCE(MAX(version), 0) FROM schema_version").Scan(&current); err != nil {
		return err
	}
	if current > schemaVersion {
		return fmt.Errorf("database schema %d is newer than supported version %d", current, schemaVersion)
	}
	if current == schemaVersion {
		return tx.Commit()
	}
	slog.Info("running migrations", "from", current, "to", schemaVersion)

	steps := []struct {
		version int
		migrate func(migrationExec) error
	}{
		{1, migrateV1}, {2, migrateV2}, {3, migrateV3}, {4, migrateV4},
		{5, migrateV5}, {6, migrateV6}, {7, migrateV7}, {8, migrateV8},
		{9, migrateV9}, {10, migrateV10}, {11, migrateV11}, {12, migrateV12},
		{13, migrateV13}, {15, migrateV15}, {16, migrateV16}, {17, migrateV17}, {18, migrateV18},
	}
	for _, step := range steps {
		if current < step.version {
			if err := step.migrate(tx); err != nil {
				return fmt.Errorf("migrate v%d: %w", step.version, err)
			}
		}
	}
	if _, err := tx.Exec("DELETE FROM schema_version"); err != nil {
		return err
	}
	if _, err := tx.Exec("INSERT INTO schema_version (version) VALUES (?)", schemaVersion); err != nil {
		return err
	}
	return tx.Commit()
}

func execMigration(exec migrationExec, stmts ...string) error {
	for _, stmt := range stmts {
		if _, err := exec.Exec(stmt); err != nil {
			return err
		}
	}
	return nil
}

func migrateV1(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS interactions (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME DEFAULT (datetime('now')),
			data JSON NOT NULL,
			type TEXT GENERATED ALWAYS AS (json_extract(data, '$.type')) STORED,
			thread_id INTEGER GENERATED ALWAYS AS (json_extract(data, '$.thread_id')) STORED,
			agent_id TEXT GENERATED ALWAYS AS (json_extract(data, '$.agent_id')) STORED
		)`,
		`CREATE INDEX IF NOT EXISTS idx_interactions_type ON interactions(type)`,
		`CREATE INDEX IF NOT EXISTS idx_interactions_thread ON interactions(thread_id)`,
		`CREATE INDEX IF NOT EXISTS idx_interactions_agent ON interactions(agent_id)`,
		`CREATE INDEX IF NOT EXISTS idx_interactions_ts ON interactions(timestamp DESC)`,
		`CREATE VIRTUAL TABLE IF NOT EXISTS interactions_fts USING fts5(
			content, content=interactions, content_rowid=id, tokenize='porter unicode61'
		)`,
		`CREATE TRIGGER IF NOT EXISTS interactions_ai AFTER INSERT ON interactions BEGIN
			INSERT INTO interactions_fts(rowid, content) VALUES (new.id, json_extract(new.data, '$.content'));
		END`,
		`CREATE TRIGGER IF NOT EXISTS interactions_ad AFTER DELETE ON interactions BEGIN
			INSERT INTO interactions_fts(interactions_fts, rowid, content)
			VALUES ('delete', old.id, json_extract(old.data, '$.content'));
		END`,
		`CREATE TRIGGER IF NOT EXISTS interactions_au AFTER UPDATE ON interactions BEGIN
			INSERT INTO interactions_fts(interactions_fts, rowid, content)
			VALUES ('delete', old.id, json_extract(old.data, '$.content'));
			INSERT INTO interactions_fts(rowid, content) VALUES (new.id, json_extract(new.data, '$.content'));
		END`,
		`CREATE TABLE IF NOT EXISTS media (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			filename TEXT NOT NULL,
			content_type TEXT NOT NULL,
			data BLOB NOT NULL,
			thumbnail BLOB,
			metadata JSON,
			created_at DATETIME DEFAULT (datetime('now'))
		)`,
		`CREATE TABLE IF NOT EXISTS whitelist (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			pattern TEXT NOT NULL UNIQUE,
			description TEXT,
			created_at DATETIME DEFAULT (datetime('now'))
		)`,
	)
}

func migrateV2(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS settings (key TEXT PRIMARY KEY, value JSON NOT NULL, updated_at DATETIME DEFAULT (datetime('now')))`)
	return err
}

func migrateV3(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS thread_metadata (
		thread_id INTEGER PRIMARY KEY,
		backend JSON NOT NULL,
		backend_generation INTEGER NOT NULL DEFAULT 1,
		updated_at DATETIME DEFAULT (datetime('now'))
	)`)
	return err
}

func migrateV4(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS local_service_audit (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			timestamp DATETIME DEFAULT (datetime('now')),
			type TEXT NOT NULL,
			provider_id TEXT,
			session_id TEXT,
			method TEXT NOT NULL,
			request_id TEXT,
			target TEXT,
			decision TEXT NOT NULL,
			reason TEXT,
			bytes INTEGER DEFAULT 0,
			metadata JSON
		)`,
		`CREATE INDEX IF NOT EXISTS idx_local_service_audit_ts ON local_service_audit(timestamp DESC)`,
		`CREATE INDEX IF NOT EXISTS idx_local_service_audit_method ON local_service_audit(method)`,
		`CREATE INDEX IF NOT EXISTS idx_local_service_audit_decision ON local_service_audit(decision)`,
		`CREATE INDEX IF NOT EXISTS idx_local_service_audit_provider ON local_service_audit(provider_id)`,
	)
}

func migrateV5(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS chat_sessions (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			parent_id TEXT REFERENCES chat_sessions(id) ON DELETE SET NULL,
			archived INTEGER NOT NULL DEFAULT 0,
			pinned INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`INSERT OR IGNORE INTO chat_sessions (id, name) VALUES ('default', 'Default')`,
		`CREATE TABLE IF NOT EXISTS active_turns (
			turn_id TEXT PRIMARY KEY,
			thread_id INTEGER NOT NULL,
			agent_id TEXT NOT NULL,
			started_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			last_status JSON
		)`,
	)
}

func migrateV6(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS chat_session_backends (
		session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
		backend TEXT NOT NULL,
		conversation_id TEXT NOT NULL,
		model TEXT,
		thinking_level TEXT,
		updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (session_id, backend)
	)`)
	return err
}

func migrateV7(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS model_preferences (singleton INTEGER PRIMARY KEY CHECK (singleton = 1), pins TEXT NOT NULL DEFAULT '[]')`,
		`INSERT OR IGNORE INTO model_preferences(singleton, pins) VALUES (1, '[]')`,
	)
}

func migrateV8(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS session_plans (
		session_id TEXT PRIMARY KEY REFERENCES chat_sessions(id) ON DELETE CASCADE,
		markdown TEXT NOT NULL DEFAULT '',
		revision INTEGER NOT NULL CHECK (revision >= 1),
		updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
	)`)
	return err
}

func migrateV9(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS followup_queue (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT,
			thread_id INTEGER NOT NULL,
			agent_id TEXT NOT NULL,
			message_id INTEGER NOT NULL,
			content TEXT NOT NULL,
			mode TEXT NOT NULL CHECK(mode IN ('queue', 'steer')),
			created_at TEXT NOT NULL,
			emulated INTEGER NOT NULL DEFAULT 0,
			ordinal INTEGER NOT NULL,
			claim_token TEXT,
			state TEXT NOT NULL DEFAULT 'pending' CHECK(state IN ('pending', 'claimed', 'admitted', 'uncertain'))
		)`,
		`CREATE INDEX IF NOT EXISTS followup_dispatch_idx ON followup_queue(thread_id, agent_id, state, mode, ordinal)`,
	)
}

func migrateV10(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS keychain_meta (name TEXT PRIMARY KEY, value BLOB NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS keychain_entries (
			name TEXT PRIMARY KEY,
			type TEXT NOT NULL DEFAULT 'secret' CHECK(type IN ('token','password','basic','secret')),
			username TEXT,
			secret_encrypted BLOB NOT NULL,
			created_at DATETIME DEFAULT CURRENT_TIMESTAMP,
			updated_at DATETIME DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE TABLE IF NOT EXISTS environment_overrides (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at DATETIME DEFAULT CURRENT_TIMESTAMP)`,
	)
}

func migrateV11(exec migrationExec) error {
	_, err := exec.Exec(`CREATE INDEX IF NOT EXISTS idx_interactions_widget_lookup
		ON interactions (
			COALESCE(json_extract(data, '$.session_id'), 'default'),
			json_extract(data, '$.content_blocks[0].widget_id')
		)
		WHERE type = 'agent_response' AND json_extract(data, '$.content_blocks[0].type') = 'generated_widget'`)
	return err
}

func migrateV12(exec migrationExec) error {
	for _, column := range []string{"user_note", "agent_note"} {
		var count int
		if err := exec.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('keychain_entries') WHERE name=?`, column).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := exec.Exec("ALTER TABLE keychain_entries ADD COLUMN " + column + " TEXT NOT NULL DEFAULT ''"); err != nil {
				return err
			}
		}
	}
	return nil
}

func migrateV13(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS prompt_receipts (
		session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
		client_request_id TEXT NOT NULL,
		fingerprint TEXT NOT NULL,
		state TEXT NOT NULL CHECK(state IN ('pending', 'confirmed', 'rejected', 'uncertain')),
		message_id INTEGER,
		response_status INTEGER,
		result TEXT,
		created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
		PRIMARY KEY (session_id, client_request_id)
	)`)
	return err
}

func migrateV15(exec migrationExec) error {
	for _, column := range []string{"archived_at", "archived_at_source"} {
		var count int
		if err := exec.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('chat_sessions') WHERE name=?`, column).Scan(&count); err != nil {
			return err
		}
		if count == 0 {
			if _, err := exec.Exec("ALTER TABLE chat_sessions ADD COLUMN " + column + " TEXT"); err != nil {
				return err
			}
		}
	}
	return execMigration(exec,
		`UPDATE chat_sessions SET archived_at = COALESCE(archived_at, CURRENT_TIMESTAMP), archived_at_source = COALESCE(archived_at_source, 'migration-observed') WHERE archived = 1`,
		`CREATE TABLE IF NOT EXISTS compaction_operations (
			token TEXT PRIMARY KEY,
			session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
			turn_id TEXT NOT NULL UNIQUE,
			state TEXT NOT NULL CHECK(state IN ('pending','running','cancelling','completed','failed','uncertain')),
			result TEXT,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			updated_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_compaction_session ON compaction_operations(session_id, created_at)`,
	)
}

func migrateV16(exec migrationExec) error {
	_, err := exec.Exec(`CREATE TABLE IF NOT EXISTS instance_settings (
		name TEXT PRIMARY KEY,
		value TEXT NOT NULL,
		revision INTEGER NOT NULL DEFAULT 0
	)`)
	return err
}

func migrateV17(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS turn_events (
			sequence INTEGER PRIMARY KEY AUTOINCREMENT,
			session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
			thread_id INTEGER NOT NULL,
			turn_id TEXT NOT NULL,
			backend_id TEXT NOT NULL,
			backend_generation INTEGER NOT NULL,
			event_type TEXT NOT NULL,
			data JSON NOT NULL,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP
		)`,
		`CREATE INDEX IF NOT EXISTS idx_turn_events_session_sequence ON turn_events(session_id, sequence)`,
		`CREATE INDEX IF NOT EXISTS idx_turn_events_turn_sequence ON turn_events(turn_id, sequence)`,
	)
}

func migrateV18(exec migrationExec) error {
	return execMigration(exec,
		`CREATE TABLE IF NOT EXISTS session_plan_receipts (
			session_id TEXT NOT NULL REFERENCES chat_sessions(id) ON DELETE CASCADE,
			request_id TEXT NOT NULL,
			fingerprint TEXT NOT NULL,
			result JSON NOT NULL,
			created_at TEXT NOT NULL DEFAULT CURRENT_TIMESTAMP,
			PRIMARY KEY(session_id, request_id)
		)`,
		`CREATE INDEX IF NOT EXISTS idx_session_plan_receipts_session_created ON session_plan_receipts(session_id, created_at)`,
	)
}
