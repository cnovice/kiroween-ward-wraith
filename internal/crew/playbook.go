package crew

import (
	"bufio"
	"fmt"
	"os"
	"strings"
)

// Playbook is a parsed team playbook file: the front-matter header plus the
// markdown body. Playbooks live at playbooks/<team>/v<N>.md and are immutable
// once written (steering); the coach writes new versions during the morning
// loop (task 11) rather than editing existing ones. This type is the minimal
// reader the crew and its tests need to confirm a playbook exists, carries the
// expected front-matter keys, and has a non-empty body.
type Playbook struct {
	// Team is the front-matter "team" value (red or blue).
	Team string
	// Version is the front-matter "version" value.
	Version int
	// Parent names the version this playbook was derived from. Empty (or
	// "none") for a v1 playbook, which has no ancestor.
	Parent string
	// CreatedNight is the night number on which this playbook was created. v1
	// playbooks use 0 or 1 (the starting strategy, authored before any night).
	CreatedNight int
	// Body is the markdown strategy text after the front-matter block, trimmed
	// of surrounding whitespace. Never empty for a valid playbook.
	Body string
}

// frontMatterFence is the YAML-style delimiter that opens and closes the
// front-matter block, matching the steering document convention.
const frontMatterFence = "---"

// ParsePlaybook reads a playbook file from disk and splits its leading
// front-matter block (delimited by `---` fences, steering style) from the
// markdown body. It validates only what the crew needs: the four expected keys
// (team, version, parent, created_night) must be present and the body must be
// non-empty. A malformed or missing file yields a wrapped error; it never
// panics.
//
// The parser is intentionally tiny — a line scanner over simple `key: value`
// pairs — rather than a full YAML dependency, because playbook front matter is a
// fixed, flat shape. Unknown keys in the front matter are ignored so the format
// can grow (the coach may add provenance fields later) without breaking this
// reader.
func ParsePlaybook(path string) (Playbook, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Playbook{}, fmt.Errorf("crew: read playbook %q: %w", path, err)
	}
	return parsePlaybook(string(data), path)
}

// parsePlaybook is the pure string form of ParsePlaybook, split out so it can be
// unit-tested without touching the filesystem.
func parsePlaybook(content, path string) (Playbook, error) {
	sc := bufio.NewScanner(strings.NewReader(content))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)

	// The first non-empty line must be the opening fence.
	if !sc.Scan() {
		return Playbook{}, fmt.Errorf("crew: playbook %q is empty", path)
	}
	if strings.TrimSpace(sc.Text()) != frontMatterFence {
		return Playbook{}, fmt.Errorf("crew: playbook %q missing front-matter fence", path)
	}

	kv := make(map[string]string)
	closed := false
	var body strings.Builder
	inBody := false
	for sc.Scan() {
		line := sc.Text()
		if !closed {
			if strings.TrimSpace(line) == frontMatterFence {
				closed = true
				inBody = true
				continue
			}
			k, v, ok := splitKeyValue(line)
			if ok {
				kv[k] = v
			}
			continue
		}
		if inBody {
			body.WriteString(line)
			body.WriteString("\n")
		}
	}
	if err := sc.Err(); err != nil {
		return Playbook{}, fmt.Errorf("crew: scan playbook %q: %w", path, err)
	}
	if !closed {
		return Playbook{}, fmt.Errorf("crew: playbook %q front-matter not closed", path)
	}

	pb := Playbook{
		Team:   kv["team"],
		Parent: kv["parent"],
		Body:   strings.TrimSpace(body.String()),
	}

	// Required keys: all four must be present. Version and created_night must
	// parse as integers. parent may be empty/"none" (a v1 playbook has no
	// ancestor) but the key itself must be present.
	for _, key := range []string{"team", "version", "parent", "created_night"} {
		if _, ok := kv[key]; !ok {
			return Playbook{}, fmt.Errorf("crew: playbook %q missing front-matter key %q", path, key)
		}
	}
	if pb.Team == "" {
		return Playbook{}, fmt.Errorf("crew: playbook %q has empty team", path)
	}
	v, err := parseInt(kv["version"])
	if err != nil {
		return Playbook{}, fmt.Errorf("crew: playbook %q bad version %q: %w", path, kv["version"], err)
	}
	pb.Version = v
	cn, err := parseInt(kv["created_night"])
	if err != nil {
		return Playbook{}, fmt.Errorf("crew: playbook %q bad created_night %q: %w", path, kv["created_night"], err)
	}
	pb.CreatedNight = cn
	if pb.Body == "" {
		return Playbook{}, fmt.Errorf("crew: playbook %q has empty body", path)
	}
	return pb, nil
}

// splitKeyValue parses one `key: value` front-matter line. It returns ok=false
// for blank lines and lines without a colon, which the caller skips. Values are
// trimmed and unquoted so both `team: red` and `team: "red"` read the same.
func splitKeyValue(line string) (key, value string, ok bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return "", "", false
	}
	idx := strings.Index(trimmed, ":")
	if idx < 0 {
		return "", "", false
	}
	key = strings.TrimSpace(trimmed[:idx])
	value = strings.TrimSpace(trimmed[idx+1:])
	value = strings.Trim(value, `"'`)
	if key == "" {
		return "", "", false
	}
	return key, value, true
}

// parseInt converts a trimmed front-matter value to an int without pulling in
// strconv's error noise into every call site.
func parseInt(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty integer")
	}
	n := 0
	neg := false
	for i, r := range s {
		if i == 0 && r == '-' {
			neg = true
			continue
		}
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("non-digit %q", string(r))
		}
		n = n*10 + int(r-'0')
	}
	if neg {
		n = -n
	}
	return n, nil
}
