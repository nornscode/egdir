package supervisor

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nornscode/egdir/internal/proto"
)

// Recipe validation follows box/runtime.py validate_recipe: the same bad
// recipes tests/test_runtime.py rejects are rejected here, each with one
// error naming the key, in the runtime's words.

func recipeJSON(t *testing.T, overrides map[string]any) []byte {
	t.Helper()
	spec := map[string]any{
		"version": 1, "name": "demo", "image": "egdir-workspace:demo",
		"databases":  []any{"web"},
		"components": map[string]any{"web": map[string]any{"run": "x", "port": 4000, "env": map[string]any{"DATABASE_URL": "${DB_URL_web}"}}},
	}
	for k, v := range overrides {
		spec[k] = v
	}
	data, err := json.Marshal(spec)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestValidateRecipeAcceptsTheShippedRecipes(t *testing.T) {
	paths, _ := filepath.Glob(filepath.Join("..", "..", "runtime", "recipes", "*.json"))
	if len(paths) == 0 {
		t.Fatal("no shipped recipes found")
	}
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		r, err := ValidateRecipe(data)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if r.Name != strings.TrimSuffix(filepath.Base(p), ".json") {
			t.Fatalf("%s: name %q", p, r.Name)
		}
	}
}

func TestValidateRecipeFillsDefaultsAndKeepsValuesOutOfTheView(t *testing.T) {
	// A literal, so the file order (web before docs) is not the alphabet's.
	r, err := ValidateRecipe([]byte(`{"version": 1, "name": "demo", "image": "egdir-workspace:demo", "databases": ["web"], "components": {
		"web": {"run": "mix phx.server", "port": 4001, "ready": "/", "env": {"DATABASE_URL": "${DB_URL_web}", "SECRET": "${SECRET}", "ALSO": "$DB_URL_web"}},
		"docs": {"source": "git@x:docs.git", "path": "./docs/"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Components) != 2 || r.Components[0].Name != "web" || r.Components[1].Name != "docs" {
		t.Fatalf("components out of file order: %+v", r.Components)
	}
	web, _ := r.Component("web")
	if web.Path != "web" || web.Env["SECRET"] != "${SECRET}" || len(web.Requires) != 0 {
		t.Fatalf("web: %+v", web)
	}
	docs, _ := r.Component("docs")
	if docs.Path != "docs" || docs.Source != "git@x:docs.git" || docs.Run != "" {
		t.Fatalf("docs: %+v", docs)
	}
	view := r.View()
	if !view[0].IsService() || view[1].IsService() {
		t.Fatalf("web runs and docs does not: %+v", view)
	}
	if strings.Join(view[0].Env, ",") != "ALSO,DATABASE_URL,SECRET" || strings.Join(view[0].Databases, ",") != "web" {
		t.Fatalf("web view: %+v", view[0])
	}
	data, _ := json.Marshal(view)
	if strings.Contains(string(data), "${") {
		t.Fatalf("a value leaked into the view: %s", data)
	}
	// One schema on both kinds: image is required here as on the box, and read only there.
	if _, err := ValidateRecipe([]byte(`{"version":1,"name":"demo","components":{"web":{}}}`)); err == nil || err.Error() != "recipe needs a string image" {
		t.Fatalf("image: %v", err)
	}
}

func TestValidateRecipeRejectsWhatTheRuntimeRejects(t *testing.T) {
	comps := func(c map[string]any) map[string]any { return map[string]any{"components": c} }
	cases := []struct {
		name string
		spec map[string]any
		want string
	}{
		{"version", map[string]any{"version": 2}, "recipe version must be 1"},
		{"version as string", map[string]any{"version": "1"}, "recipe version must be 1"},
		{"name", map[string]any{"name": ""}, "recipe needs a string name"},
		{"name shape", map[string]any{"name": "Demo"}, "recipe name must be lowercase letters, digits, and hyphens"},
		{"dockerfile", map[string]any{"dockerfile": 1}, "dockerfile must be a string"},
		{"databases dup", map[string]any{"databases": []any{"web", "web"}}, "databases must be a list of distinct names: lowercase letters, digits, underscores"},
		{"databases shape", map[string]any{"databases": []any{"Web-Prod"}}, "databases must be a list of distinct names: lowercase letters, digits, underscores"},
		{"no components", comps(map[string]any{}), "recipe needs at least one component"},
		{"components not object", map[string]any{"components": []any{}}, "recipe needs at least one component"},
		{"reserved name", comps(map[string]any{"shell": map[string]any{"run": "x"}}), "invalid component name 'shell'"},
		{"bad name", comps(map[string]any{"Web": map[string]any{}}), "invalid component name 'Web'"},
		{"not object", comps(map[string]any{"a": "x"}), "component a must be an object"},
		{"path up", comps(map[string]any{"a": map[string]any{"path": "../x"}}), "component a: path must be relative, inside the workspace, and unique"},
		{"path abs", comps(map[string]any{"a": map[string]any{"path": "/abs"}}), "component a: path must be relative, inside the workspace, and unique"},
		{"path dup", comps(map[string]any{"a": map[string]any{"path": "same"}, "b": map[string]any{"path": "same/"}}), "component b: path must be relative, inside the workspace, and unique"},
		{"root shared", comps(map[string]any{"a": map[string]any{"path": "."}, "b": map[string]any{}}), "a component at the workspace root cannot share the workspace with others"},
		{"run type", comps(map[string]any{"a": map[string]any{"run": 1}}), "component a: run must be a string"},
		{"seed up", comps(map[string]any{"a": map[string]any{"seed": "../../etc"}}), "component a: seed must be a directory inside the runtime installation"},
		{"port dup", comps(map[string]any{"a": map[string]any{"port": 4000}, "b": map[string]any{"port": 4000}}), "component b: port must be a unique integer between 1 and 65535"},
		{"port string", comps(map[string]any{"a": map[string]any{"port": "4000"}}), "component a: port must be a unique integer between 1 and 65535"},
		{"port bool", comps(map[string]any{"a": map[string]any{"port": true}}), "component a: port must be a unique integer between 1 and 65535"},
		{"port float", comps(map[string]any{"a": map[string]any{"port": 4000.5}}), "component a: port must be a unique integer between 1 and 65535"},
		{"port range", comps(map[string]any{"a": map[string]any{"port": 70000}}), "component a: port must be a unique integer between 1 and 65535"},
		{"requires", comps(map[string]any{"a": map[string]any{"requires": "mix.exs"}}), "component a: requires must be a list of paths"},
		{"env values", comps(map[string]any{"a": map[string]any{"env": map[string]any{"X": 1}}}), "component a: env must map strings to strings"},
		{"env shape", comps(map[string]any{"a": map[string]any{"env": []any{}}}), "component a: env must map strings to strings"},
		{"unknown database", comps(map[string]any{"a": map[string]any{"env": map[string]any{"URL": "${DB_URL_nope}"}}}), "component a: env URL references unknown ${DB_URL_nope}"},
	}
	for _, c := range cases {
		_, err := ValidateRecipe(recipeJSON(t, c.spec))
		if err == nil {
			t.Errorf("%s: accepted", c.name)
			continue
		}
		if err.Error() != c.want {
			t.Errorf("%s:\n got %q\nwant %q", c.name, err.Error(), c.want)
		}
	}
	// The components are checked in the file's order, so the first bad one is named, as in Python.
	ordered := []byte(`{"version":1,"name":"demo","image":"x","components":{"zed":{"port":"x"},"alpha":{"port":"y"}}}`)
	if _, err := ValidateRecipe(ordered); err == nil || !strings.HasPrefix(err.Error(), "component zed:") {
		t.Fatalf("first bad component in file order: %v", err)
	}
	if _, err := ValidateRecipe([]byte(`not json`)); err == nil || !strings.HasPrefix(err.Error(), "not JSON: ") {
		t.Fatalf("syntax: %v", err)
	}
	if _, err := ValidateRecipe([]byte(`[1]`)); err == nil || err.Error() != "recipe version must be 1" {
		t.Fatalf("a list is not a recipe: %v", err)
	}
}

func TestReadRecipeNamesTheFile(t *testing.T) {
	dir := t.TempDir()
	if r, err := ReadRecipe(dir); r != nil || err != nil {
		t.Fatalf("no file: %v %v", r, err)
	}
	p := filepath.Join(dir, RecipeFile)
	if err := os.WriteFile(p, []byte(`{"version": 2}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := ReadRecipe(dir)
	if err == nil || err.Error() != p+": recipe version must be 1" {
		t.Fatalf("error: %v", err)
	}
	var re *RecipeError
	if !errorsAs(err, &re) || re.Path != p {
		t.Fatalf("not a RecipeError with the path: %#v", err)
	}
}

func errorsAs(err error, target **RecipeError) bool {
	re, ok := err.(*RecipeError)
	if ok {
		*target = re
	}
	return ok
}

func TestRecipeIdent(t *testing.T) {
	for in, want := range map[string]string{
		"egdir": "egdir", "My_Repo": "my-repo", "db": "db-repo", "shell": "shell-repo", "2fa": "repo-2fa", "": "repo",
		"--x--": "x", "a..b": "a-b", strings.Repeat("a", 50): strings.Repeat("a", 40),
	} {
		if got := recipeIdent(in, "repo"); got != want {
			t.Errorf("recipeIdent(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestWorkspaceNewWritesTheSkeleton runs on the private tmux server: a new
// workspace with a cloned and a linked repository leaves a valid egdir.json
// naming both with source and no run; the record carries them; a hand edit
// shows up on the next pass; a bad edit is one error naming the key; and an
// egdir.json that was there first is left alone.
func TestWorkspaceNewWritesTheSkeleton(t *testing.T) {
	srv := testServer(t)
	ctx := context.Background()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	oldHome := userHome
	userHome = func() (string, error) { return filepath.Join(dir, "home"), nil }
	t.Cleanup(func() { userHome = oldHome })
	if _, err := srv.NewSession(ctx, "main", "home", dir, "sleep 300"); err != nil {
		t.Fatal(err)
	}
	svc, st := testService(t, srv, dir)
	defer st.Close()
	svc.Reconcile(ctx)

	alpha := bareRepo(t, dir, "alpha")
	linked := filepath.Join(dir, "elsewhere", "My_Lib")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, linked, "init", "-q", "-b", "main")
	gitIn(t, linked, "commit", "-q", "--allow-empty", "-m", "init")

	w, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "stack", Repos: []string{alpha, linked}})
	if perr != nil {
		t.Fatal(perr)
	}
	folder := filepath.Join(dir, "work", "stack")
	data, err := os.ReadFile(filepath.Join(folder, RecipeFile))
	if err != nil {
		t.Fatal(err)
	}
	r, err := ValidateRecipe(data)
	if err != nil {
		t.Fatalf("the skeleton is not valid: %v\n%s", err, data)
	}
	if r.Name != "stack" || r.Image != "egdir-workspace:stack" || len(r.Components) != 2 || len(r.Databases) != 0 {
		t.Fatalf("skeleton: %+v\n%s", r, data)
	}
	a, _ := r.Component("alpha")
	lib, ok := r.Component("my-lib")
	if !ok || a.Source != alpha || a.Path != "alpha" || a.Run != "" || lib.Source != linked || lib.Path != "My_Lib" || lib.Run != "" {
		t.Fatalf("components: %+v %+v\n%s", a, lib, data)
	}
	if w.RecipeError != "" || len(w.Components) != 2 || w.Components[0].Name != "alpha" || w.Components[1].Source != linked {
		t.Fatalf("the new workspace does not carry its recipe: %+v", w)
	}
	// Python's validator agrees with ours on the skeleton.
	if py := pythonValidate(t, data); py != "" {
		t.Fatalf("runtime.py rejects the skeleton: %s\n%s", py, data)
	}

	// A hand edit: alpha becomes a service and gets a database.
	edited := `{"version": 1, "name": "stack", "image": "egdir-workspace:stack", "databases": ["app"], "components": {
	  "alpha": {"run": "make serve", "port": 4100, "ready": "/", "env": {"DATABASE_URL": "${DB_URL_app}", "TOKEN": "${TOKEN}"}},
	  "my-lib": {"path": "My_Lib"}}}`
	if err := os.WriteFile(filepath.Join(folder, RecipeFile), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	w = workspaceNamed(t, svc, "stack")
	if w.RecipeError != "" || strings.Join(w.Databases, ",") != "app" || len(w.Components) != 2 {
		t.Fatalf("after edit: %+v", w)
	}
	if c := w.Components[0]; c.Name != "alpha" || !c.IsService() || c.Port != 4100 || c.Ready != "/" ||
		strings.Join(c.Env, ",") != "DATABASE_URL,TOKEN" || strings.Join(c.Databases, ",") != "app" {
		t.Fatalf("alpha after edit: %+v", c)
	}
	if out, _ := json.Marshal(w); strings.Contains(string(out), "${") {
		t.Fatalf("an env value is in the workspace record: %s", out)
	}

	// A bad edit is one error naming the key, and the components are gone until it is fixed.
	bad := strings.Replace(edited, `"port": 4100`, `"port": "4100"`, 1)
	if err := os.WriteFile(filepath.Join(folder, RecipeFile), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	svc.Reconcile(ctx)
	w = workspaceNamed(t, svc, "stack")
	want := filepath.Join(folder, RecipeFile) + ": component alpha: port must be a unique integer between 1 and 65535"
	if w.RecipeError != want || len(w.Components) != 0 {
		t.Fatalf("after bad edit: %q %+v", w.RecipeError, w.Components)
	}
	if py := pythonValidate(t, []byte(bad)); !strings.HasSuffix(py, "component alpha: port must be a unique integer between 1 and 65535") {
		t.Fatalf("runtime.py says %q", py)
	}

	// Stop and start keep reading the file; the fixed file comes back clean.
	if err := os.WriteFile(filepath.Join(folder, RecipeFile), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, perr := svc.StopWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"}); perr != nil {
		t.Fatal(perr)
	}
	w, perr = svc.StartWorkspace(ctx, proto.WorkspaceRef{Workspace: "stack"})
	if perr != nil {
		t.Fatal(perr)
	}
	if w.RecipeError != "" || len(w.Components) != 2 {
		t.Fatalf("after start: %+v", w)
	}

	// A folder that already holds an egdir.json keeps it, byte for byte.
	other := filepath.Join(dir, "work", "kept")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	mine := []byte("{\"version\": 1, \"name\": \"kept\", \"image\": \"x\", \"components\": {\"alpha\": {}}}\n")
	if err := os.WriteFile(filepath.Join(other, RecipeFile), mine, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "kept", Repos: []string{alpha}}); perr != nil {
		t.Fatal(perr)
	}
	if got, _ := os.ReadFile(filepath.Join(other, RecipeFile)); string(got) != string(mine) {
		t.Fatalf("the existing recipe was rewritten:\n%s", got)
	}

	// No repositories, no recipe: there is nothing valid to write.
	if _, perr := svc.NewWorkspace(ctx, proto.WorkspaceNewParams{Name: "empty"}); perr != nil {
		t.Fatal(perr)
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "empty", RecipeFile)); !os.IsNotExist(err) {
		t.Fatalf("an empty workspace got a recipe: %v", err)
	}
	empty := workspaceNamed(t, svc, "empty")
	if empty.RecipeError != "" || empty.Components != nil {
		t.Fatalf("empty: %+v", empty)
	}
}

// pythonValidate runs box/runtime.py validate_recipe on data and returns
// its error message, or "" when it accepts the recipe. Skips without python3.
func pythonValidate(t *testing.T, data []byte) string {
	t.Helper()
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	script := `import json, sys
sys.path.insert(0, sys.argv[1])
import runtime
try:
    runtime.validate_recipe(json.loads(sys.stdin.read()))
except ValueError as e:
    print(e)
`
	out, err := runPython(t, script, filepath.Join(root, "box"), data)
	if err != nil {
		t.Skipf("python3: %v", err)
	}
	return strings.TrimSpace(out)
}
