package cli

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// filesCatalog serves a skill whose version carries supporting files, with the
// routes and headers docs/reference/skill-signing.md describes (unsigned: no
// signing key is configured on the gateway).
func filesCatalog(t *testing.T, id string, files map[string]string, serve func(path, content string) string) *httptest.Server {
	t.Helper()
	bundle := buildCanonicalSkillBundle(t, "pr-triage")
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var parts []string
	for _, p := range paths {
		parts = append(parts, fmt.Sprintf(`{"executable":false,"path":%q,"sha256":"%s","size":%d}`, p, sha256HexOfBundle([]byte(files[p])), len(files[p])))
	}
	entries := "[" + strings.Join(parts, ",") + "]"
	listHash := sha256HexOfBundle([]byte(entries))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		prefix := "/api/catalog/skills/" + id
		switch {
		case r.URL.Path == prefix+"/download":
			w.Header().Set("X-Skill-Content-Sha256", sha256HexOfBundle(bundle))
			w.Header().Set("X-Skill-Version", "1.4.2")
			w.Header().Set("X-Skill-Catalog-Id", id)
			w.Header().Set("X-Skill-Scan-Verdict", "approved")
			w.Header().Set("X-Skill-Files-Sha256", listHash)
			_, _ = w.Write(bundle)
		case r.URL.Path == prefix+"/files":
			_, _ = w.Write([]byte(`{"content_sha256":"` + sha256HexOfBundle(bundle) + `","files":` + entries + `,"files_sha256":"` + listHash + `","id":"` + id + `","version":"1.4.2"}`))
		case strings.HasPrefix(r.URL.Path, prefix+"/files/"):
			sha := strings.TrimPrefix(r.URL.Path, prefix+"/files/")
			for p, c := range files {
				if sha256HexOfBundle([]byte(c)) == sha {
					w.Header().Set("X-Skill-File-Path", p)
					_, _ = w.Write([]byte(serve(p, c)))
					return
				}
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func installFrom(t *testing.T, id, url string) error {
	t.Helper()
	cmd := SkillInstallCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{id, "--to", "claude", "--gateway-url", url})
	return cmd.Execute()
}

func supportEnv(t *testing.T) string {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("ZUANO_API_KEY", "test-bearer-token")
	return filepath.Join(home, ".claude", "skills", "pr-triage")
}

var guideFiles = map[string]string{"references/guide.md": "# guide\n", "notes.txt": "notes\n"}

func identity(_, c string) string { return c }

func TestSkillInstallWritesSupportingFilesAsPlainFilesAndRollbackRemovesThem(t *testing.T) {
	dir := supportEnv(t)
	srv := filesCatalog(t, "res_f", guideFiles, identity)
	if err := installFrom(t, "res_f", srv.URL); err != nil {
		t.Fatal(err)
	}
	for p, c := range guideFiles {
		full := filepath.Join(dir, filepath.FromSlash(p))
		got, err := os.ReadFile(full)
		if err != nil || string(got) != c {
			t.Fatalf("%s = %q, %v", p, got, err)
		}
		if info, _ := os.Stat(full); info.Mode()&0o111 != 0 && os.PathSeparator == '/' {
			t.Errorf("%s is executable (%v)", p, info.Mode())
		}
	}
	cmd := SkillRollbackCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetArgs([]string{"--last"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	for p := range guideFiles {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(p))); err == nil {
			t.Errorf("rollback left %s", p)
		}
	}
}

func TestSkillInstallWritesNothingWhenOneFileDoesNotMatch(t *testing.T) {
	dir := supportEnv(t)
	srv := filesCatalog(t, "res_f", guideFiles, func(p, c string) string {
		if p == "notes.txt" {
			return c + "tampered"
		}
		return c
	})
	if err := installFrom(t, "res_f", srv.URL); err == nil {
		t.Fatal("the install went ahead")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("%s was created", dir)
	}
}

func TestSkillInstallRefusesAFolderThatIsALink(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("links need privileges on Windows")
	}
	dir := supportEnv(t)
	outside := t.TempDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "references")); err != nil {
		t.Fatal(err)
	}
	srv := filesCatalog(t, "res_f", guideFiles, identity)
	if err := installFrom(t, "res_f", srv.URL); err == nil {
		t.Fatal("the install went through a link")
	}
	if entries, _ := os.ReadDir(outside); len(entries) != 0 {
		t.Errorf("a file was written outside the skill: %v", entries)
	}
	if _, err := os.Stat(filepath.Join(dir, "notes.txt")); err == nil {
		t.Error("another file was written before the refusal")
	}
}

func TestSkillInstallOverAPartialEarlierInstall(t *testing.T) {
	dir := supportEnv(t)
	if err := os.MkdirAll(filepath.Join(dir, "references"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A file the gateway's version also lists, identical: a retry finishes the job.
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("notes\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := filesCatalog(t, "res_f", guideFiles, identity)
	if err := installFrom(t, "res_f", srv.URL); err != nil {
		t.Fatalf("a retry over identical files failed: %v", err)
	}
	// A file with other content is never overwritten.
	other := t.TempDir()
	t.Setenv("HOME", other)
	dir2 := filepath.Join(other, ".claude", "skills", "pr-triage")
	if err := os.MkdirAll(dir2, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir2, "notes.txt"), []byte("mine\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := installFrom(t, "res_f", srv.URL); err == nil {
		t.Fatal("a different existing file was overwritten")
	}
	if got, _ := os.ReadFile(filepath.Join(dir2, "notes.txt")); string(got) != "mine\n" {
		t.Errorf("notes.txt = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir2, "references", "guide.md")); err == nil {
		t.Error("a file was written before the conflict was found")
	}
}
