package mcpadapter

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestReadSkillConfinementAndBounds(t *testing.T) {
	root := t.TempDir()
	t.Setenv("VIBES_MCP_SKILLS_ROOT", root)
	skill := filepath.Join(root, "demo")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), []byte("# Demo"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newReadSkillHandler()
	got, err := h(context.Background(), map[string]any{"name": "demo"})
	if err != nil {
		t.Fatal(err)
	}
	if got.(map[string]any)["content"] != "# Demo" {
		t.Fatalf("got=%#v", got)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(skill, "escape.md")); err != nil {
		t.Fatal(err)
	}
	for _, args := range []map[string]any{{"name": "../demo"}, {"name": "demo", "path": "../secret.txt"}, {"name": "demo", "path": "escape.md"}} {
		if _, err := h(context.Background(), args); err == nil {
			t.Fatalf("accepted %#v", args)
		}
	}
}

func TestReadSkillRejectsOversizedAsset(t *testing.T) {
	root := t.TempDir()
	t.Setenv("VIBES_MCP_SKILLS_ROOT", root)
	skill := filepath.Join(root, "large")
	if err := os.MkdirAll(skill, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skill, "SKILL.md"), make([]byte, maxSkillReadBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := newReadSkillHandler()(context.Background(), map[string]any{"name": "large"}); err == nil {
		t.Fatal("oversized skill accepted")
	}
}
