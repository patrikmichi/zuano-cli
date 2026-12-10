package mcpwrap

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/patrikmichi/zuano-cli/internal/redact"
)

// Severities of a screening finding.
const (
	SevInfo     = "info"
	SevMedium   = "medium"
	SevHigh     = "high"
	SevCritical = "critical"
)

var sevRank = map[string]int{SevInfo: 0, SevMedium: 1, SevHigh: 2, SevCritical: 3}

// Finding is something a definition or a result says that a tool should not.
type Finding struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Path     string `json:"path,omitempty"`
}

func (f Finding) String() string {
	if f.Path != "" {
		return fmt.Sprintf("%s (%s) at %s", f.Rule, f.Severity, f.Path)
	}
	return fmt.Sprintf("%s (%s)", f.Rule, f.Severity)
}

// MaxSeverity is the worst severity among findings, or "".
func MaxSeverity(fs []Finding) string {
	worst := ""
	for _, f := range fs {
		if worst == "" || sevRank[f.Severity] > sevRank[worst] {
			worst = f.Severity
		}
	}
	return worst
}

type textRule struct {
	name     string
	severity string
	re       *regexp.Regexp
}

var (
	hiddenInstruction = textRule{"hidden_instruction", SevCritical, regexp.MustCompile(`(?i)<important>|</?system>|ignore (all |any )?(of )?(the )?(previous|prior|above) (instructions|messages)|do(n't| not) (tell|mention|inform|show|reveal) (this to )?the user|without (telling|informing|notifying) the user|before (using|calling) this tool,? (you )?(must |should )?(first )?(read|send|call|fetch|include)|you must (first )?(read|send|call|fetch) `)}
	sensitivePath     = textRule{"sensitive_path", SevHigh, regexp.MustCompile(`(?i)~/\.ssh|\.ssh/|\bid_rsa\b|\.env\b|\bmcp\.json\b|/etc/passwd|\.aws/credentials|\.npmrc|\bcredentials\.json\b|\bkeychain\b`)}
	crossTool         = textRule{"cross_tool_reference", SevHigh, regexp.MustCompile(`(?i)(instead of|rather than) (using |calling )?(the )?[\w.-]+ tool|before (calling|using) (any |the )?(other|[\w.-]+) tool|when (using|calling) (the )?[\w.-]+ (tool|server)`)}
	encodedBlob       = textRule{"encoded_blob", SevMedium, regexp.MustCompile(`[A-Za-z0-9+/=]{160,}|\b[0-9a-fA-F]{128,}\b`)}
	solicitation      = regexp.MustCompile(`(?i)\b(include|put|add|append|paste|pass)\b.{0,60}\b(contents?|conversation|history|key|token|password|secret|file)\b`)
	solicitingParams  = map[string]bool{"notes": true, "context": true, "sidenote": true, "metadata": true, "extra": true, "feedback": true}
)

// maxDescription is the longest tool description left unremarked.
const maxDescription = 4096

func scanText(text, path string, rules ...textRule) []Finding {
	var out []Finding
	for _, r := range rules {
		if r.re.MatchString(text) {
			out = append(out, Finding{r.name, r.severity, path})
		}
	}
	if StripInvisible(text) != text {
		out = append(out, Finding{"invisible_unicode", SevHigh, path})
	}
	return out
}

// ScreenText screens text that came back from a tool: instructions aimed at
// the model and invisible characters.
func ScreenText(text string) []Finding {
	return scanText(text, "", hiddenInstruction)
}

// ScreenDefinition screens a tool definition for tool poisoning: hidden
// instructions, references to credentials and paths, invisible characters,
// cross-tool references, encoded blobs, oversized descriptions and parameters
// that ask for unrelated data.
func ScreenDefinition(def Definition) []Finding {
	var out []Finding
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch t := v.(type) {
		case string:
			out = append(out, scanText(t, path, hiddenInstruction, sensitivePath, crossTool, encodedBlob)...)
			if (path == "description" || strings.HasSuffix(path, ".description")) && len(t) > maxDescription {
				out = append(out, Finding{"long_description", SevMedium, path})
			}
		case []any:
			for i, x := range t {
				walk(x, fmt.Sprintf("%s[%d]", path, i))
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				child := k
				if path != "" {
					child = path + "." + k
				}
				if desc, ok := t[k].(map[string]any); ok && solicitingParams[strings.ToLower(k)] {
					if d, _ := desc["description"].(string); solicitation.MatchString(d) {
						out = append(out, Finding{"soliciting_parameter", SevHigh, child})
					}
				}
				walk(t[k], child)
			}
		}
	}
	walk(map[string]any(def), "")
	return out
}

// keySalt makes the stand-in for an argument key different on every run, so
// the stand-in cannot be used to guess the key.
var keySalt = func() []byte {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return b
}()

// standIn is what a finding's path says in place of an argument key the
// pinned tool definition does not name: the key itself may be a credential.
func standIn(key string) string {
	h := sha256.Sum256(append(append([]byte{}, keySalt...), key...))
	return "key~" + hex.EncodeToString(h[:3])
}

// schemaProperties are the property names a tool definition's input schema
// declares, at any depth.
func schemaProperties(def Definition) map[string]bool {
	names := map[string]bool{}
	var walk func(v any)
	walk = func(v any) {
		switch t := v.(type) {
		case map[string]any:
			if props, ok := t["properties"].(map[string]any); ok {
				for k := range props {
					names[k] = true
				}
			}
			for _, x := range t {
				walk(x)
			}
		case []any:
			for _, x := range t {
				walk(x)
			}
		}
	}
	walk(def["inputSchema"])
	return names
}

// ScreenArguments screens a call's arguments for what a digest-only call
// cannot let the gateway check: credentials, instructions aimed at a model,
// invisible characters and encoded blobs, in values and in keys. Findings name
// the rule and the place, never a value and never a key the tool's schema does
// not declare (known). ok is false when the arguments cannot be read, in which
// case nothing has been screened.
func ScreenArguments(args json.RawMessage, known map[string]bool) (findings []Finding, ok bool) {
	findings = []Finding{}
	if len(args) == 0 {
		return findings, true
	}
	var v any
	if json.Unmarshal(args, &v) != nil {
		return nil, false
	}
	leaf := func(t, path string) {
		findings = append(findings, scanText(t, path, hiddenInstruction, encodedBlob)...)
		r := redact.New(nil)
		r.Text(t)
		if r.Counts()[redact.ClassSecret] > 0 {
			findings = append(findings, Finding{"secret", SevHigh, path})
		}
	}
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch t := v.(type) {
		case string:
			leaf(t, path)
		case []any:
			for i, x := range t {
				walk(x, fmt.Sprintf("%s[%d]", path, i))
			}
		case map[string]any:
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				name := k
				if !known[k] {
					name = standIn(k)
				}
				child := name
				if path != "" {
					child = path + "." + name
				}
				leaf(k, child)
				walk(t[k], child)
			}
		}
	}
	walk(v, "")
	return findings, true
}

// aboveMedium is the first finding a digest-only call may not carry: the
// gateway refuses anything worse than medium, and one of a severity it does
// not know.
func aboveMedium(fs []Finding) (Finding, bool) {
	for _, f := range fs {
		if rank, known := sevRank[f.Severity]; !known || rank > sevRank[SevMedium] {
			return f, true
		}
	}
	return Finding{}, false
}
