package recipe

import (
	"bytes"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// MigrateLegacyPKGMETA safely parses a legacy Python-syntax PKGMETA file
// without executing arbitrary Python code, and converts it into a v2 Recipe.
func MigrateLegacyPKGMETA(path string) (*Recipe, []string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return ParseLegacyPKGMETA(string(data))
}

func ParseLegacyPKGMETA(content string) (*Recipe, []string, error) {
	cleaned := stripPythonComments(content)
	vars := parseTopLevelAssignments(cleaned)

	r := &Recipe{
		Package: PackageSpec{
			Name:        parseStringVal(vars["NAME"]),
			Version:     parseStringVal(vars["VERSION"]),
			Release:     1,
			Arch:        parseStringVal(vars["ARCH"]),
			Description: parseStringVal(vars["DESCRIPTION"]),
			Homepage:    parseStringVal(vars["HOMEPAGE"]),
			Builder:     parseStringVal(vars["BUILDER"]),
			MultiArch:   "none",
			Impact:      "none",
		},
		Build: BuildSpec{
			System: "custom",
			LibDir: "/usr/lib",
		},
	}

	var warnings []string

	if lic := parseStringVal(vars["LICENSE"]); lic != "" && !strings.EqualFold(lic, "none") {
		for _, part := range strings.Split(lic, ",") {
			if p := strings.TrimSpace(part); p != "" {
				r.Package.Licenses = append(r.Package.Licenses, p)
			}
		}
	}

	if deps := parseDictVal(vars["DEPEND"]); len(deps) > 0 {
		for _, k := range sortedKeys(deps) {
			if v := strings.TrimSpace(deps[k]); v != "" {
				r.Depends.Run = append(r.Depends.Run, k+v)
			} else {
				r.Depends.Run = append(r.Depends.Run, k)
			}
		}
	}

	if brks := parseDictVal(vars["BREAK"]); len(brks) > 0 {
		for _, k := range sortedKeys(brks) {
			if v := strings.TrimSpace(brks[k]); v != "" {
				r.Depends.Conflicts = append(r.Depends.Conflicts, k+v)
			} else {
				r.Depends.Conflicts = append(r.Depends.Conflicts, k)
			}
		}
	}

	for _, src := range parseListVal(vars["SOURCE"]) {
		spec := SourceSpec{URL: src}
		if strings.HasPrefix(src, "http://") || strings.HasPrefix(src, "https://") {
			spec.SkipVerify = true
			warnings = append(warnings, fmt.Sprintf("source %s lacks sha256; marked skip_verify=true (please fill sha256)", src))
		}
		r.Sources = append(r.Sources, spec)
	}

	if prep := parseListVal(vars["PREPARE"]); len(prep) > 0 {
		r.Build.Prepare = strings.Join(prep, "\n")
	}
	if bld := parseListVal(vars["BUILD"]); len(bld) > 0 {
		r.Build.Compile = strings.Join(bld, "\n")
		warnings = append(warnings, "legacy BUILD commands placed in [build].compile; consider splitting configure/compile/install and using $PKGDIR")
	}

	r.applyDefaults()
	return r, warnings, nil
}

func RenderTOML(r *Recipe) (string, error) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(r); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func stripPythonComments(src string) string {
	var out strings.Builder
	inSingle, inDouble, escaped := false, false, false
	lines := strings.Split(src, "\n")
	for idx, line := range lines {
		inSingle, inDouble, escaped = false, false, false
		for i := 0; i < len(line); i++ {
			ch := line[i]
			if escaped {
				out.WriteByte(ch)
				escaped = false
				continue
			}
			if ch == '\\' && (inSingle || inDouble) {
				out.WriteByte(ch)
				escaped = true
				continue
			}
			if ch == '\'' && !inDouble {
				inSingle = !inSingle
			} else if ch == '"' && !inSingle {
				inDouble = !inDouble
			} else if ch == '#' && !inSingle && !inDouble {
				break
			}
			out.WriteByte(ch)
		}
		if idx < len(lines)-1 {
			out.WriteByte('\n')
		}
	}
	return out.String()
}

var assignRe = regexp.MustCompile(`^([A-Z_][A-Z0-9_]*)\s*=\s*(.*)$`)

func parseTopLevelAssignments(src string) map[string]string {
	res := make(map[string]string)
	lines := strings.Split(src, "\n")
	var curKey string
	var curVal strings.Builder
	depth := 0

	flush := func() {
		if curKey != "" {
			res[curKey] = strings.TrimSpace(curVal.String())
			curKey = ""
			curVal.Reset()
			depth = 0
		}
	}

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if curKey == "" {
			m := assignRe.FindStringSubmatch(line)
			if m == nil {
				continue
			}
			curKey = m[1]
			val := strings.TrimSpace(m[2])
			curVal.WriteString(val)
			depth += bracketDelta(val)
			if depth <= 0 {
				flush()
			}
		} else {
			curVal.WriteByte('\n')
			curVal.WriteString(line)
			depth += bracketDelta(line)
			if depth <= 0 {
				flush()
			}
		}
	}
	flush()
	return res
}

func bracketDelta(s string) int {
	delta := 0
	inSingle, inDouble, escaped := false, false, false
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && (inSingle || inDouble) {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if !inSingle && !inDouble {
			switch ch {
			case '[', '{', '(':
				delta++
			case ']', '}', ')':
				delta--
			}
		}
	}
	return delta
}

func parseStringVal(v string) string {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
		return v[1 : len(v)-1]
	}
	return v
}

func parseListVal(v string) []string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "[") || !strings.HasSuffix(v, "]") {
		return nil
	}
	inner := strings.TrimSpace(v[1 : len(v)-1])
	if inner == "" {
		return nil
	}
	var items []string
	for _, part := range splitTopLevel(inner, ',') {
		if s := parseStringVal(part); s != "" {
			items = append(items, s)
		}
	}
	return items
}

func parseDictVal(v string) map[string]string {
	v = strings.TrimSpace(v)
	if !strings.HasPrefix(v, "{") || !strings.HasSuffix(v, "}") {
		return nil
	}
	inner := strings.TrimSpace(v[1 : len(v)-1])
	if inner == "" {
		return nil
	}
	out := make(map[string]string)
	for _, part := range splitTopLevel(inner, ',') {
		kv := splitTopLevel(part, ':')
		if len(kv) != 2 {
			continue
		}
		k := parseStringVal(kv[0])
		val := parseStringVal(kv[1])
		if k != "" {
			out[k] = val
		}
	}
	return out
}

func splitTopLevel(s string, sep byte) []string {
	var parts []string
	start := 0
	inSingle, inDouble, escaped := false, false, false
	depth := 0
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && (inSingle || inDouble) {
			escaped = true
			continue
		}
		if ch == '\'' && !inDouble {
			inSingle = !inSingle
		} else if ch == '"' && !inSingle {
			inDouble = !inDouble
		} else if !inSingle && !inDouble {
			switch ch {
			case '[', '{', '(':
				depth++
			case ']', '}', ')':
				depth--
			default:
				if ch == sep && depth == 0 {
					parts = append(parts, strings.TrimSpace(s[start:i]))
					start = i + 1
				}
			}
		}
	}
	if tail := strings.TrimSpace(s[start:]); tail != "" {
		parts = append(parts, tail)
	}
	return parts
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
