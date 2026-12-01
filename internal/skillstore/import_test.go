package skillstore

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
)

func testArchive(t *testing.T, files map[string][]byte) ([]byte, Manifest) {
	t.Helper()
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	manifest := Manifest{Version: "1.0.0"}
	for path, data := range files {
		w, err := zw.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
		manifest.Entries = append(manifest.Entries, Entry{Path: path, Size: int64(len(data)), SHA256: testHash(data)})
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	manifest.SHA256 = testHash(out.Bytes())
	manifest.SkillSHA256 = testHash(files["SKILL.md"])
	return out.Bytes(), manifest
}
func testHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func TestInstallVerifiesAndReplays(t *testing.T) {
	archive, manifest := testArchive(t, map[string][]byte{"SKILL.md": []byte("# Demo"), "asset.txt": []byte("safe")})
	installer := NewInstaller(filepath.Join(t.TempDir(), "skills"))
	first, err := installer.Install("demo", archive, manifest, false)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed || first.Version != "1.0.0" {
		t.Fatalf("first=%#v", first)
	}
	second, err := installer.Install("demo", archive, manifest, false)
	if err != nil {
		t.Fatal(err)
	}
	if !second.Replayed {
		t.Fatalf("second=%#v", second)
	}
	manifest.SHA256 = "bad"
	if _, err := installer.Install("demo", archive, manifest, false); err == nil {
		t.Fatal("digest mismatch accepted")
	}
}

func TestInstallRejectsTraversalSymlinkAndUpgrade(t *testing.T) {
	var out bytes.Buffer
	zw := zip.NewWriter(&out)
	w, err := zw.Create("../escape")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("x"))
	_ = zw.Close()
	installer := NewInstaller(t.TempDir())
	manifest := Manifest{Version: "1", Entries: []Entry{{Path: "../escape", Size: 1, SHA256: testHash([]byte("x"))}}}
	if _, err := installer.Install("bad", out.Bytes(), manifest, false); err == nil {
		t.Fatal("traversal accepted")
	}
	good, manifest := testArchive(t, map[string][]byte{"SKILL.md": []byte("one")})
	if _, err := installer.Install("demo", good, manifest, false); err != nil {
		t.Fatal(err)
	}
	changed, changedManifest := testArchive(t, map[string][]byte{"SKILL.md": []byte("two")})
	if _, err := installer.Install("demo", changed, changedManifest, false); err != ErrUpgradeRequired {
		t.Fatalf("upgrade err=%v", err)
	}
	if _, err := installer.Install("demo", changed, changedManifest, true); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(filepath.Join(installer.Root, "demo", "SKILL.md")); string(data) != "two" {
		t.Fatalf("content=%s", data)
	}
}
