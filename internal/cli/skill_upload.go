package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/spf13/cobra"

	"github.com/patrikmichi/zuano-cli/internal/catalog"
	"github.com/patrikmichi/zuano-cli/internal/textsafe"
)

// The gateway's limits for a skill sent as files (lib/skills/mcp-tools.ts,
// lib/skills/files.ts): checked here so a refusal names the file before
// anything is sent.
const (
	uploadMaxFiles     = 200
	uploadMaxFileBytes = 1 << 20
	uploadMaxTotal     = 5 << 20
)

type skillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// readSkillFolder reads a skill folder as the text files the gateway takes:
// SKILL.md at its root and any other text files, never a link, and never a
// file that is not UTF-8 text.
func readSkillFolder(dir string) ([]skillFile, error) {
	var files []skillFile
	var total int64
	folded := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" && path != dir {
				return filepath.SkipDir
			}
			return nil
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.Name() == ".DS_Store" {
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("%s is a link or not a regular file; a skill is sent as plain text files only", textsafe.Clean(rel))
		}
		if rel != "SKILL.md" {
			if err := catalog.SafeSupportPath(rel); err != nil {
				return err
			}
		}
		if other, dup := folded[strings.ToLower(rel)]; dup {
			return fmt.Errorf("%s and %s differ only in letter case", textsafe.Clean(other), textsafe.Clean(rel))
		}
		folded[strings.ToLower(rel)] = rel
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if len(data) > uploadMaxFileBytes {
			return fmt.Errorf("%s is larger than %d bytes", textsafe.Clean(rel), uploadMaxFileBytes)
		}
		if !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
			return fmt.Errorf("%s is not UTF-8 text", textsafe.Clean(rel))
		}
		total += int64(len(data))
		files = append(files, skillFile{Path: rel, Content: string(data)})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(files) > uploadMaxFiles {
		return nil, fmt.Errorf("a skill has at most %d files; this one has %d", uploadMaxFiles, len(files))
	}
	if total > uploadMaxTotal {
		return nil, fmt.Errorf("the skill is larger than %d bytes", uploadMaxTotal)
	}
	if _, ok := folded["skill.md"]; !ok || folded["skill.md"] != "SKILL.md" {
		return nil, errors.New("the folder needs a SKILL.md at its root")
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })
	return files, nil
}

// SkillUploadCmd returns `zuano skill upload`.
func SkillUploadCmd() *cobra.Command {
	var f approvalFlags
	var scope, skillID string
	cmd := &cobra.Command{
		Use:   "upload <folder>",
		Short: "Save a skill folder, with its supporting files, as your own draft",
		Long: `Sends SKILL.md and the text files next to it. The skill is saved as a draft only you
can see. With --scope org it also goes to your organisation's review. Supporting
files are listed with the version by hash and are never run. Links, binary files
and paths outside the folder are refused before anything is sent. With --skill-id
it saves a new version of one of your own personal skills.`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := refuseInAgentMode(cmd.CommandPath()); err != nil {
				return err
			}
			if scope != "personal" && scope != "org" {
				return fmt.Errorf("--scope is personal or org, not %q", textsafe.Clean(scope))
			}
			files, err := readSkillFolder(args[0])
			if err != nil {
				return err
			}
			c, err := approvalsClient(f.gatewayURL)
			if err != nil {
				return err
			}
			raw, _ := json.Marshal(files)
			tool, rawArgs := "skill_create", []string(nil)
			if skillID != "" {
				tool, rawArgs = "skill_update", []string{"skill_id=" + skillID}
			}
			return callToolWithContext(cmd.Context(), c, "", tool, rawArgs, f.jsonOut, cmd.OutOrStdout(), callOpts{jsonArgs: []string{"files=" + string(raw), `scope="` + scope + `"`}})
		},
	}
	f.bind(cmd, "Print the gateway's answer as JSON")
	cmd.Flags().StringVar(&scope, "scope", "personal", "personal keeps it yours; org also sends it to review")
	cmd.Flags().StringVar(&skillID, "skill-id", "", "Save a new version of this personal skill")
	return cmd
}
