package catalog

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/patrikmichi/zuano-cli/internal/signing"
)

// filesGateway serves a skill with supporting files the way
// docs/reference/skill-signing.md describes: the download carries
// X-Skill-Files-Sha256 and signs it, the list is signed canonical JSON, and
// each file is served by its hash.
type filesGateway struct {
	t        *testing.T
	priv     ed25519.PrivateKey
	key      signing.Key
	bundle   []byte
	files    map[string]string
	listPath map[string]string // overrides the path a file is served under
	// tamper hooks
	signWithoutFiles bool
	breakFile        string
	listBody         string
}

func newFilesGateway(t *testing.T, files map[string]string) *filesGateway {
	priv, key := signingFixture()
	return &filesGateway{t: t, priv: priv, key: key, bundle: simpleBundle(t), files: files}
}

func (g *filesGateway) entries() (json string, hash string) {
	paths := make([]string, 0, len(g.files))
	for p := range g.files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	parts := make([]string, len(paths))
	for i, p := range paths {
		parts[i] = fmt.Sprintf(`{"executable":false,"path":%q,"sha256":"%s","size":%d}`, p, sha256HexOf([]byte(g.files[p])), len(g.files[p]))
	}
	json = "[" + strings.Join(parts, ",") + "]"
	return json, sha256HexOf([]byte(json))
}

func (g *filesGateway) doer() Doer {
	entries, hash := g.entries()
	return newFakeGateway(g.t, func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		switch {
		case strings.HasSuffix(r.URL.Path, "/download"):
			signed := `{"files_sha256":"` + hash + `","id":"` + signedFixtureID + `","sha256":"` + sha256HexOf(g.bundle) + `","verdict":` + gatewayVerdictJSON + `,"version":"` + signedFixtureVersion + `"}`
			if g.signWithoutFiles {
				signed = `{"id":"` + signedFixtureID + `","sha256":"` + sha256HexOf(g.bundle) + `","verdict":` + gatewayVerdictJSON + `,"version":"` + signedFixtureVersion + `"}`
			}
			h.Set(headerContentSha256, sha256HexOf(g.bundle))
			h.Set(headerScanVerdict, base64.StdEncoding.EncodeToString([]byte(shuffledVerdictJSON)))
			h.Set(headerVersion, signedFixtureVersion)
			h.Set(headerCatalogID, signedFixtureID)
			h.Set(headerFilesSha256, hash)
			h.Set(signing.HeaderSignature, base64.StdEncoding.EncodeToString(ed25519.Sign(g.priv, []byte(signed))))
			h.Set(signing.HeaderKeyID, g.key.KID)
			_, _ = w.Write(g.bundle)
		case strings.HasSuffix(r.URL.Path, "/files"):
			if r.URL.Query().Get("version") != signedFixtureVersion {
				http.Error(w, "wrong version", 400)
				return
			}
			body := `{"content_sha256":"` + sha256HexOf(g.bundle) + `","files":` + entries + `,"files_sha256":"` + hash + `","id":"` + signedFixtureID + `","version":"` + signedFixtureVersion + `"}`
			if g.listBody != "" {
				body = g.listBody
			}
			h.Set(signing.HeaderContentSignature, base64.StdEncoding.EncodeToString(ed25519.Sign(g.priv, []byte(body))))
			h.Set(signing.HeaderContentKeyID, g.key.KID)
			_, _ = w.Write([]byte(body))
		default:
			sha := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			for p, c := range g.files {
				if sha256HexOf([]byte(c)) == sha {
					if alt, ok := g.listPath[p]; ok {
						p = alt
					}
					h.Set("X-Skill-File-Path", p)
					if g.breakFile == p {
						c += "!"
					}
					_, _ = w.Write([]byte(c))
					return
				}
			}
			http.NotFound(w, r)
		}
	})
}

func (g *filesGateway) fetch(require bool) (resources map[string]string, err error) {
	skill, err := FetchSkill(g.doer(), signedFixtureID, signedFixtureVersion, "", WithSigning(signing.Policy{Keys: []signing.Key{g.key}, Require: require}, &bytes.Buffer{}))
	if err != nil {
		if skill != nil {
			g.t.Fatalf("a skill came back with the error %v", err)
		}
		return nil, err
	}
	resources = map[string]string{}
	for p, rf := range skill.Resources {
		if rf.Mode&0o111 != 0 && g.files[p] != "" {
			g.t.Errorf("supporting file %s is executable (%v)", p, rf.Mode)
		}
		resources[p] = string(rf.Data)
	}
	return resources, nil
}

func TestSupportFilesAreVerifiedThenAddedAsPlainFiles(t *testing.T) {
	g := newFilesGateway(t, map[string]string{"references/guide.md": "# guide\n", "notes.txt": "n\n", "z/deep/er.md": "x"})
	got, err := g.fetch(true)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	for p, c := range g.files {
		if got[p] != c {
			t.Errorf("%s = %q, want %q", p, got[p], c)
		}
	}
	if got["scripts/run.sh"] == "" {
		t.Error("the bundle's own files were lost")
	}
}

func TestSupportFilesRefusedWhenAnythingDoesNotMatch(t *testing.T) {
	files := func() map[string]string { return map[string]string{"a.md": "alpha", "b.md": "beta"} }
	cases := map[string]func(g *filesGateway){
		"a file differs from its hash":             func(g *filesGateway) { g.breakFile = "b.md" },
		"the signed download does not cover files": func(g *filesGateway) { g.signWithoutFiles = true },
		"the list names another hash than the head": func(g *filesGateway) {
			_, h := g.entries()
			g.listBody = `{"content_sha256":"` + sha256HexOf(g.bundle) + `","files":[],"files_sha256":"` + h + `","id":"res_1","version":"1.4.2"}`
		},
		"a file is served under another path": func(g *filesGateway) { g.listPath = map[string]string{"a.md": "evil.md"} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			g := newFilesGateway(t, files())
			mutate(g)
			if _, err := g.fetch(true); err == nil {
				t.Fatal("the install went ahead")
			}
		})
	}
}

func TestSupportFileListWithAWrongSignatureIsRefused(t *testing.T) {
	g := newFilesGateway(t, map[string]string{"a.md": "alpha"})
	doer := g.doer()
	// Pin a different key than the one that signs the list.
	otherKey := signing.Key{KID: "2026-10", Alg: "ed25519", PublicKey: base64.StdEncoding.EncodeToString(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{9}, ed25519.SeedSize)).Public().(ed25519.PublicKey))}
	if _, err := FetchSkill(doer, signedFixtureID, signedFixtureVersion, "", WithSigning(signing.Policy{Keys: []signing.Key{otherKey}}, &bytes.Buffer{})); err == nil {
		t.Fatal("a download signed by another key was accepted")
	}
}

func TestSupportFilePathsStayInsideTheSkillOnEveryPlatform(t *testing.T) {
	bad := []string{"", "/etc/passwd", "../x", "a/../../x", "a/./b", "a//b", `a\b`, "C:/x", "a:b", "a/b/", "con", "dir/NUL.txt", "com1", "LPT9.md", "aux.", "trail ", "x.", "a/b ./c",
		"skill.md", "SKILL.MD", "agents/OpenAI.yaml", "a\x00b", "a\nb", "q?.md", strings.Repeat("a", 301)}
	for _, p := range bad {
		if err := SafeSupportPath(p); err == nil {
			t.Errorf("%q was accepted", p)
		}
	}
	for _, p := range []string{"notes.md", "references/guide.md", "a-b_c.d/e.txt", "console.md", "comx/file", "com10"} {
		if err := SafeSupportPath(p); err != nil {
			t.Errorf("%q refused: %v", p, err)
		}
	}
}

func TestSupportFileListIsHeldToTheGatewaysLimits(t *testing.T) {
	entry := func(p string, size int64) fileListEntry {
		return fileListEntry{Path: p, Size: size, SHA256: strings.Repeat("a", 64)}
	}
	var many []fileListEntry
	for i := 0; i < 200; i++ {
		many = append(many, entry(fmt.Sprintf("f%d", i), 1))
	}
	exec := entry("x.sh", 1)
	exec.Executable = true
	cases := map[string][]fileListEntry{
		"too many":              many,
		"one too large":         {entry("a", 1<<20+1)},
		"too large together":    {entry("a", 1<<20), entry("b", 1<<20), entry("c", 1<<20), entry("d", 1<<20), entry("e", 1<<20), entry("f", 1)},
		"same in another case":  {entry("Notes.md", 1), entry("notes.MD", 1)},
		"file and folder":       {entry("a/b", 1), entry("a/b/c", 1)},
		"file and folder cased": {entry("A", 1), entry("a/c", 1)},
		"executable":            {exec},
	}
	for name, list := range cases {
		if err := checkList(list); err == nil {
			t.Errorf("%s: the list was accepted", name)
		}
	}
	if err := checkList(many[:199]); err != nil {
		t.Errorf("199 files refused: %v", err)
	}
}

func TestSupportFileCollidingWithTheBundleIsRefused(t *testing.T) {
	g := newFilesGateway(t, map[string]string{"Scripts/Run.sh": "echo"})
	if _, err := g.fetch(true); err == nil {
		t.Fatal("a file that differs from the bundle's only in letter case was added")
	}
}

// With --allow-unsigned a gateway that signs nothing has no signed list either;
// a signed download or --require-signature still demands a verified list.
func TestSupportFileListSignatureFollowsTheDownload(t *testing.T) {
	g := newFilesGateway(t, map[string]string{"notes.txt": "n\n"})
	inner := g.doer()
	unsigned := doerFunc(func(ctx context.Context, path string) (*http.Response, error) {
		resp, err := inner.GetContext(ctx, path)
		if err == nil {
			for _, h := range []string{signing.HeaderSignature, signing.HeaderKeyID, signing.HeaderContentSignature, signing.HeaderContentKeyID} {
				resp.Header.Del(h)
			}
		}
		return resp, err
	})
	if _, err := FetchSkill(unsigned, signedFixtureID, signedFixtureVersion, "", WithSigning(signing.Policy{Keys: []signing.Key{g.key}}, &bytes.Buffer{})); err != nil {
		t.Errorf("an unsigned download with an unsigned list, allowed: %v", err)
	}
	if _, err := FetchSkill(unsigned, signedFixtureID, signedFixtureVersion, "", WithSigning(signing.Policy{Keys: []signing.Key{g.key}, Require: true}, &bytes.Buffer{})); err == nil {
		t.Error("required, but an unsigned download was accepted")
	}
}

type doerFunc func(ctx context.Context, path string) (*http.Response, error)

func (f doerFunc) GetContext(ctx context.Context, path string) (*http.Response, error) {
	return f(ctx, path)
}
