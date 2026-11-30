package db

import "testing"

func TestKeychainEnvironmentAndResolution(t *testing.T) {
	database, err := Open(t.TempDir() + "/keychain.db")
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	entry := KeychainEntry{Name: "fixtures/kcs-test.v1", Type: "basic", Username: "user-test", Secret: "secret-test"}
	if err := database.PutKeychainEntry(entry); err != nil {
		t.Fatal(err)
	}
	input := `keychain:fixtures/kcs-test.v1; keychain:fixtures/kcs-test.v1:username $FIXTURES_KCS_TEST_V1`
	resolved, err := database.ResolveKeychainText(input)
	if err != nil {
		t.Fatal(err)
	}
	if resolved != `secret-test; user-test $FIXTURES_KCS_TEST_V1` {
		t.Fatalf("resolved=%q", resolved)
	}
	env, err := database.KeychainEnvironment(input)
	if err != nil {
		t.Fatal(err)
	}
	if env["FIXTURES_KCS_TEST_V1"] != entry.Secret || len(env) != 1 {
		t.Fatalf("env=%#v", env)
	}
	listed, err := database.ListKeychainEntries()
	if err != nil || len(listed) != 1 || listed[0].Secret != "" {
		t.Fatalf("listed=%#v err=%v", listed, err)
	}
	revealed, err := database.RevealKeychainEntry(entry.Name)
	if err != nil || revealed.Secret != entry.Secret || revealed.Username != entry.Username {
		t.Fatalf("revealed=%#v err=%v", revealed, err)
	}
}
