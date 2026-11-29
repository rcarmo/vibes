package db

import (
	"database/sql"
	"errors"
)

var ErrCompactionMissing = errors.New("compaction operation not found")

func (db *DB) SaveCompactionToken(sessionID, token string) error {
	_, err := db.Exec(`INSERT INTO compaction_operations(token,session_id,turn_id,state) VALUES(?,?,?, 'pending')`, token, sessionID, "compaction-"+token)
	return err
}

func (db *DB) ConsumeCompactionToken(sessionID, token string) (bool, error) {
	result, err := db.Exec(`UPDATE compaction_operations SET state='running',updated_at=CURRENT_TIMESTAMP WHERE token=? AND session_id=? AND state='pending'`, token, sessionID)
	if err != nil {
		return false, err
	}
	rows, err := result.RowsAffected()
	return rows == 1, err
}

func (db *DB) FinishCompaction(sessionID, token, state, result string) error {
	if state == "cancelling" {
		state = "uncertain"
	}
	_, err := db.Exec(`UPDATE compaction_operations SET state=?,result=?,updated_at=CURRENT_TIMESTAMP WHERE token=? AND session_id=?`, state, result, token, sessionID)
	return err
}

func (db *DB) LatestCompaction(sessionID string) (state, result, token string, err error) {
	err = db.QueryRow(`SELECT state,COALESCE(result,''),token FROM compaction_operations WHERE session_id=? ORDER BY created_at DESC LIMIT 1`, sessionID).Scan(&state, &result, &token)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrCompactionMissing
	}
	return
}

func (db *DB) LatestThreadForSession(sessionID string) (threadID int64, err error) {
	err = db.QueryRow(`SELECT COALESCE(NULLIF(json_extract(data,'$.thread_id'),0), id) FROM interactions WHERE COALESCE(json_extract(data,'$.session_id'),'default')=? AND json_extract(data,'$.type') IN ('user_message','agent_response') ORDER BY id DESC LIMIT 1`, sessionID).Scan(&threadID)
	if errors.Is(err, sql.ErrNoRows) {
		err = ErrCompactionMissing
	}
	return
}
