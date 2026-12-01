package mcpadapter

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxSkillReadBytes = 20_000

func skillRoot() string {
	root := os.Getenv("VIBES_MCP_SKILLS_ROOT")
	if root == "" {
		root = filepath.Join(os.Getenv("VIBES_WORKSPACE"), ".vibes", "skills")
	}
	return filepath.Clean(root)
}

func newReadSkillHandler() Handler {
	return func(_ context.Context, args map[string]any) (interface{}, error) {
		name, _ := args["name"].(string)
		asset, _ := args["path"].(string)
		name = strings.TrimSpace(name)
		if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
			return nil, fmt.Errorf("name must be one installed skill id")
		}
		if asset == "" {
			asset = "SKILL.md"
		}
		asset = filepath.Clean(filepath.FromSlash(asset))
		if asset == "." || filepath.IsAbs(asset) || asset == ".." || strings.HasPrefix(asset, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("path must stay within the skill")
		}
		root, err := filepath.Abs(skillRoot())
		if err != nil {
			return nil, err
		}
		path := filepath.Join(root, name, asset)
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("skill asset not found")
		}
		rel, err := filepath.Rel(root, resolved)
		if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("skill asset escapes installed skills root")
		}
		info, err := os.Stat(resolved)
		if err != nil || !info.Mode().IsRegular() {
			return nil, fmt.Errorf("skill asset is not a regular file")
		}
		if info.Size() > maxSkillReadBytes {
			return nil, fmt.Errorf("skill asset exceeds %d bytes", maxSkillReadBytes)
		}
		data, err := os.ReadFile(resolved)
		if err != nil {
			return nil, err
		}
		if len(data) > maxSkillReadBytes {
			data = data[:maxSkillReadBytes]
		}
		return map[string]any{"name": name, "path": filepath.ToSlash(asset), "bytes": len(data), "content": string(data)}, nil
	}
}
