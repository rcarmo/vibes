package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
)

var ErrReceiptConflict = errors.New("client request id reused with different content")

type PromptAdmission struct {
	Recovered       bool
	PostID          int64
	ThreadID        int64
	TurnID          string
	ClientRequestID string
	State           string
	ResponseStatus  int
	Result          json.RawMessage
}

// AdmitPrompt atomically persists the user interaction and its no-replay
// receipt. A recovered pending/confirmed receipt returns the original accepted
// response without inserting a second post.
func (db *DB) RecoverPrompt(sessionID, clientRequestID, fingerprint string) (*PromptAdmission, error) {
	var storedFingerprint, state string
	var messageID, responseStatus sql.NullInt64
	var result sql.NullString
	err := db.QueryRow(`SELECT fingerprint,state,message_id,response_status,result FROM prompt_receipts WHERE session_id=? AND client_request_id=?`, sessionID, clientRequestID).
		Scan(&storedFingerprint, &state, &messageID, &responseStatus, &result)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if storedFingerprint != fingerprint {
		return nil, ErrReceiptConflict
	}
	threadID := messageID.Int64
	var response struct {
		ThreadID int64 `json:"thread_id"`
	}
	if result.Valid && json.Unmarshal([]byte(result.String), &response) == nil && response.ThreadID > 0 {
		threadID = response.ThreadID
	}
	turnID, _ := responseTurnID(result.String)
	status := 202
	if responseStatus.Valid {
		status = int(responseStatus.Int64)
	}
	return &PromptAdmission{Recovered: true, PostID: messageID.Int64, ThreadID: threadID, TurnID: turnID, ClientRequestID: clientRequestID, State: state, ResponseStatus: status, Result: json.RawMessage(result.String)}, nil
}

func (db *DB) AdmitPrompt(sessionID, clientRequestID, fingerprint string, data json.RawMessage, requestedThreadID *int64, backend BackendMetadata) (*PromptAdmission, error) {
	tx, err := db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var storedFingerprint, state string
	var messageID, responseStatus sql.NullInt64
	var result sql.NullString
	err = tx.QueryRow(`SELECT fingerprint,state,message_id,response_status,result FROM prompt_receipts WHERE session_id=? AND client_request_id=?`, sessionID, clientRequestID).
		Scan(&storedFingerprint, &state, &messageID, &responseStatus, &result)
	if err == nil {
		if storedFingerprint != fingerprint {
			return nil, ErrReceiptConflict
		}
		threadID := messageID.Int64
		var payload struct {
			ThreadID int64 `json:"thread_id"`
		}
		if result.Valid && json.Unmarshal([]byte(result.String), &payload) == nil && payload.ThreadID > 0 {
			threadID = payload.ThreadID
		}
		status := 202
		if responseStatus.Valid {
			status = int(responseStatus.Int64)
		}
		turnID, _ := responseTurnID(result.String)
		return &PromptAdmission{Recovered: true, PostID: messageID.Int64, ThreadID: threadID, TurnID: turnID, ClientRequestID: clientRequestID, State: state, ResponseStatus: status, Result: json.RawMessage(result.String)}, tx.Commit()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}

	inserted, err := tx.Exec(`INSERT INTO interactions (data) VALUES (?)`, string(data))
	if err != nil {
		return nil, err
	}
	postID, err := inserted.LastInsertId()
	if err != nil {
		return nil, err
	}
	threadID := postID
	if requestedThreadID != nil {
		threadID = *requestedThreadID
	}
	turnID := fmt.Sprintf("turn-%d", postID)
	active, err := json.Marshal(map[string]any{"type": "queued", "turn_id": turnID, "thread_id": threadID, "agent_id": backend.ID})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO active_turns(turn_id,thread_id,agent_id,last_status) VALUES(?,?,?,?)`, turnID, threadID, backend.ID, string(active)); err != nil {
		return nil, err
	}
	response, err := json.Marshal(map[string]any{
		"id": postID, "thread_id": threadID, "turn_id": turnID, "agent_id": backend.ID,
		"backend": backend, "status": "queued", "client_request_id": clientRequestID,
	})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(`INSERT INTO prompt_receipts
		(session_id,client_request_id,fingerprint,state,message_id,response_status,result)
		VALUES (?,?,?,'pending',?,202,?)`, sessionID, clientRequestID, fingerprint, postID, string(response)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return &PromptAdmission{PostID: postID, ThreadID: threadID, TurnID: turnID, ClientRequestID: clientRequestID, State: "pending", Result: response}, nil
}

func responseTurnID(raw string) (string, error) {
	var response struct {
		TurnID string `json:"turn_id"`
	}
	err := json.Unmarshal([]byte(raw), &response)
	return response.TurnID, err
}

func (db *DB) ConfirmPromptReceipt(sessionID, clientRequestID string, result json.RawMessage) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var turnID string
	if err := tx.QueryRow(`SELECT json_extract(result, '$.turn_id') FROM prompt_receipts WHERE session_id=? AND client_request_id=? AND state='pending'`, sessionID, clientRequestID).Scan(&turnID); err != nil {
		return err
	}
	resultExec, err := tx.Exec(`UPDATE prompt_receipts SET state='confirmed', response_status=200, result=?, updated_at=CURRENT_TIMESTAMP WHERE session_id=? AND client_request_id=? AND state='pending'`, string(result), sessionID, clientRequestID)
	if err != nil {
		return err
	}
	if n, _ := resultExec.RowsAffected(); n != 1 {
		return fmt.Errorf("pending prompt receipt not found")
	}
	if _, err := tx.Exec(`DELETE FROM active_turns WHERE turn_id=?`, turnID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) RejectPromptReceipt(sessionID, clientRequestID string, status int, result json.RawMessage) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var turnID string
	if err := tx.QueryRow(`SELECT json_extract(result, '$.turn_id') FROM prompt_receipts WHERE session_id=? AND client_request_id=? AND state='pending'`, sessionID, clientRequestID).Scan(&turnID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE prompt_receipts SET state='rejected', response_status=?, result=?, updated_at=CURRENT_TIMESTAMP WHERE session_id=? AND client_request_id=? AND state='pending'`, status, string(result), sessionID, clientRequestID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM active_turns WHERE turn_id=?`, turnID); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) MarkActiveTurnsInterrupted() error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE prompt_receipts SET state='uncertain', updated_at=CURRENT_TIMESTAMP WHERE state='pending'`); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM active_turns`); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) MarkPromptReceiptUncertain(sessionID, clientRequestID string) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var turnID string
	if err := tx.QueryRow(`SELECT json_extract(result, '$.turn_id') FROM prompt_receipts WHERE session_id=? AND client_request_id=? AND state='pending'`, sessionID, clientRequestID).Scan(&turnID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE prompt_receipts SET state='uncertain', updated_at=CURRENT_TIMESTAMP WHERE session_id=? AND client_request_id=? AND state='pending'`, sessionID, clientRequestID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM active_turns WHERE turn_id=?`, turnID); err != nil {
		return err
	}
	return tx.Commit()
}
