package localtool

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
)

// RefreshBuiltinHTTP upgrades a saved stock HTTP adapter to its discovered
// replacement. Never match on tool name alone or replace operator-owned Env.
func RefreshBuiltinHTTP(saved *Manifest, preset Manifest) bool {
	if saved.Disabled || (saved.Name != "http-request" && saved.Name != "page-fetch") || saved.Name != preset.Name ||
		saved.Command != preset.Command || saved.Mode != ModeStdio || preset.Mode != ModeStdio ||
		saved.Dir != "" || saved.LocalPath != "" || saved.TimeoutSeconds != 0 || saved.CancelGraceSeconds != 0 ||
		len(saved.Args) != 3 || saved.Args[0] != "-c" || saved.Args[2] != saved.Name ||
		len(preset.Args) != 3 || preset.Args[0] != "-c" || preset.Args[1] != helperSource || preset.Args[2] != preset.Name {
		return false
	}
	var schema bytes.Buffer
	if json.Compact(&schema, saved.InputSchema) != nil {
		return false
	}
	if saved.Args[1] == helperSource && saved.Description == preset.Description && saved.GitHubURL == preset.GitHubURL && bytes.Equal(schema.Bytes(), preset.InputSchema) {
		return false
	}
	// Fingerprint only repo-owned fields; tolerate checkout newlines and JSON
	// indentation. Each pair is http-request/page-fetch from the indicated commit.
	body := strings.ReplaceAll(saved.Args[1], "\r\n", "\n")
	digest := sha256.Sum256([]byte(strings.Join([]string{saved.Name, body, saved.Description, schema.String(), saved.GitHubURL}, "\x00")))
	switch hex.EncodeToString(digest[:]) {
	case "0d85f7f309c6387282d87be923ceea827f36b3ef9ac1f7fb489aa0187d5b105a", "1be31dab99055569f0630ba61ace0c95c3241914950b505f988cac329bc4a9e4": // ea33852
	case "60f064e969da845d994042f1dd5e1cfbd2d339b040242bbd8f2b240f33818f6b", "d9e2be57ed167c6ec032b5f4fcf8bcf50627c3d6786f1e8c46d018eee024091d": // 5d372d1
	case "05f530ea000aed11125a689efdc8fd6e2b506bd549f1cb3a8a63dfce2aab4020", "9294348d0d822643f73bacefbfd69ae96a9429c071175bac21b338e5ffc969fa": // c920064
	case "937b0b09f04f037b6748ec080c6dfd7e19f3202a86fad2416ef6d73b5048fcf1", "416d4b55d2f4ad4febcc77a9ad1678640d3383171851a2ec2fc48a607b903080": // 63d0231
	default:
		return false
	}
	saved.Args = append([]string(nil), preset.Args...)
	saved.Description, saved.GitHubURL = preset.Description, preset.GitHubURL
	saved.InputSchema = bytes.Clone(preset.InputSchema)
	return true
}
