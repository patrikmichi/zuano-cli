package catalog

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/patrikmichi/zuano-cli/internal/signing"
)

// Limits the gateway holds a skill's supporting files to (lib/skills/files.ts
// and lib/skills/archive.ts); a list beyond them is refused here too.
const (
	maxSupportFiles     = 199
	maxSupportFileBytes = 1 << 20
	maxSupportTotal     = 5 << 20
	maxSupportPath      = 300
	maxFileListBytes    = 256 << 10
)

// SupportFile is a text file that comes with a skill version next to its
// SKILL.md. It is written, never run.
type SupportFile struct {
	Path string
	Data []byte
}

// fileListEntry is one item of the signed list GET .../files answers.
type fileListEntry struct {
	Path       string `json:"path"`
	Size       int64  `json:"size"`
	SHA256     string `json:"sha256"`
	Executable bool   `json:"executable"`
}

type fileList struct {
	ID            string          `json:"id"`
	Version       string          `json:"version"`
	ContentSHA256 string          `json:"content_sha256"`
	Files         []fileListEntry `json:"files"`
	FilesSHA256   string          `json:"files_sha256"`
}

// fetchSupportFiles reads the files that come with a version. Nothing is
// returned unless the list is the one the download named (its hash is in the
// signed download when the gateway signs), the list's own signature holds
// when keys are pinned, and every file matches its listed hash and size.
func fetchSupportFiles(ctx context.Context, doer Doer, id, version, channel, wantListHash string, keys []signing.Key, mustVerify bool, content string) ([]SupportFile, error) {
	q := url.Values{"version": {version}}
	if channel != "" {
		q.Set("channel", channel)
	}
	base := downloadPathPrefix + url.PathEscape(id) + "/files"
	body, hdr, err := getCapped(ctx, doer, base+"?"+q.Encode(), maxFileListBytes)
	if err != nil {
		return nil, fmt.Errorf("read the list of supporting files: %w", err)
	}
	if mustVerify || len(keys) > 0 && hdr.Get(signing.HeaderContentSignature) != "" {
		if err := signing.VerifyContent(keys, hdr, body); err != nil {
			return nil, fmt.Errorf("the list of supporting files: %w", err)
		}
	}
	var list fileList
	if err := json.Unmarshal(body, &list); err != nil {
		return nil, fmt.Errorf("the list of supporting files is not valid: %w", err)
	}
	if list.FilesSHA256 != wantListHash {
		return nil, errors.New("the list of supporting files is not the one the download names")
	}
	if got := listHash(list.Files); got != wantListHash {
		return nil, errors.New("the list of supporting files does not match its own hash")
	}
	if list.Version != version {
		return nil, fmt.Errorf("the list of supporting files is for version %s, not %s", list.Version, version)
	}
	if content != "" && list.ContentSHA256 != "" && list.ContentSHA256 != content {
		return nil, errors.New("the list of supporting files belongs to different content than the download")
	}
	if err := checkList(list.Files); err != nil {
		return nil, err
	}
	// Every file is fetched and compared before any is returned.
	out := make([]SupportFile, 0, len(list.Files))
	for _, e := range list.Files {
		data, hdr, err := getCapped(ctx, doer, base+"/"+e.SHA256+"?"+q.Encode(), e.Size)
		if err != nil {
			return nil, fmt.Errorf("fetch %s: %w", e.Path, err)
		}
		if int64(len(data)) != e.Size {
			return nil, fmt.Errorf("%s is %d bytes, the list says %d", e.Path, len(data), e.Size)
		}
		sum := sha256.Sum256(data)
		if hex.EncodeToString(sum[:]) != e.SHA256 {
			return nil, fmt.Errorf("%s does not match its listed hash", e.Path)
		}
		if p := hdr.Get("X-Skill-File-Path"); p != "" && p != e.Path {
			return nil, fmt.Errorf("the gateway sent %s where the list says %s", p, e.Path)
		}
		if !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
			return nil, fmt.Errorf("%s is not UTF-8 text", e.Path)
		}
		out = append(out, SupportFile{Path: e.Path, Data: data})
	}
	return out, nil
}

// getCapped reads a 200 answer of at most limit bytes.
func getCapped(ctx context.Context, doer Doer, path string, limit int64) ([]byte, http.Header, error) {
	resp, err := doer.GetContext(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if err := statusToError(resp.StatusCode, resp.Body); err != nil {
		return nil, nil, err
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, nil, err
	}
	if int64(len(data)) > limit {
		return nil, nil, fmt.Errorf("the answer is larger than the %d bytes expected", limit)
	}
	return data, resp.Header, nil
}

// listHash is the files_sha256 the gateway signs: the sha256 of the canonical
// JSON of the entries sorted by path.
func listHash(files []fileListEntry) string {
	sorted := append([]fileListEntry(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	items := make([]any, len(sorted))
	for i, f := range sorted {
		items[i] = map[string]any{"executable": f.Executable, "path": f.Path, "sha256": f.SHA256, "size": json.Number(fmt.Sprint(f.Size))}
	}
	raw, err := signing.CanonicalJSON(items)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// checkList refuses a list the gateway would not have made: too many or too
// large files, a path that leaves the skill folder or cannot exist on every
// platform, a name that differs from another only in letter case, or a file
// that claims to be executable.
func checkList(files []fileListEntry) error {
	if len(files) > maxSupportFiles {
		return fmt.Errorf("the skill lists %d supporting files; at most %d are allowed", len(files), maxSupportFiles)
	}
	var total int64
	folded := map[string]string{}
	for _, f := range files {
		if err := SafeSupportPath(f.Path); err != nil {
			return err
		}
		if f.Executable {
			return fmt.Errorf("%s is listed as executable; supporting files are never run", f.Path)
		}
		if f.Size < 0 || f.Size > maxSupportFileBytes {
			return fmt.Errorf("%s is larger than %d bytes", f.Path, maxSupportFileBytes)
		}
		total += f.Size
		key := strings.ToLower(f.Path)
		if other, dup := folded[key]; dup {
			return fmt.Errorf("%s and %s differ only in letter case", other, f.Path)
		}
		folded[key] = f.Path
	}
	if total > maxSupportTotal {
		return fmt.Errorf("the supporting files total more than %d bytes", maxSupportTotal)
	}
	for _, f := range files {
		for dir := f.Path; ; {
			i := strings.LastIndexByte(dir, '/')
			if i < 0 {
				break
			}
			dir = dir[:i]
			if other, clash := folded[strings.ToLower(dir)]; clash {
				return fmt.Errorf("%s is a file, and %s would need it to be a folder", other, f.Path)
			}
		}
	}
	return nil
}

var windowsDevices = map[string]bool{"con": true, "prn": true, "aux": true, "nul": true, "conin$": true, "conout$": true}

// SafeSupportPath refuses a path that is not inside the skill's folder on
// every platform: absolute, with a dot or empty segment, a backslash, a colon
// (a drive or a data stream), a control character, a Windows device name, a
// segment ending in a dot or space, or one of the files the installer makes
// itself.
func SafeSupportPath(p string) error {
	bad := func(why string) error {
		return fmt.Errorf("the supporting file path %q is refused: %s", printable(p), why)
	}
	if p == "" || len(p) > maxSupportPath {
		return bad("empty or too long")
	}
	if !utf8.ValidString(p) {
		return bad("not UTF-8")
	}
	if strings.HasPrefix(p, "/") {
		return bad("absolute")
	}
	for _, r := range p {
		switch {
		case r == '\\':
			return bad("contains a backslash")
		case r < 0x20 || r == 0x7f:
			return bad("contains a control character")
		case strings.ContainsRune(`:*?"<>|`, r):
			return bad("contains a character Windows does not allow in names")
		}
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return bad("has an empty, . or .. segment")
		}
		if strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") {
			return bad("a name ends in a dot or a space")
		}
		stem := strings.ToLower(seg)
		if i := strings.IndexByte(stem, '.'); i >= 0 {
			stem = stem[:i]
		}
		stem = strings.TrimRight(stem, " ")
		if windowsDevices[stem] || isNumbered(stem, "com") || isNumbered(stem, "lpt") {
			return bad("a name is reserved on Windows")
		}
	}
	lower := strings.ToLower(p)
	if lower == "skill.md" || lower == "agents/openai.yaml" {
		return bad("that file is the skill itself")
	}
	return nil
}

func isNumbered(stem, prefix string) bool {
	return len(stem) == len(prefix)+1 && strings.HasPrefix(stem, prefix) && stem[len(prefix)] >= '1' && stem[len(prefix)] <= '9'
}

func printable(s string) string {
	if len(s) > 80 {
		s = s[:80]
	}
	return strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return '?'
		}
		return r
	}, s)
}
