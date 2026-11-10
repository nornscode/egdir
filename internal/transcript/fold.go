package transcript

import "github.com/nornscode/egdir/internal/proto"

// RoleFold is the place in a folded conversation of a subagent whose call
// is not held: a fold with no call line above it.
const RoleFold = "fold"

// Folded is a conversation with each subagent's entries taken out of the
// main line and kept under the call that started it.
type Folded struct {
	Main   []proto.Entry            // the main conversation, a RoleFold entry where an orphan fold sits
	Groups map[string][]proto.Entry // a subagent's entries, by the call id (Entry.Call) that started it
	Names  map[string]string        // the subagent's type, by call id
}

// Fold separates the subagents' entries from the main conversation. Each
// goes to the call it names, else to the latest subagent call before it;
// one whose call is not held is shown at its own place, as a fold with no
// call line. The kept entries lose their marks, so they read plainly
// inside the fold.
func Fold(entries []proto.Entry) Folded {
	f := Folded{Groups: map[string][]proto.Entry{}, Names: map[string]string{}}
	calls := map[string]bool{}
	for _, en := range entries {
		if en.Side == "" && en.Role == RoleTool && en.Subagent != "" && en.Call != "" {
			calls[en.Call] = true
		}
	}
	last := ""
	for _, en := range entries {
		if en.Side == "" {
			if en.Role == RoleTool && en.Subagent != "" && en.Call != "" {
				last, f.Names[en.Call] = en.Call, en.Subagent
			}
			f.Main = append(f.Main, en)
			continue
		}
		key := en.Parent
		switch {
		case key != "" && calls[key]:
		case key == "" && last != "":
			key = last
		default:
			if key == "" {
				key = "side:" + en.Side
			}
			if _, ok := f.Groups[key]; !ok {
				f.Main = append(f.Main, proto.Entry{Role: RoleFold, Call: key})
				f.Names[key] = "subagent"
			}
		}
		en.Side, en.Parent, en.Subagent = "", "", ""
		f.Groups[key] = append(f.Groups[key], en)
	}
	return f
}
