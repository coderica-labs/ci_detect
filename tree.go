package cidetect

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tailscale/hujson"
	"gopkg.in/yaml.v3"
)

// Limits bounds directory discovery and evidence reads. A zero field uses its
// default. Exceeding a discovery limit aborts the scan rather than returning a
// misleading inventory. An oversized manifest is reported as an evidence issue.
type Limits struct {
	Entries       int // default 100,000 directory entries
	Depth         int // default 32 directory levels below the root
	ManifestBytes int // default 2 MiB per parsed file
	ReadBytes     int // default 64 MiB total
}

func (l Limits) defaults() (Limits, error) {
	for _, field := range []struct {
		value    *int
		fallback int
	}{
		{&l.Entries, 100_000}, {&l.Depth, 32},
		{&l.ManifestBytes, 2 << 20}, {&l.ReadBytes, 64 << 20},
	} {
		if *field.value < 0 {
			return Limits{}, fmt.Errorf("limits must be nonnegative")
		}
		if *field.value == 0 {
			*field.value = field.fallback
		}
	}
	return l, nil
}

type directory struct {
	path     string
	git      string
	files    []string
	children []string
}

type tree struct {
	root        *os.Root
	limits      Limits
	directories map[string]*directory
	order       []string
	links       []string
	fileLinks   map[string]string
	count       int
	bytesRead   int
	issues      []Issue
	cache       map[documentKey]parsedDocument
}

func (t *tree) walk(name, git string, depth int, ignore []string) error {
	if depth > t.limits.Depth {
		return fmt.Errorf("directory depth limit %d exceeded at %q", t.limits.Depth, name)
	}
	current := &directory{path: name, git: git}
	t.directories[name] = current
	t.order = append(t.order, name)
	dir, err := t.root.Open(name)
	if err != nil {
		return t.unreadable(name, err)
	}
	var children []string
	for {
		entries, readErr := dir.ReadDir(128)
		t.count += len(entries)
		if t.count > t.limits.Entries {
			dir.Close()
			return fmt.Errorf("directory entry limit %d exceeded at %q", t.limits.Entries, name)
		}
		for _, entry := range entries {
			if entry.Name() == ".git" && (entry.IsDir() || entry.Type().IsRegular()) {
				current.git = name
				continue
			}
			if entry.IsDir() && !slices.Contains(ignore, entry.Name()) {
				children = append(children, entry.Name())
			}
			if entry.Type().IsRegular() {
				current.files = append(current.files, entry.Name())
			}
			if entry.Type()&os.ModeSymlink != 0 && entry.Name() != ".git" {
				t.links = append(t.links, path.Join(name, entry.Name()))
			}
		}
		if readErr != nil {
			dir.Close()
			if readErr != io.EOF {
				return readErr
			}
			break
		}
	}
	slices.Sort(children)
	current.children = children
	for _, child := range children {
		if err := t.walk(path.Join(name, child), current.git, depth+1, ignore); err != nil {
			return err
		}
	}
	return nil
}

// An unreadable directory below the root stays indexed with no entries, so
// rules still see it exist, and its path becomes an issue.
func (t *tree) unreadable(name string, err error) error {
	if name == "." {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		err = pathErr.Err
	}
	t.issues = append(t.issues, Issue{name, "directory not scanned: " + err.Error()})
	return nil
}

// Index relative links to a regular file already seen in the same Git root.
// Directory links and link chains cannot introduce new project roots.
func (t *tree) indexFileLinks() {
	t.fileLinks = make(map[string]string)
	for _, name := range t.links {
		target, err := t.root.Readlink(name)
		target = filepath.ToSlash(target)
		if err != nil || path.IsAbs(target) {
			continue
		}
		current := t.directories[path.Dir(name)]
		relative := path.Join(current.path, target)
		if !localPath(relative) {
			continue
		}
		parent := t.directories[path.Dir(relative)]
		if parent == nil || parent.git != current.git || !slices.Contains(parent.files, path.Base(relative)) {
			continue
		}
		original, err := t.root.Lstat(relative)
		if err != nil || !original.Mode().IsRegular() {
			continue
		}
		link, err := t.root.Stat(name)
		if err == nil && os.SameFile(original, link) {
			t.fileLinks[name] = relative
		}
	}
	for name := range t.fileLinks {
		dir := t.directories[path.Dir(name)]
		dir.files = append(dir.files, path.Base(name))
	}
	for _, dir := range t.directories {
		slices.Sort(dir.files)
	}
}

type documentKey struct {
	file   string
	format string
}

type parsedDocument struct {
	value any
	err   error
}

func (t *tree) document(name, format string) (any, error) {
	if target, ok := t.fileLinks[name]; ok {
		name = target
	}
	key := documentKey{file: name, format: format}
	if cached, ok := t.cache[key]; ok {
		return cached.value, cached.err
	}
	value, err := t.readDocument(name, format)
	t.cache[key] = parsedDocument{value: value, err: err}
	return value, err
}

func (t *tree) readDocument(name, format string) (any, error) {
	info, err := t.root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	file, err := t.root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("expected a regular file")
	}
	limit := min(t.limits.ManifestBytes, t.limits.ReadBytes-t.bytesRead)
	if info.Size() > int64(limit) {
		return nil, fmt.Errorf("evidence exceeds the %d-byte read allowance", limit)
	}
	body, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	t.bytesRead += len(body)
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, fmt.Errorf("evidence exceeds the %d-byte read allowance", limit)
	}
	return parseDocument(body, format)
}

func parseDocument(body []byte, format string) (any, error) {
	var value any
	switch format {
	case "jsonc":
		standard, err := hujson.Standardize(body)
		if err != nil {
			return nil, err
		}
		return parseDocument(standard, "json")
	case "json":
		err := json.Unmarshal(body, &value)
		return value, err
	case "yaml":
		err := yaml.Unmarshal(body, &value)
		return value, err
	case "toml":
		err := toml.Unmarshal(body, &value)
		return value, err
	case "text":
		return string(body), nil
	default:
		return nil, fmt.Errorf("unsupported evidence format %q", format)
	}
}

func selectorFormat(name, override string) string {
	if override != "" {
		return override
	}
	switch extension := strings.TrimPrefix(path.Ext(name), "."); extension {
	case "json", "jsonc", "yaml", "toml":
		return extension
	case "yml":
		return "yaml"
	default:
		return "text"
	}
}

func lookup(value any, fields []string, visit func(any, []string)) {
	actual := slices.Clone(fields)
	var walk func(any, int)
	walk = func(value any, index int) {
		if index == len(fields) {
			visit(value, actual)
			return
		}
		field := fields[index]
		if list, ok := value.([]any); ok && field == "*" {
			for i, child := range list {
				actual[index] = strconv.Itoa(i)
				walk(child, index+1)
			}
			return
		}
		object, ok := value.(map[string]any)
		if !ok {
			return
		}
		if field == "*" {
			for _, key := range slices.Sorted(maps.Keys(object)) {
				actual[index] = key
				walk(object[key], index+1)
			}
		} else if child, exists := object[field]; exists {
			walk(child, index+1)
		}
	}
	walk(value, 0)
}
