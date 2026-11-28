package db

import "testing"

func TestTurnEventsPersistAndReplayInOrder(t *testing.T) {
	database, err := Open(t.TempDir() + "/events.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	first, err := database.StoreTurnEvent("default", 4, "turn-4", "codex", 2, "agent_draft", map[string]any{"text": "one"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := database.StoreTurnEvent("default", 4, "turn-4", "codex", 2, "agent_status", map[string]any{"type": "tool_call"})
	if err != nil {
		t.Fatal(err)
	}
	if first.Sequence >= second.Sequence {
		t.Fatalf("sequence=%d,%d", first.Sequence, second.Sequence)
	}
	events, err := database.ListTurnEventsAfter("default", first.Sequence, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Sequence != second.Sequence || events[0].TurnID != "turn-4" || string(events[0].Data) != `{"type":"tool_call"}` {
		t.Fatalf("events=%#v", events)
	}
}

func TestTurnEventReplayIsSessionScoped(t *testing.T) {
	database, err := Open(t.TempDir() + "/events.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := database.Exec(`INSERT INTO chat_sessions(id,name) VALUES('other','Other')`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.StoreTurnEvent("default", 1, "turn-1", "codex", 1, "agent_draft", map[string]any{"text": "default"}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.StoreTurnEvent("other", 2, "turn-2", "codex", 1, "agent_draft", map[string]any{"text": "other"}); err != nil {
		t.Fatal(err)
	}
	events, err := database.ListTurnEventsAfter("other", 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].SessionID != "other" {
		t.Fatalf("events=%#v", events)
	}
}
