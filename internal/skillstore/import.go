package skillstore

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	MaxArchiveBytes       = 16 << 20
	MaxUncompressedBytes  = 50 << 20
	MaxFileBytes          = 16 << 20
	MaxFileCount          = 512
	installedManifestFile = ".vibes-skill.json"
)

var (
	ErrAlreadyInstalled = errors.New("skill is already installed")
	ErrUpgradeRequired  = errors.New("installed skill differs; an explicit upgrade is required")
	ErrInvalidArchive   = errors.New("invalid skill archive")
)

type Entry struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Manifest struct {
	Version     string  `json:"version"`
	SHA256      string  `json:"sha256,omitempty"`
	Entries     []Entry `json:"entries"`
	SkillSHA256 string  `json:"skill_sha256,omitempty"`
}

type InstallReceipt struct {
	Name          string   `json:"name"`
	Version       string   `json:"version"`
	ArchiveSHA256 string   `json:"archive_sha256"`
	Manifest      Manifest `json:"manifest"`
	Replayed      bool     `json:"replayed,omitempty"`
}

type Installer struct{ Root string }

func NewInstaller(root string) *Installer { return &Installer{Root: filepath.Clean(root)} }

func (i *Installer) Install(name string, archive []byte, manifest Manifest, explicitUpgrade bool) (InstallReceipt, error) {
	if len(archive) == 0 || len(archive) > MaxArchiveBytes {
		return InstallReceipt{}, fmt.Errorf("%w: archive size is out of bounds", ErrInvalidArchive)
	}
	if !validName(name) {
		return InstallReceipt{}, fmt.Errorf("%w: invalid skill name", ErrInvalidArchive)
	}
	if manifest.Version == "" || len(manifest.Entries) == 0 || len(manifest.Entries) > MaxFileCount {
		return InstallReceipt{}, fmt.Errorf("%w: incomplete manifest", ErrInvalidArchive)
	}
	archiveHash := sha256Hex(archive)
	if manifest.SHA256 != "" && !equalDigest(manifest.SHA256, archiveHash) {
		return InstallReceipt{}, fmt.Errorf("%w: archive digest mismatch", ErrInvalidArchive)
	}

	root, err := filepath.Abs(i.Root)
	if err != nil {
		return InstallReceipt{}, err
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return InstallReceipt{}, err
	}
	dest := filepath.Join(root, name)
	if raw, err := os.ReadFile(filepath.Join(dest, installedManifestFile)); err == nil {
		var existing InstallReceipt
		if json.Unmarshal(raw, &existing) == nil && existing.ArchiveSHA256 == archiveHash && existing.Version == manifest.Version {
			existing.Replayed = true
			return existing, nil
		}
		if !explicitUpgrade {
			return InstallReceipt{}, ErrUpgradeRequired
		}
	}

	tmp, err := os.MkdirTemp(root, "."+name+"-install-")
	if err != nil {
		return InstallReceipt{}, err
	}
	defer os.RemoveAll(tmp)
	if err := extractAndVerify(tmp, archive, manifest); err != nil {
		return InstallReceipt{}, err
	}
	receipt := InstallReceipt{Name: name, Version: manifest.Version, ArchiveSHA256: archiveHash, Manifest: manifest}
	encoded, err := json.MarshalIndent(receipt, "", "  ")
	if err != nil {
		return InstallReceipt{}, err
	}
	if err := os.WriteFile(filepath.Join(tmp, installedManifestFile), append(encoded, '\n'), 0o600); err != nil {
		return InstallReceipt{}, err
	}
	backup := ""
	if _, err := os.Stat(dest); err == nil {
		backup = dest + ".previous"
		os.RemoveAll(backup)
		if err := os.Rename(dest, backup); err != nil {
			return InstallReceipt{}, err
		}
	}
	if err := os.Rename(tmp, dest); err != nil {
		if backup != "" {
			_ = os.Rename(backup, dest)
		}
		return InstallReceipt{}, err
	}
	if backup != "" {
		_ = os.RemoveAll(backup)
	}
	return receipt, nil
}

func extractAndVerify(root string, archive []byte, manifest Manifest) error {
	reader, err := zip.NewReader(strings.NewReader(string(archive)), int64(len(archive)))
	if err != nil {
		return fmt.Errorf("%w: zip reader: %v", ErrInvalidArchive, err)
	}
	expected := make(map[string]Entry, len(manifest.Entries))
	for _, entry := range manifest.Entries {
		path := filepath.Clean(filepath.FromSlash(entry.Path))
		if path == "." || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) || entry.Path != filepath.ToSlash(path) || entry.Size < 0 || entry.Size > MaxFileBytes || !validDigest(entry.SHA256) || expected[entry.Path].Path != "" {
			return fmt.Errorf("%w: unsafe or duplicate manifest entry %q", ErrInvalidArchive, entry.Path)
		}
		expected[entry.Path] = entry
	}
	if _, ok := expected["SKILL.md"]; !ok {
		return fmt.Errorf("%w: SKILL.md is required", ErrInvalidArchive)
	}
	seen := make(map[string]bool, len(expected))
	var total int64
	for _, file := range reader.File {
		path := filepath.Clean(filepath.FromSlash(file.Name))
		if file.Mode()&os.ModeSymlink != 0 || path == "." || filepath.IsAbs(path) || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) || file.Name != filepath.ToSlash(path) {
			return fmt.Errorf("%w: unsafe archive path %q", ErrInvalidArchive, file.Name)
		}
		spec, ok := expected[file.Name]
		if !ok {
			return fmt.Errorf("%w: unlisted archive entry %q", ErrInvalidArchive, file.Name)
		}
		if seen[file.Name] {
			return fmt.Errorf("%w: duplicate archive entry %q", ErrInvalidArchive, file.Name)
		}
		seen[file.Name] = true
		if file.UncompressedSize64 > uint64(MaxFileBytes) || file.UncompressedSize64 != uint64(spec.Size) {
			return fmt.Errorf("%w: entry size mismatch for %s", ErrInvalidArchive, file.Name)
		}
		total += int64(file.UncompressedSize64)
		if total > MaxUncompressedBytes {
			return fmt.Errorf("%w: archive expands beyond %d bytes", ErrInvalidArchive, MaxUncompressedBytes)
		}
		out := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(out), 0o700); err != nil {
			return err
		}
		in, err := file.Open()
		if err != nil {
			return err
		}
		data, readErr := io.ReadAll(io.LimitReader(in, MaxFileBytes+1))
		closeErr := in.Close()
		if readErr != nil {
			return readErr
		}
		if closeErr != nil {
			return closeErr
		}
		if int64(len(data)) != spec.Size || !equalDigest(spec.SHA256, sha256Hex(data)) {
			return fmt.Errorf("%w: digest mismatch for %s", ErrInvalidArchive, file.Name)
		}
		if err := os.WriteFile(out, data, 0o600); err != nil {
			return err
		}
	}
	if len(seen) != len(expected) {
		return fmt.Errorf("%w: archive is missing manifest entries", ErrInvalidArchive)
	}
	if manifest.SkillSHA256 != "" {
		data, err := os.ReadFile(filepath.Join(root, "SKILL.md"))
		if err != nil {
			return err
		}
		if !equalDigest(manifest.SkillSHA256, sha256Hex(data)) {
			return fmt.Errorf("%w: SKILL.md digest mismatch", ErrInvalidArchive)
		}
	}
	return nil
}

func validName(value string) bool {
	return value != "" && value != "." && value != ".." && filepath.Base(value) == value && !strings.ContainsAny(value, `/\\`)
}
func validDigest(value string) bool {
	if len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}
func equalDigest(a, b string) bool { return strings.EqualFold(a, b) }
func sha256Hex(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }
