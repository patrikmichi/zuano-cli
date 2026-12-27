package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, src string) {
	t.Helper()
	full := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
}

func tree(t *testing.T) string {
	root := t.TempDir()
	write(t, root, "app/api/v1/things/[id]/route.ts", "export const GET = a;\nexport async function POST() {}\n")
	write(t, root, "app/api/files/[...path]/route.ts", "export { GET, PUT } from './x';\n")
	write(t, root, "app/api/(group)/plain/route.ts", "export const DELETE = a;\n")
	// The JSON 404 catch-alls serve nothing.
	write(t, root, "app/api/[service]/route.ts", "import { apiNotFound } from 'x';\nexport const GET = w('/api/[service]', () => apiNotFound());\nexport const POST = w('/api/[service]', () => apiNotFound());\n")
	write(t, root, "app/api/[service]/[...rest]/route.ts", "export const GET = () => apiNotFound();\n")
	// A handler that does something besides answering 404 is a route.
	write(t, root, "app/api/[service]/call/route.ts", "export const POST = () => { run(); return apiNotFound(); };\n")
	write(t, root, "app/m/page/route.ts", "export const GET = a;\n")
	write(t, root, "app/api/v1/things/readme.ts", "export const GET = a;\n")
	return root
}

func TestRoutesListsHandlersAndLeavesOutTheNotFoundCatchAlls(t *testing.T) {
	got, err := routes(tree(t))
	if err != nil {
		t.Fatal(err)
	}
	want := "DELETE /api/plain,GET /api/files/{*},GET /api/v1/things/{},GET /m/page,POST /api/v1/things/{},POST /api/{}/call,PUT /api/files/{*}"
	if strings.Join(got, ",") != want {
		t.Errorf("routes =\n%s\nwant\n%s", strings.Join(got, ","), want)
	}
	for _, r := range got {
		if r == "GET /api/{}" || r == "GET /api/{}/{*}" || r == "POST /api/{}" {
			t.Errorf("the catch-all %s is listed", r)
		}
	}
}

func TestOnlyNotFound(t *testing.T) {
	for src, want := range map[string]bool{
		"export const GET = () => apiNotFound();":                                          true,
		"export const GET = () => apiNotFound();\nexport const PUT = () => apiNotFound();": true,
		"export const GET = () => apiNotFound();\nexport const PUT = other;":               false,
		"export const GET = other;":                                                        false,
		"":                                                                                 false,
	} {
		if got := onlyNotFound(src); got != want {
			t.Errorf("onlyNotFound(%q) = %v", src, got)
		}
	}
}

func TestRunWritesThenChecksTheFixture(t *testing.T) {
	root := tree(t)
	out := filepath.Join(t.TempDir(), "routes.txt")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-gateway", root, "-out", out}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "wrote 7 routes") {
		t.Fatalf("write: %d %s %s", code, stdout.String(), stderr.String())
	}
	if code := run([]string{"-gateway", root, "-out", out, "-check"}, &stdout, &stderr); code != 0 {
		t.Fatalf("check of a fresh fixture: %d %s", code, stderr.String())
	}
	write(t, root, "app/api/v1/new/route.ts", "export const GET = a;\n")
	stderr.Reset()
	if code := run([]string{"-gateway", root, "-out", out, "-check"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "out of date") {
		t.Errorf("check of a stale fixture: %d %s", code, stderr.String())
	}
}

func TestRunRefusesWhatItCannotDo(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run(nil, &stdout, &stderr); code != 2 {
		t.Errorf("no gateway: %d", code)
	}
	if code := run([]string{"-nope"}, &stdout, &stderr); code != 2 {
		t.Errorf("bad flag: %d", code)
	}
	if code := run([]string{"-gateway", filepath.Join(t.TempDir(), "missing"), "-check", "-out", filepath.Join(t.TempDir(), "x")}, &stdout, &stderr); code != 1 {
		t.Errorf("missing checkout or fixture: %d", code)
	}
	root := tree(t)
	if code := run([]string{"-gateway", root, "-check", "-out", filepath.Join(t.TempDir(), "absent.txt")}, &stdout, &stderr); code != 1 {
		t.Errorf("missing fixture: %d", code)
	}
	if code := run([]string{"-gateway", root, "-out", filepath.Join(t.TempDir(), "no", "dir", "x.txt")}, &stdout, &stderr); code != 1 {
		t.Errorf("unwritable fixture: %d", code)
	}
}
