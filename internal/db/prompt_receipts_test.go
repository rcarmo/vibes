package db

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
)

func TestAdmitPromptRecoversWithoutDuplicateInteraction(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	body, _ := MarshalInteraction(NewUserMessage("hello", nil))
	backend := BackendMetadata{ID: "codex", Family: "codex", Transport: "acp", ThreadBackendGeneration: 1}
	first, err := database.AdmitPrompt("default", "req-1", "hash-1", body, nil, backend)
	if err != nil {
		t.Fatal(err)
	}
	second, err := database.AdmitPrompt("default", "req-1", "hash-1", body, nil, backend)
	if err != nil {
		t.Fatal(err)
	}
	if first.PostID != second.PostID || first.ThreadID != second.ThreadID || !second.Recovered {
		t.Fatalf("recovery mismatch: %#v %#v", first, second)
	}
	rows, err := database.GetTimeline(20, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 {
		t.Fatalf("interactions=%d", len(rows))
	}
	var result map[string]any
	if err := json.Unmarshal(second.Result, &result); err != nil {
		t.Fatal(err)
	}
	if result["client_request_id"] != "req-1" {
		t.Fatalf("result=%v", result)
	}
}

func TestAdmitPromptRejectsFingerprintConflict(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	body, _ := MarshalInteraction(NewUserMessage("one", nil))
	if _, err := database.AdmitPrompt("default", "req-1", "hash-1", body, nil, BackendMetadata{ID: "codex"}); err != nil {
		t.Fatal(err)
	}
	changed, _ := MarshalInteraction(NewUserMessage("two", nil))
	if _, err := database.AdmitPrompt("default", "req-1", "hash-2", changed, nil, BackendMetadata{ID: "codex"}); !errors.Is(err, ErrReceiptConflict) {
		t.Fatalf("err=%v", err)
	}
	rows, _ := database.GetTimeline(20, nil)
	if len(rows) != 1 {
		t.Fatalf("interactions=%d", len(rows))
	}
}

func TestConfirmPromptReceiptOnlyAdvancesPending(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	body, _ := MarshalInteraction(NewUserMessage("one", nil))
	if _, err := database.AdmitPrompt("default", "req-1", "hash-1", body, nil, BackendMetadata{ID: "codex"}); err != nil {
		t.Fatal(err)
	}
	if err := database.ConfirmPromptReceipt("default", "req-1", []byte(`{"status":"confirmed"}`)); err != nil {
		t.Fatal(err)
	}
	if err := database.ConfirmPromptReceipt("default", "req-1", []byte(`{"status":"confirmed"}`)); err == nil {
		t.Fatal("second confirmation accepted")
	}
}

func TestThreadReservationRootAdmissionPersistsOneRecord(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	body, _ := MarshalInteraction(NewUserMessage("hello", nil))
	backend := BackendMetadata{ID: "codex", Family: "codex", Transport: "acp", ThreadBackendGeneration: 1}
	first, err := database.AdmitPrompt("default", "new-root", "root-hash", body, nil, backend)
	if err != nil {
		t.Fatal(err)
	}
	if first.ThreadID != first.PostID {
		t.Fatalf("root ids=%d/%d", first.PostID, first.ThreadID)
	}
	again, err := database.AdmitPrompt("default", "new-root", "root-hash", body, nil, backend)
	if err != nil || !again.Recovered {
		t.Fatalf("recover=%#v %v", again, err)
	}
}

func TestInterruptedReceiptsAreMarkedAndActiveTurnsCleared(t *testing.T) {
	database, err := Open(filepath.Join(t.TempDir(), "receipts.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	body, _ := MarshalInteraction(NewUserMessage("one", nil))
	first, err := database.AdmitPrompt("default", "req-interrupted", "hash-1", body, nil, BackendMetadata{ID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.MarkActiveTurnsInterrupted(); err != nil {
		t.Fatal(err)
	}
	recovered, err := database.RecoverPrompt("default", "req-interrupted", "hash-1")
	if err != nil {
		t.Fatal(err)
	}
	if recovered.State != "uncertain" {
		t.Fatalf("state=%s", recovered.State)
	}
	if _, _, ok, err := mapActiveTurn(database, first.TurnID); err != nil || ok {
		t.Fatal("active turn retained")
	}
}

func mapActiveTurn(database *DB, turnID string) (string, int64, bool, error) {
	var id string
	var thread int64
	err := database.QueryRow(`SELECT turn_id,thread_id FROM active_turns WHERE turn_id=?`, turnID).Scan(&id, &thread)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	return id, thread, err == nil, err
}
