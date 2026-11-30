package db

import (
	"encoding/json"
	"fmt"
	"time"
)

// TurnEvent is the durable, replayable projection of an ACP/provider event.
type TurnEvent struct {
	Sequence          int64           `json:"sequence"`
	SessionID         string          `json:"session_id"`
	ThreadID          int64           `json:"thread_id"`
	TurnID            string          `json:"turn_id"`
	BackendID         string          `json:"backend_id"`
	BackendGeneration int             `json:"backend_generation"`
	Type              string          `json:"type"`
	Data              json.RawMessage `json:"data"`
	CreatedAt         string          `json:"created_at"`
}

// StoreTurnEvent commits one event and returns its globally ordered cursor.
// The single-writer SQLite connection serializes event inserts with prompt
// completion writes.
func (db *DB) StoreTurnEvent(sessionID string, threadID int64, turnID, backendID string, generation int, eventType string, data any) (TurnEvent, error) {
	encoded, err := json.Marshal(data)
	if err != nil {
		return TurnEvent{}, err
	}
	var event TurnEvent
	createdAt := time.Now().UTC().Format(time.RFC3339Nano)
	err = db.QueryRow(`INSERT INTO turn_events(session_id,thread_id,turn_id,backend_id,backend_generation,event_type,data,created_at)
		VALUES(?,?,?,?,?,?,?,?) RETURNING sequence,created_at`,
		sessionID, threadID, turnID, backendID, generation, eventType, string(encoded), createdAt).Scan(&event.Sequence, &event.CreatedAt)
	if err != nil {
		return TurnEvent{}, err
	}
	event.SessionID = sessionID
	event.ThreadID = threadID
	event.TurnID = turnID
	event.BackendID = backendID
	event.BackendGeneration = generation
	event.Type = eventType
	event.Data = encoded
	return event, nil
}

// ListTurnEventsAfter returns committed session events after a durable cursor.
func (db *DB) ListTurnEventsAfter(sessionID string, after int64, limit int) ([]TurnEvent, error) {
	return db.ListTurnEvents(sessionID, after, 0, "", limit)
}

// ListTurnEvents returns a forward page for an optional thread and turn scope.
// The sequence cursor remains global within the session, so pages can resume
// without depending on wall-clock timestamps.
func (db *DB) ListTurnEvents(sessionID string, after, threadID int64, turnID string, limit int) ([]TurnEvent, error) {
	if limit <= 0 || limit > 500 {
		limit = 200
	}
	rows, err := db.Query(`SELECT sequence,session_id,thread_id,turn_id,backend_id,backend_generation,event_type,data,created_at
		FROM turn_events
		WHERE session_id=? AND sequence>? AND (?=0 OR thread_id=?) AND (?='' OR turn_id=?)
		ORDER BY sequence LIMIT ?`, sessionID, after, threadID, threadID, turnID, turnID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []TurnEvent{}
	for rows.Next() {
		var event TurnEvent
		var data string
		if err := rows.Scan(&event.Sequence, &event.SessionID, &event.ThreadID, &event.TurnID, &event.BackendID, &event.BackendGeneration, &event.Type, &data, &event.CreatedAt); err != nil {
			return nil, err
		}
		if !json.Valid([]byte(data)) {
			return nil, fmt.Errorf("invalid stored turn event %d", event.Sequence)
		}
		event.Data = json.RawMessage(data)
		events = append(events, event)
	}
	return events, rows.Err()
}
