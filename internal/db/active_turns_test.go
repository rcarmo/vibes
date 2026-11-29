package db

import "testing"

func TestActiveTurnsReturnSessionScope(t *testing.T) {
	database, err := Open(t.TempDir() + "/turns.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	admission, err := database.AdmitPrompt("default", "req-active", "fingerprint", []byte(`{"type":"user_message","content":"hello","session_id":"default"}`), nil, BackendMetadata{ID: "codex"})
	if err != nil {
		t.Fatal(err)
	}
	turns, err := database.ActiveTurns()
	if err != nil {
		t.Fatal(err)
	}
	if len(turns) != 1 || turns[0].TurnID != admission.TurnID || turns[0].SessionID != "default" || !turns[0].Busy {
		t.Fatalf("turns=%#v", turns)
	}
}
