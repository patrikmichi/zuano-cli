package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// uploadGateway answers tools/call on the aggregate endpoint and keeps the
// arguments. Its checks are the strict schemas of lib/skills/mcp-tools.ts:
// createArgs and updateArgs name exactly these keys, and a file is exactly
// {path, content}.
func uploadGateway(t *testing.T, calls *[]map[string]any) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/mcp" {
			t.Errorf("path = %s, want /api/mcp", r.URL.Path)
		}
		var req struct {
			Method string `json:"method"`
			Params struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			} `json:"params"`
		}
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &req)
		w.Header().Set("Content-Type", "application/json")
		if req.Method != "tools/call" {
			_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{}}`))
			return
		}
		allowed := map[string]map[string]bool{
			"skill_create": {"name": true, "description": true, "files": true, "archive_base64": true, "scope": true},
			"skill_update": {"skill_id": true, "description": true, "files": true, "archive_base64": true, "scope": true},
		}[req.Params.Name]
		for k := range req.Params.Arguments {
			if !allowed[k] {
				t.Errorf("%s: the gateway's schema has no %q", req.Params.Name, k)
			}
		}
		for _, f := range req.Params.Arguments["files"].([]any) {
			if m := f.(map[string]any); len(m) != 2 || m["path"] == nil || m["content"] == nil {
				t.Errorf("file = %v, want only path and content", m)
			}
		}
		*calls = append(*calls, req.Params.Arguments)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":1,"result":{"content":[{"type":"text","text":"{\"skill_id\":\"res_1\",\"version\":\"0.0.1\",\"status\":\"draft\"}"}]}}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runUpload(t *testing.T, srv *httptest.Server, args ...string) (string, error) {
	t.Setenv("ZUANO_API_KEY", "test-bearer-token")
	cmd := SkillUploadCmd()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(append(args, "--gateway-url", srv.URL))
	err := cmd.Execute()
	return out.String(), err
}

func writeSkillTree(t *testing.T, files map[string]string) string {
	dir := t.TempDir()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestSkillUploadSendsSkillMdAndSupportingFiles(t *testing.T) {
	var calls []map[string]any
	srv := uploadGateway(t, &calls)
	dir := writeSkillTree(t, map[string]string{"SKILL.md": "---\nname: x\ndescription: d\n---\nbody", "references/guide.md": "g", ".git/config": "ignored"})
	out, err := runUpload(t, srv, dir, "--scope", "org")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(calls) != 1 || calls[0]["scope"] != "org" {
		t.Fatalf("calls = %v", calls)
	}
	files := calls[0]["files"].([]any)
	if len(files) != 2 || files[0].(map[string]any)["path"] != "SKILL.md" || files[1].(map[string]any)["path"] != "references/guide.md" {
		t.Errorf("files = %v", files)
	}
}

func TestSkillUploadUpdatesAnExistingSkill(t *testing.T) {
	var calls []map[string]any
	srv := uploadGateway(t, &calls)
	dir := writeSkillTree(t, map[string]string{"SKILL.md": "x"})
	if _, err := runUpload(t, srv, dir, "--skill-id", "res_9"); err != nil {
		t.Fatal(err)
	}
	if calls[0]["skill_id"] != "res_9" || calls[0]["scope"] != "personal" {
		t.Errorf("args = %v", calls[0])
	}
}

func TestSkillUploadRefusesWhatTheGatewayWouldRefuse(t *testing.T) {
	var calls []map[string]any
	srv := uploadGateway(t, &calls)
	big := strings.Repeat("a", 1<<20+1)
	cases := map[string]map[string]string{
		"no SKILL.md":        {"README.md": "x"},
		"binary file":        {"SKILL.md": "x", "a.bin": "a\x00b"},
		"not UTF-8":          {"SKILL.md": "x", "a.txt": "\xff\xfe"},
		"file too large":     {"SKILL.md": "x", "a.txt": big},
		"reserved name":      {"SKILL.md": "x", "aux.txt": "x"},
		"lowercase skill.md": {"skill.md": "x"},
	}
	for name, files := range cases {
		dir := writeSkillTree(t, files)
		if _, err := runUpload(t, srv, dir); err == nil {
			t.Errorf("%s: the upload went ahead", name)
		}
	}
	if len(calls) != 0 {
		t.Errorf("the gateway was called %d times", len(calls))
	}
}

func TestSkillUploadRefusesALink(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("links need privileges on Windows")
	}
	var calls []map[string]any
	srv := uploadGateway(t, &calls)
	dir := writeSkillTree(t, map[string]string{"SKILL.md": "x"})
	if err := os.Symlink("/etc/hostname", filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	if _, err := runUpload(t, srv, dir); err == nil || len(calls) != 0 {
		t.Fatalf("err = %v, calls = %d", err, len(calls))
	}
}
