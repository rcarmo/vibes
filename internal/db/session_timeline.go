package db

import "database/sql"

func (db *DB) GetTimelineForSession(sessionID string, limit int, beforeID *int64) ([]Interaction, error) {
	if sessionID == "" {
		sessionID = "default"
	}
	if _, err := db.GetSession(sessionID); err != nil {
		return nil, err
	}
	var rows *sql.Rows
	var err error
	if beforeID != nil {
		rows, err = db.Query(`SELECT id,timestamp,data,type,thread_id,agent_id FROM interactions WHERE COALESCE(json_extract(data,'$.session_id'),'default')=? AND id<? ORDER BY id DESC LIMIT ?`, sessionID, *beforeID, limit)
	} else {
		rows, err = db.Query(`SELECT id,timestamp,data,type,thread_id,agent_id FROM interactions WHERE COALESCE(json_extract(data,'$.session_id'),'default')=? ORDER BY id DESC LIMIT ?`, sessionID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanInteractions(rows)
}
