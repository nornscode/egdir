package supervisor

// The recipe of a host workspace: egdir.json at the root of its folder, in
// the managed runtime's schema (runtime/recipes/*.json), so one file makes
// the same stack as a folder here or as a container on the box. The rules
// are the ones box/runtime.py validate_recipe spells out, with its wording,
// and every error names the key; image and dockerfile are checked like the
// rest and read only when the recipe builds a container. The plan is in
// docs/services.md; slice A reads and validates, and writes the skeleton
// on workspace.new. Starting what the recipe describes is slices B and C.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/nornscode/egdir/internal/model"
)

// RecipeFile is the recipe's name at the root of a workspace folder.
const RecipeFile = "egdir.json"

var (
	recipeNameRe = regexp.MustCompile(`^[a-z][a-z0-9-]{0,39}$`)
	dbNameRe     = regexp.MustCompile(`^[a-z][a-z0-9_]{0,62}$`)
	// A ${DB_URL_<db>} or $DB_URL_<db> reference in an env value, the way
	// Python's string.Template reads it.
	dbURLRefRe = regexp.MustCompile(`\$(?:\{DB_URL_([A-Za-z0-9_]+)\}|DB_URL_([A-Za-z0-9_]+))`)
)

// reservedComponents are window names the runtime keeps for itself.
var reservedComponents = map[string]bool{"shell": true, "claude": true, "db": true}

// Recipe is a validated egdir.json. Components keep the file's order.
// Env holds values here and nowhere else: a value may be a secret filled
// from ~/.config/egdir/env, so the model carries keys only (see View).
type Recipe struct {
	Name       string
	Image      string
	Dockerfile string
	Databases  []string
	Components []RecipeComponent
}

// RecipeComponent is one component as the file gives it, defaults filled in.
type RecipeComponent struct {
	Name     string
	Path     string // relative to the workspace folder; the name when unset
	Source   string
	Setup    string
	Run      string
	Seed     string
	Ready    string
	Port     int // 0 when unset
	Requires []string
	Env      map[string]string
}

// Component names its service in the file: the component whose Run it is.
func (r Recipe) Component(name string) (RecipeComponent, bool) {
	for _, c := range r.Components {
		if c.Name == name {
			return c, true
		}
	}
	return RecipeComponent{}, false
}

// View is the recipe as a workspace carries it: every component with its
// env keys and the databases those keys name, never a value.
func (r Recipe) View() []model.Component {
	out := make([]model.Component, 0, len(r.Components))
	for _, c := range r.Components {
		v := model.Component{Name: c.Name, Path: c.Path, Source: c.Source, Setup: c.Setup, Run: c.Run, Port: c.Port, Ready: c.Ready}
		dbs := map[string]bool{}
		for k, val := range c.Env {
			v.Env = append(v.Env, k)
			for _, m := range dbURLRefRe.FindAllStringSubmatch(val, -1) {
				dbs[m[1]+m[2]] = true
			}
		}
		sort.Strings(v.Env)
		for db := range dbs {
			v.Databases = append(v.Databases, db)
		}
		sort.Strings(v.Databases)
		out = append(out, v)
	}
	return out
}

// RecipeError is what a bad recipe gives: one message naming the key, with
// the file's path in front, as runtime.py load_recipe reports it.
type RecipeError struct {
	Path string
	Msg  string
}

func (e *RecipeError) Error() string {
	if e.Path == "" {
		return e.Msg
	}
	return e.Path + ": " + e.Msg
}

func recipeErr(format string, args ...any) error {
	return &RecipeError{Msg: fmt.Sprintf(format, args...)}
}

// ReadRecipe reads and validates folder/egdir.json. A folder with no recipe
// gives (nil, nil): the workspace works as it does without one.
func ReadRecipe(folder string) (*Recipe, error) {
	p := filepath.Join(folder, RecipeFile)
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, &RecipeError{Path: p, Msg: err.Error()}
	}
	r, err := ValidateRecipe(data)
	if err != nil {
		var re *RecipeError
		if errors.As(err, &re) {
			re.Path = p
			return nil, re
		}
		return nil, &RecipeError{Path: p, Msg: err.Error()}
	}
	return r, nil
}

// ValidateRecipe parses a recipe and applies the runtime's rules, stopping
// at the first one that fails. Numbers are kept as written, so 4000 is an
// integer and "4000" or 4000.5 is not, as in Python.
func ValidateRecipe(data []byte) (*Recipe, error) {
	top, ok := asObject(json.RawMessage(bytes.TrimSpace(data)))
	if !ok {
		if !json.Valid(data) {
			return nil, recipeErr("not JSON: %s", jsonSyntax(data))
		}
		return nil, recipeErr("recipe version must be 1")
	}
	if v, ok := asNumber(top["version"]); !ok || v != 1 {
		return nil, recipeErr("recipe version must be 1")
	}
	r := &Recipe{}
	for _, key := range []string{"name", "image"} {
		s, ok := asString(top[key])
		if !ok || s == "" {
			return nil, recipeErr("recipe needs a string %s", key)
		}
		if key == "name" {
			r.Name = s
		} else {
			r.Image = s
		}
	}
	if !recipeNameRe.MatchString(r.Name) {
		return nil, recipeErr("recipe name must be lowercase letters, digits, and hyphens")
	}
	if raw, present := top["dockerfile"]; present {
		s, ok := asString(raw)
		if !ok {
			return nil, recipeErr("dockerfile must be a string")
		}
		r.Dockerfile = s
	}
	if raw, present := top["databases"]; present {
		items, ok := asList(raw)
		if !ok {
			return nil, recipeErr("databases must be a list of distinct names: lowercase letters, digits, underscores")
		}
		seen := map[string]bool{}
		for _, item := range items {
			s, ok := asString(item)
			if !ok || !dbNameRe.MatchString(s) || seen[s] {
				return nil, recipeErr("databases must be a list of distinct names: lowercase letters, digits, underscores")
			}
			seen[s] = true
			r.Databases = append(r.Databases, s)
		}
	}
	names, comps, ok := asOrderedObject(top["components"])
	if !ok || len(names) == 0 {
		return nil, recipeErr("recipe needs at least one component")
	}
	paths, ports := map[string]bool{}, map[int]bool{}
	for _, cname := range names {
		if !recipeNameRe.MatchString(cname) || reservedComponents[cname] {
			return nil, recipeErr("invalid component name '%s'", cname)
		}
		fields, ok := asObject(comps[cname])
		if !ok {
			return nil, recipeErr("component %s must be an object", cname)
		}
		c := RecipeComponent{Name: cname, Path: cname, Requires: []string{}, Env: map[string]string{}}
		if raw, present := fields["path"]; present {
			s, ok := asString(raw)
			if !ok {
				return nil, recipeErr("component %s: path must be a string", cname)
			}
			c.Path = s
		}
		c.Path = posixClean(c.Path)
		if strings.HasPrefix(c.Path, "/") || hasDotDot(c.Path) || paths[c.Path] {
			return nil, recipeErr("component %s: path must be relative, inside the workspace, and unique", cname)
		}
		paths[c.Path] = true
		strs := []struct {
			key string
			dst *string
		}{{"setup", &c.Setup}, {"run", &c.Run}, {"seed", &c.Seed}, {"source", &c.Source}, {"ready", &c.Ready}}
		for _, f := range strs {
			raw, present := fields[f.key]
			if !present {
				continue
			}
			s, ok := asString(raw)
			if !ok {
				return nil, recipeErr("component %s: %s must be a string", cname, f.key)
			}
			*f.dst = s
		}
		if c.Seed != "" && hasDotDot(c.Seed) {
			return nil, recipeErr("component %s: seed must be a directory inside the runtime installation", cname)
		}
		if raw, present := fields["port"]; present && !isNull(raw) {
			n, ok := asInt(raw)
			if !ok || n < 1 || n > 65535 || ports[n] {
				return nil, recipeErr("component %s: port must be a unique integer between 1 and 65535", cname)
			}
			ports[n] = true
			c.Port = n
		}
		if raw, present := fields["requires"]; present {
			items, ok := asList(raw)
			if !ok {
				return nil, recipeErr("component %s: requires must be a list of paths", cname)
			}
			for _, item := range items {
				s, ok := asString(item)
				if !ok {
					return nil, recipeErr("component %s: requires must be a list of paths", cname)
				}
				c.Requires = append(c.Requires, s)
			}
		}
		if raw, present := fields["env"]; present {
			env, ok := asObject(raw)
			if !ok {
				return nil, recipeErr("component %s: env must map strings to strings", cname)
			}
			for k, v := range env {
				s, ok := asString(v)
				if !ok {
					return nil, recipeErr("component %s: env must map strings to strings", cname)
				}
				c.Env[k] = s
			}
		}
		// The runtime fills ${DB_URL_<db>} from the recipe's databases and
		// fails the component at start when one is missing; say so now.
		keys := make([]string, 0, len(c.Env))
		for k := range c.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, m := range dbURLRefRe.FindAllStringSubmatch(c.Env[k], -1) {
				if db := m[1] + m[2]; !containsStr(r.Databases, db) {
					return nil, recipeErr("component %s: env %s references unknown ${DB_URL_%s}", cname, k, db)
				}
			}
		}
		r.Components = append(r.Components, c)
	}
	if paths["."] && len(r.Components) > 1 {
		return nil, recipeErr("a component at the workspace root cannot share the workspace with others")
	}
	return r, nil
}

// JSON helpers over raw messages, so a wrong type is a recipe error with
// the runtime's wording and not a decoding error naming an offset.

func asObject(raw json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '{' {
		return nil, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false
	}
	return m, true
}

// asOrderedObject is asObject plus the keys in the file's order, so the
// first bad component reported is the same one Python reports.
func asOrderedObject(raw json.RawMessage) ([]string, map[string]json.RawMessage, bool) {
	m, ok := asObject(raw)
	if !ok {
		return nil, nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // {
		return nil, nil, false
	}
	var names []string
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return nil, nil, false
		}
		key, _ := tok.(string)
		var skip json.RawMessage
		if err := dec.Decode(&skip); err != nil {
			return nil, nil, false
		}
		if !containsStr(names, key) {
			names = append(names, key)
		}
	}
	return names, m, true
}

func asList(raw json.RawMessage) ([]json.RawMessage, bool) {
	if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '[' {
		return nil, false
	}
	var l []json.RawMessage
	if err := json.Unmarshal(raw, &l); err != nil {
		return nil, false
	}
	return l, true
}

func asString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 || bytes.TrimSpace(raw)[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func asNumber(raw json.RawMessage) (float64, bool) {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || t[0] == '"' || t[0] == '{' || t[0] == '[' || t[0] == 't' || t[0] == 'f' || t[0] == 'n' {
		return 0, false
	}
	var f float64
	if err := json.Unmarshal(t, &f); err != nil {
		return 0, false
	}
	return f, true
}

var intLiteral = regexp.MustCompile(`^-?[0-9]+$`)

// asInt accepts a number written as an integer: Python's json gives 4000
// an int and 4000.0 a float, and the runtime takes only the int.
func asInt(raw json.RawMessage) (int, bool) {
	t := bytes.TrimSpace(raw)
	if !intLiteral.Match(t) {
		return 0, false
	}
	var n int
	if err := json.Unmarshal(t, &n); err != nil {
		return 0, false
	}
	return n, true
}

func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// jsonSyntax is the one-line reason data is not JSON.
func jsonSyntax(data []byte) string {
	var v any
	err := json.Unmarshal(data, &v)
	if err == nil {
		return "unexpected content"
	}
	return err.Error()
}

// posixClean normalizes a path the way PurePosixPath does: no repeated or
// trailing slashes, no "." parts, ".." kept where it is, "" as ".".
func posixClean(p string) string {
	if p == "" {
		return "."
	}
	abs := strings.HasPrefix(p, "/")
	var parts []string
	for _, part := range strings.Split(p, "/") {
		if part != "" && part != "." {
			parts = append(parts, part)
		}
	}
	out := strings.Join(parts, "/")
	switch {
	case abs:
		return "/" + out
	case out == "":
		return "."
	}
	return out
}

func hasDotDot(p string) bool {
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return true
		}
	}
	return false
}

func containsStr(xs []string, s string) bool {
	for _, x := range xs {
		if x == s {
			return true
		}
	}
	return false
}

// The skeleton: what workspace.new leaves in a new folder.

// skeletonComponent is one repository as the skeleton names it: where it
// came from, its directory when that differs from the component's name,
// and no run. Adding run and port is what makes it a service.
type skeletonComponent struct {
	Source string `json:"source,omitempty"`
	Path   string `json:"path,omitempty"`
}

type skeletonRecipe struct {
	Version    int                          `json:"version"`
	Name       string                       `json:"name"`
	Image      string                       `json:"image"` // read only when the recipe builds a container; named as the shipped recipes name theirs
	Databases  []string                     `json:"databases"`
	Components map[string]skeletonComponent `json:"components"`
}

// SkeletonRecipe is the egdir.json for a workspace folder as it stands:
// each repository that is a direct child as a component with source set
// and no run. With no repositories there is no valid recipe, and nil.
func SkeletonRecipe(ctx context.Context, name, folder string) ([]byte, error) {
	repos, err := repositoriesIn(folder)
	if err != nil {
		return nil, err
	}
	if len(repos) == 0 {
		return nil, nil
	}
	rname := recipeIdent(name, "workspace")
	sk := skeletonRecipe{Version: 1, Name: rname, Image: "egdir-workspace:" + rname, Databases: []string{}, Components: map[string]skeletonComponent{}}
	for _, dir := range repos {
		cname := recipeIdent(dir, "repo")
		for i := 2; ; i++ {
			if _, taken := sk.Components[cname]; !taken {
				break
			}
			cname = fmt.Sprintf("%s-%d", recipeIdent(dir, "repo"), i)
		}
		c := skeletonComponent{Source: repositorySource(ctx, filepath.Join(folder, dir))}
		if cname != dir {
			c.Path = dir
		}
		sk.Components[cname] = c
	}
	data, err := json.MarshalIndent(sk, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

// repositorySource is where a checkout in a workspace folder came from: the
// path a linked checkout points at, else its origin URL, else nothing.
func repositorySource(ctx context.Context, dir string) string {
	if target, err := os.Readlink(dir); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(dir), target)
		}
		return target
	}
	out, err := runner.Run(ctx, []string{"git", "-C", dir, "remote", "get-url", "origin"})
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// recipeIdent makes a name the recipe's rules accept from a folder's name:
// lowercase letters, digits, and hyphens, starting with a letter, at most
// 40 long, and not a window the runtime reserves. fallback leads when the
// name has no letter to start with.
func recipeIdent(name, fallback string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	s := strings.Trim(b.String(), "-")
	for strings.Contains(s, "--") {
		s = strings.ReplaceAll(s, "--", "-")
	}
	if s == "" || s[0] < 'a' || s[0] > 'z' {
		s = strings.Trim(fallback+"-"+s, "-")
	}
	if reservedComponents[s] {
		s += "-repo"
	}
	if len(s) > 40 {
		s = strings.TrimRight(s[:40], "-")
	}
	return s
}

// writeSkeleton puts the skeleton in a folder that has no egdir.json. An
// existing file is the person's and is left exactly as it is.
func writeSkeleton(ctx context.Context, name, folder string) error {
	p := filepath.Join(folder, RecipeFile)
	if _, err := os.Lstat(p); err == nil {
		return nil
	}
	data, err := SkeletonRecipe(ctx, name, folder)
	if err != nil || data == nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// readRecipeInto reads a host workspace's recipe into its record: the
// components and databases when the file is valid, the one error when it
// is not, nothing when there is no file. Called on every pass, so a hand
// edit shows up. A change in the error is logged once.
func (s *Service) readRecipeInto(w *model.Workspace) {
	if w.Kind != "host" || w.Location == "" {
		return
	}
	r, err := ReadRecipe(w.Location)
	w.Components, w.Databases, w.RecipeError = nil, nil, ""
	switch {
	case err != nil:
		w.RecipeError = err.Error()
	case r != nil:
		w.Components = r.View()
		w.Databases = append([]string(nil), r.Databases...)
	}
	s.mu.Lock()
	old := s.workspaces[w.ID]
	s.mu.Unlock()
	if w.RecipeError != "" && (old == nil || old.RecipeError != w.RecipeError) {
		s.log.Printf("workspace %s: %s", w.Name, w.RecipeError)
	}
}
