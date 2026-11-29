package db

import (
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
)

var ErrSessionNotFound = errors.New("Session not found")
var ErrSessionConflict = errors.New("Session state conflicts with the requested mutation")

var sessionControls = regexp.MustCompile(`[\x00-\x1f\x7f]`)

type ChatSession struct {
	ID               string  `json:"id"`
	Name             string  `json:"name"`
	ParentID         *string `json:"parent_id,omitempty"`
	Archived         bool    `json:"archived"`
	Pinned           bool    `json:"pinned"`
	CreatedAt        string  `json:"created_at"`
	UpdatedAt        string  `json:"updated_at"`
	ArchivedAt       *string `json:"archived_at,omitempty"`
	ArchivedAtSource *string `json:"archived_at_source,omitempty"`
	MessageCount     int     `json:"message_count,omitempty"`
	LastMessageAt    *string `json:"last_message_at,omitempty"`
	LastMessageID    *int64  `json:"last_message_id,omitempty"`
	IsRunning        bool    `json:"is_running,omitempty"`
	QueuedCount      int     `json:"queued_count,omitempty"`
}

func ValidateSessionName(value string) (string, error) {
	name := strings.TrimSpace(value)
	if name == "" || utf8.RuneCountInString(name) > 80 || sessionControls.MatchString(name) {
		return "", fmt.Errorf("Session name must be 1–80 characters without control characters")
	}
	return name, nil
}

func (db *DB) SessionModel(sessionID, backend string) (string, error) {
	var model sql.NullString
	err := db.QueryRow(`SELECT model FROM chat_session_backends WHERE session_id=? AND backend=?`, sessionID, backend).Scan(&model)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return model.String, err
}

func (db *DB) RememberSessionModel(sessionID, backend, conversationID, model string) error {
	_, err := db.Exec(`INSERT INTO chat_session_backends(session_id,backend,conversation_id,model) VALUES(?,?,?,NULLIF(?,''))
		ON CONFLICT(session_id,backend) DO UPDATE SET conversation_id=excluded.conversation_id,model=excluded.model,updated_at=CURRENT_TIMESTAMP`, sessionID, backend, conversationID, model)
	return err
}

func (db *DB) GetSession(id string) (*ChatSession, error) {
	row := db.QueryRow(`SELECT id,name,parent_id,archived,pinned,created_at,updated_at,archived_at,archived_at_source FROM chat_sessions WHERE id=?`, id)
	return scanSession(row)
}

func scanSession(row interface{ Scan(...any) error }) (*ChatSession, error) {
	var session ChatSession
	var archived, pinned int
	var parent, archivedAt, source sql.NullString
	if err := row.Scan(&session.ID, &session.Name, &parent, &archived, &pinned, &session.CreatedAt, &session.UpdatedAt, &archivedAt, &source); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, ErrSessionNotFound
		}
		return nil, err
	}
	if parent.Valid {
		session.ParentID = &parent.String
	}
	if archivedAt.Valid {
		session.ArchivedAt = &archivedAt.String
	}
	if source.Valid {
		session.ArchivedAtSource = &source.String
	}
	session.Archived, session.Pinned = archived != 0, pinned != 0
	return &session, nil
}

func (db *DB) ListSessions(includeArchived bool) ([]ChatSession, error) {
	where := "s.archived=0"
	if includeArchived {
		where = "1=1"
	}
	rows, err := db.Query(`SELECT s.id,s.name,s.parent_id,s.archived,s.pinned,s.created_at,s.updated_at,s.archived_at,s.archived_at_source,
		COALESCE(a.message_count,0),a.last_message_at,a.last_message_id,
		EXISTS(SELECT 1 FROM active_turns t JOIN interactions i ON i.id=t.thread_id WHERE COALESCE(json_extract(i.data,'$.session_id'),'default')=s.id)
		FROM chat_sessions s LEFT JOIN (
			SELECT COALESCE(json_extract(data,'$.session_id'),'default') session_id,COUNT(*) message_count,MAX(timestamp) last_message_at,MAX(id) last_message_id
			FROM interactions GROUP BY COALESCE(json_extract(data,'$.session_id'),'default')
		) a ON a.session_id=s.id WHERE ` + where + `
		ORDER BY s.pinned DESC,COALESCE(a.last_message_at,s.updated_at) DESC,s.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := []ChatSession{}
	for rows.Next() {
		var session ChatSession
		var archived, pinned, running int
		var parent, archivedAt, source, lastAt sql.NullString
		var lastID sql.NullInt64
		if err := rows.Scan(&session.ID, &session.Name, &parent, &archived, &pinned, &session.CreatedAt, &session.UpdatedAt, &archivedAt, &source, &session.MessageCount, &lastAt, &lastID, &running); err != nil {
			return nil, err
		}
		if parent.Valid {
			session.ParentID = &parent.String
		}
		if archivedAt.Valid {
			session.ArchivedAt = &archivedAt.String
		}
		if source.Valid {
			session.ArchivedAtSource = &source.String
		}
		if lastAt.Valid {
			session.LastMessageAt = &lastAt.String
		}
		if lastID.Valid {
			session.LastMessageID = &lastID.Int64
		}
		session.Archived, session.Pinned, session.IsRunning = archived != 0, pinned != 0, running != 0
		result = append(result, session)
	}
	return result, rows.Err()
}

func (db *DB) CreateSession(name string, parentID *string) (*ChatSession, error) {
	name, err := ValidateSessionName(name)
	if err != nil {
		return nil, err
	}
	if parentID != nil {
		parent, err := db.GetSession(*parentID)
		if err != nil {
			return nil, err
		}
		if parent.Archived {
			return nil, fmt.Errorf("Restore parent session before creating a child")
		}
	}
	id := uuid.NewString()
	if _, err = db.Exec(`INSERT INTO chat_sessions(id,name,parent_id) VALUES(?,?,?)`, id, name, parentID); err != nil {
		return nil, err
	}
	return db.GetSession(id)
}

func (db *DB) UpdateSession(id string, name *string, pinned, archived *bool) (*ChatSession, error) {
	current, err := db.GetSession(id)
	if err != nil {
		return nil, err
	}
	if name != nil {
		value, err := ValidateSessionName(*name)
		if err != nil {
			return nil, err
		}
		name = &value
	}
	if pinned != nil && *pinned && (archived != nil && *archived || archived == nil && current.Archived) {
		return nil, fmt.Errorf("Restore session before pinning")
	}
	if archived != nil && *archived {
		if id == "default" {
			return nil, fmt.Errorf("Default session cannot be archived")
		}
		var live int
		if err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM active_turns t JOIN interactions i ON i.id=t.thread_id WHERE COALESCE(json_extract(i.data,'$.session_id'),'default')=?)`, id).Scan(&live); err != nil {
			return nil, err
		}
		if live != 0 {
			return nil, ErrSessionConflict
		}
		var children int
		if err = db.QueryRow(`SELECT EXISTS(SELECT 1 FROM chat_sessions WHERE parent_id=? AND archived=0)`, id).Scan(&children); err != nil {
			return nil, err
		}
		if children != 0 {
			return nil, fmt.Errorf("Archive live descendants first")
		}
	}
	if archived != nil && !*archived {
		var blocked int
		if err = db.QueryRow(`WITH RECURSIVE ancestors(id) AS (
			SELECT parent_id FROM chat_sessions WHERE id=?
			UNION SELECT s.parent_id FROM chat_sessions s JOIN ancestors a ON s.id=a.id
		) SELECT EXISTS(SELECT 1 FROM chat_sessions WHERE archived=1 AND id IN (SELECT id FROM ancestors))`, id).Scan(&blocked); err != nil {
			return nil, err
		}
		if blocked != 0 {
			return nil, fmt.Errorf("Restore ancestors before restoring this session")
		}
	}
	fields := []string{}
	args := []any{}
	if name != nil {
		fields = append(fields, "name=?")
		args = append(args, *name)
	}
	if pinned != nil {
		fields = append(fields, "pinned=?")
		args = append(args, boolInt(*pinned))
	}
	if archived != nil {
		fields = append(fields, "archived=?")
		args = append(args, boolInt(*archived))
		if *archived {
			fields = append(fields, "archived_at=COALESCE(archived_at,CURRENT_TIMESTAMP)", "archived_at_source=COALESCE(archived_at_source,'mutation')")
		} else {
			fields = append(fields, "archived_at=NULL", "archived_at_source=NULL")
		}
	}
	if len(fields) == 0 {
		return current, nil
	}
	args = append(args, id)
	result, err := db.Exec(`UPDATE chat_sessions SET `+strings.Join(fields, ",")+`,updated_at=CURRENT_TIMESTAMP WHERE id=?`, args...)
	if err != nil {
		return nil, err
	}
	if count, _ := result.RowsAffected(); count != 1 {
		return nil, ErrSessionNotFound
	}
	return db.GetSession(id)
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
