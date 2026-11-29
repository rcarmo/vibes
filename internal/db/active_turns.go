package db

import (
	"encoding/json"

	"github.com/rcarmo/vibes/internal/agent"
)

// ActiveTurns returns durable admitted turns in a form compatible with the
// agent status endpoint. It is deliberately independent of live subprocess
// availability so reloads can restore a truthful Stop control.
func (db *DB) ActiveTurns() ([]agent.ProviderStatus, error) {
	rows, err := db.Query(`SELECT a.turn_id,a.thread_id,a.agent_id,a.last_status,
		COALESCE(json_extract(i.data,'$.session_id'),'default')
		FROM active_turns a JOIN interactions i ON i.id=a.thread_id ORDER BY a.started_at,a.turn_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	turns := []agent.ProviderStatus{}
	for rows.Next() {
		var turn agent.ProviderStatus
		var last, sessionID string
		if err := rows.Scan(&turn.TurnID, &turn.ThreadID, &turn.BackendID, &last, &sessionID); err != nil {
			return nil, err
		}
		turn.State, turn.Busy, turn.SessionID = "busy", true, sessionID
		if err := json.Unmarshal([]byte(last), &turn.LastStatus); err != nil {
			turn.LastStatus = map[string]any{"type": "thinking", "title": "Thinking..."}
		}
		turns = append(turns, turn)
	}
	return turns, rows.Err()
}
