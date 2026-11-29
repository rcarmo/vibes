package db

import "testing"

func TestSessionLifecycle(t *testing.T) {
	database, err := Open(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	created, err := database.CreateSession(" Research ", nil)
	if err != nil {
		t.Fatal(err)
	}
	if created.Name != "Research" || created.ID == "default" {
		t.Fatalf("created=%#v", created)
	}
	name := "Renamed"
	pinned := true
	updated, err := database.UpdateSession(created.ID, &name, &pinned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Renamed" || !updated.Pinned {
		t.Fatalf("updated=%#v", updated)
	}
	archived := true
	updated, err = database.UpdateSession(created.ID, nil, nil, &archived)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.Archived || updated.ArchivedAt == nil {
		t.Fatalf("archived=%#v", updated)
	}
	archived = false
	updated, err = database.UpdateSession(created.ID, nil, nil, &archived)
	if err != nil {
		t.Fatal(err)
	}
	if updated.Archived || updated.ArchivedAt != nil {
		t.Fatalf("restored=%#v", updated)
	}
	rows, err := database.ListSessions(false)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if row.ID == created.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("restored session missing")
	}
}

func TestSessionRejectsInvalidNamesAndDefaultArchive(t *testing.T) {
	database, err := Open(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	for _, name := range []string{"", "  ", "bad\nname", string(make([]byte, 81))} {
		if _, err = database.CreateSession(name, nil); err == nil {
			t.Fatalf("name accepted: %q", name)
		}
	}
	archived := true
	if _, err = database.UpdateSession("default", nil, nil, &archived); err == nil {
		t.Fatal("default archived")
	}
}

func TestSessionArchivePreservesSubtreeOrdering(t *testing.T) {
	database, err := Open(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	parent, err := database.CreateSession("Parent", nil)
	if err != nil {
		t.Fatal(err)
	}
	child, err := database.CreateSession("Child", &parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	archive := true
	if _, err = database.UpdateSession(parent.ID, nil, nil, &archive); err == nil {
		t.Fatal("live descendant archive accepted")
	}
	if _, err = database.UpdateSession(child.ID, nil, nil, &archive); err != nil {
		t.Fatal(err)
	}
	if _, err = database.UpdateSession(parent.ID, nil, nil, &archive); err != nil {
		t.Fatal(err)
	}
	restore := false
	if _, err = database.UpdateSession(child.ID, nil, nil, &restore); err == nil {
		t.Fatal("child restored beneath archived ancestor")
	}
	if _, err = database.UpdateSession(parent.ID, nil, nil, &restore); err != nil {
		t.Fatal(err)
	}
	if _, err = database.UpdateSession(child.ID, nil, nil, &restore); err != nil {
		t.Fatal(err)
	}
}

func TestSessionModelReadWriteIsOwnerScoped(t *testing.T) {
	database, err := Open(t.TempDir() + "/sessions.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	one, err := database.CreateSession("One", nil)
	if err != nil {
		t.Fatal(err)
	}
	two, err := database.CreateSession("Two", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.RememberSessionModel(one.ID, "pi", "pi:"+one.ID, "fixture/fixture-2"); err != nil {
		t.Fatal(err)
	}
	model, err := database.SessionModel(one.ID, "pi")
	if err != nil || model != "fixture/fixture-2" {
		t.Fatalf("one=%q %v", model, err)
	}
	model, err = database.SessionModel(two.ID, "pi")
	if err != nil || model != "" {
		t.Fatalf("two=%q %v", model, err)
	}
}
