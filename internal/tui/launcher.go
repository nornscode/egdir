package tui

// The launcher: every act of making (C, t, A, and a sentence at the prompt
// with no agent to take it) opens the centre popup with the steps it needs,
// a name, the repositories, a profile, a model, a first message, and acts
// once the last is answered. Nothing typed as a name is ever sent to an
// agent; only the step named message is. Where no popup can open, the same
// steps run in eg's pane, one footer question or one list at a time.

import (
	"fmt"
	"github.com/nornscode/egdir/internal/model"
	"os"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/nornscode/egdir/internal/proto"
)

const popupLauncher = "launcher"

// The keys a step's answer is filed under.
const (
	stepName     = "name"
	stepRepos    = "repos"
	stepProjects = "projects"
	stepProfile  = "profile"
	stepModel    = "model"
	stepMessage  = "message"
)

// launchStep is one question of the launcher: text, or a choice from a
// list. A choice step with By picks its list by the answer to the step of
// that key (a profile's models), and one with a single choice or none
// answers itself without being shown.
type launchStep struct {
	Key      string
	Prompt   string
	Hint     string                 `json:",omitempty"` // a text step's placeholder
	Text     string                 `json:",omitempty"` // a text step's answer as it opens
	Optional bool                   `json:",omitempty"` // a text step may be left empty
	Choices  []popupItem            `json:",omitempty"`
	By       string                 `json:",omitempty"`
	ByChoice map[string][]popupItem `json:",omitempty"`
}

func (st launchStep) choice() bool { return st.Choices != nil || st.By != "" }

// choicesFor is what a choice step offers, given the answers so far.
func (st launchStep) choicesFor(answers map[string]string) []popupItem {
	if st.By != "" {
		return st.ByChoice[answers[st.By]]
	}
	return st.Choices
}

// answersItself is a choice step with nothing to choose between: its one
// choice, or "" with none.
func (st launchStep) answersItself(answers map[string]string) (string, bool) {
	if !st.choice() {
		return "", false
	}
	c := st.choicesFor(answers)
	switch len(c) {
	case 0:
		return "", true
	case 1:
		return c[0].ID, true
	}
	return "", false
}

// launcher is one act of making in progress: its steps, what to do with
// the answers, and in eg's pane, where it has got to.
type launcher struct {
	title   string
	steps   []launchStep
	done    func(m *Model, answers map[string]string) tea.Cmd
	idx     int
	answers map[string]string
}

// openLauncher shows l's steps in the centre popup, else in eg's pane.
func (m *Model) openLauncher(l *launcher) tea.Cmd {
	m.launch = l
	if m.canPopup() {
		return m.startModal(popupReq{Kind: popupLauncher, Prompt: l.title, Steps: l.steps}, nil)
	}
	return m.launchHere()
}

// launcherClosed acts on the popup's answers; a popup that never ran
// asks the same steps in eg's pane.
func (m *Model) launcherClosed(msg popupDone) tea.Cmd {
	l := m.launch
	if l == nil {
		return nil
	}
	if !msg.ok {
		return m.launchHere()
	}
	m.launch = nil
	if !msg.res.Submit {
		return nil
	}
	return l.done(m, msg.res.Answers)
}

// launchHere starts the steps over in eg's pane.
func (m *Model) launchHere() tea.Cmd {
	m.launch.idx, m.launch.answers = 0, map[string]string{}
	return m.launchStepHere()
}

// launchStepHere asks the step the launcher is on in eg's pane: a footer
// question for text, the palette's list for a choice. Past the last it acts.
func (m *Model) launchStepHere() tea.Cmd {
	l := m.launch
	for l.idx < len(l.steps) {
		st := l.steps[l.idx]
		if id, ok := st.answersItself(l.answers); ok {
			l.answers[st.Key] = id
			l.idx++
			continue
		}
		break
	}
	if l.idx >= len(l.steps) {
		m.launch = nil
		return l.done(m, l.answers)
	}
	st := l.steps[l.idx]
	if !st.choice() {
		m.mode, m.prompt = modePrompt, promptLaunch
		m.input.Prompt = l.title + " · " + st.Prompt
		m.input.Placeholder = st.Hint
		m.input.SetValue(st.Text)
		m.input.CursorEnd()
		return m.input.Focus()
	}
	items := st.choicesFor(l.answers)
	choices := make([]Action, len(items))
	for i, it := range items {
		id := it.ID
		choices[i] = Action{ID: it.ID, Title: it.Title, Enabled: always, Run: func(m *Model) tea.Cmd {
			if m.launch != l {
				return nil
			}
			l.answers[st.Key] = id
			l.idx++
			return m.launchStepHere()
		}}
	}
	return m.paletteHere("", l.title+" · "+st.Prompt, choices)
}

// launchAnswer is a text step answered in eg's pane.
func (m *Model) launchAnswer(text string) tea.Cmd {
	l := m.launch
	if l == nil || l.idx >= len(l.steps) {
		return nil
	}
	st := l.steps[l.idx]
	if text == "" && !st.Optional {
		m.launch = nil
		return func() tea.Msg { return errMsg{fmt.Errorf("%s needs %s", l.title, strings.TrimSuffix(st.Prompt, ":"))} }
	}
	l.answers[st.Key] = text
	l.idx++
	return m.launchStepHere()
}

// The makers.

// profileStep is the agent's profile, the default first.
func (m *Model) profileStep() launchStep {
	st := launchStep{Key: stepProfile, Prompt: "profile:", Choices: []popupItem{}}
	for _, name := range m.agentProfiles() {
		title := name + "  " + strings.Join(m.cfg.Profiles[name].Command, " ")
		if name == m.cfg.Defaults.Profile {
			title += "  (the default)"
		}
		st.Choices = append(st.Choices, popupItem{ID: name, Title: title})
	}
	return st
}

// modelStep is the chosen profile's models, its default first.
func (m *Model) modelStep() launchStep {
	st := launchStep{Key: stepModel, Prompt: "model:", By: stepProfile, ByChoice: map[string][]popupItem{}}
	for _, name := range m.agentProfiles() {
		for i, model := range m.cfg.Profiles[name].Models {
			title := model
			if i == 0 {
				title += "  (the default)"
			}
			st.ByChoice[name] = append(st.ByChoice[name], popupItem{ID: model, Title: title})
		}
	}
	return st
}

func messageStep(text string) launchStep {
	return launchStep{Key: stepMessage, Prompt: "first message:", Text: text, Optional: true,
		Hint: "what the agent starts on; enter alone starts it with no prompt"}
}

// agentSteps are what an agent needs: a profile, a model, a first message.
func (m *Model) agentSteps(text string) []launchStep {
	return []launchStep{m.profileStep(), m.modelStep(), messageStep(text)}
}

// newWorkspaceLauncher is C: a name, then the repositories. A path or URL
// typed at the prompt opens it with both filled in, typed; left as it was,
// it means what it always has (newWorkspaceFrom).
func (m *Model) newWorkspaceLauncher(name, typed string) tea.Cmd {
	host := "this machine"
	if e := m.env(); e != nil && e.Box != nil {
		host = e.Name
	}
	e := m.env()
	return m.openLauncher(&launcher{
		title: "new workspace on " + host,
		steps: []launchStep{
			{Key: stepName, Prompt: "its name:", Hint: "one word, e.g. norns", Text: name},
			{Key: stepRepos, Prompt: "its repositories:", Hint: "git URLs or checkouts, space separated; enter alone makes it empty", Text: typed, Optional: true},
		},
		done: func(m *Model, a map[string]string) tea.Cmd {
			name := strings.TrimSpace(a[stepName])
			if name == "" || strings.ContainsAny(name, " \t") {
				return func() tea.Msg {
					return errMsg{fmt.Errorf("a workspace name is one word; its repositories are the next question")}
				}
			}
			if typed != "" && strings.TrimSpace(a[stepRepos]) == typed {
				return m.newWorkspaceFrom(e, typed, name)
			}
			p := proto.WorkspaceNewParams{Name: name}
			for _, arg := range strings.Fields(a[stepRepos]) {
				p.Repos = append(p.Repos, expandHome(e, arg))
			}
			return m.call(e, "workspace.new", p, nil, "workspace "+p.Name+" open")
		},
	})
}

// newThreadLauncher is t on a workspace: a name, and on main which
// checkouts. With text, a sentence typed on the workspace, it goes on to
// the agent's steps, the sentence as the first message.
func (m *Model) newThreadLauncher(text string) tea.Cmd {
	e, wsID := m.promptWorkspace()
	return m.newThreadIn(e, wsID, text)
}

// pickWorkspace is t: which workspace the new thread goes in, the selected
// thread's first so Enter keeps it, then every running one on every host;
// the name and the rest follow in the launcher for that workspace.
func (m *Model) pickWorkspace() tea.Cmd {
	cur, curID := m.promptWorkspace()
	var first, rest []popupItem
	where := map[string]struct {
		e  *env
		id string
	}{}
	for _, e := range m.envs {
		for _, w := range e.state.Workspaces {
			if w.Kind == "managed" {
				continue // threads are a host workspace's
			}
			id := e.Name + "/" + w.ID
			title := w.Name
			if len(m.envs) >= 2 {
				title += " · " + e.Name
			}
			it := popupItem{ID: id, Title: title}
			if stopped(w) {
				it.Off, it.Why = true, "stopped"
			}
			where[id] = struct {
				e  *env
				id string
			}{e, w.ID}
			if e == cur && w.ID == curID {
				first = append(first, it)
			} else {
				rest = append(rest, it)
			}
		}
	}
	items := append(first, rest...)
	if len(items) == 0 {
		return func() tea.Msg {
			return errMsg{fmt.Errorf("no workspace to make a thread in; a folder or git URL at the prompt makes one")}
		}
	}
	return m.openLauncher(&launcher{
		title: "new thread",
		steps: []launchStep{{Key: "workspace", Prompt: "in workspace:", Choices: items}},
		done: func(m *Model, a map[string]string) tea.Cmd {
			w, ok := where[a["workspace"]]
			if !ok {
				return nil
			}
			return m.newThreadIn(w.e, w.id, "")
		},
	})
}

// newThreadIn is the launcher for a thread in workspace wsID on e.
func (m *Model) newThreadIn(e *env, wsID, text string) tea.Cmd {
	ws := m.workspace(e, wsID)
	if ws == nil {
		return nil
	}
	name := ""
	if text != "" {
		name = m.threadName(e, text)
	}
	steps := []launchStep{{Key: stepName, Prompt: "its name:", Text: name,
		Hint: "the branch, e.g. fix-login; worktrees of every repository"}}
	if wsID == "main" {
		steps = append(steps, launchStep{Key: stepProjects, Prompt: "its projects:", Text: m.guessProject(e, wsID),
			Hint: m.projectsHint(e, ws)})
	}
	withAgent := text != ""
	if withAgent {
		steps = append(steps, m.agentSteps(text)...)
	}
	return m.openLauncher(&launcher{
		title: "new thread in " + ws.Name,
		steps: steps,
		done: func(m *Model, a map[string]string) tea.Cmd {
			f := strings.Fields(a[stepName])
			if len(f) != 1 {
				return func() tea.Msg { return errMsg{fmt.Errorf("a thread's name is one word, its branch")} }
			}
			p := proto.ThreadNewParams{Workspace: wsID, Name: f[0], Projects: strings.Fields(a[stepProjects])}
			flash := "opened " + p.Name + "; A launches an agent in it"
			if withAgent {
				p.Profile, p.Model, p.Message = m.profileOrDefault(a[stepProfile]), a[stepModel], strings.TrimSpace(a[stepMessage])
				flash = "opened " + p.Name
			}
			m.pendingThread = p.Name
			return m.call(e, "thread.new", p, nil, flash)
		},
	})
}

// newAgentLauncher is A on a thread: a profile, a model, a first message,
// text already in it when a sentence was typed on the thread.
func (m *Model) newAgentLauncher(th *proto.ThreadView, text string) tea.Cmd {
	e := m.env()
	return m.openLauncher(&launcher{
		title: "new agent in " + th.Name,
		steps: m.agentSteps(text),
		done: func(m *Model, a map[string]string) tea.Cmd {
			p := proto.LaunchParams{Thread: th.ID, Profile: m.profileOrDefault(a[stepProfile]), Model: a[stepModel]}
			if msg := strings.TrimSpace(a[stepMessage]); msg != "" {
				p.Extra = []string{msg}
			}
			return m.call(e, "agent.launch", p, nil, p.Profile+" in "+th.Name)
		},
	})
}

// profileOrDefault is the profile answered, or the default when the step
// answered itself with nothing to offer.
func (m *Model) profileOrDefault(p string) string {
	if p == "" {
		return m.cfg.Defaults.Profile
	}
	return p
}

// The popup's side: the launcher's steps in the program tmux runs.

// launchStepper is the launcher's state inside the popup.
type launchStepper struct {
	idx     int
	answers map[string]string
	shown   []popupItem // the choice step's matches
	missing bool        // enter on an empty required step: say so
}

// startLauncher readies the popup on its first step, with what was typed
// before it opened.
func (p *modal) startLauncher(ahead string) {
	p.ls = &launchStepper{answers: map[string]string{}}
	p.filter = textinput.New()
	p.filter.SetStyles(inputStyles())
	p.filter.SetVirtualCursor(false)
	p.area = textarea.New()
	p.area.Prompt = ""
	p.area.ShowLineNumbers = false
	p.area.SetStyles(areaStyles())
	p.area.CharLimit = 0
	p.area.KeyMap.InsertNewline.SetEnabled(false)
	p.area.SetVirtualCursor(false)
	p.enterStep(1, ahead)
}

// enterStep moves to the step the launcher is on, passing over the ones
// that answer themselves in direction dir. It finishes past the last and
// closes before the first.
func (p *modal) enterStep(dir int, ahead string) (tea.Model, tea.Cmd) {
	ls := p.ls
	for ls.idx >= 0 && ls.idx < len(p.req.Steps) {
		st := p.req.Steps[ls.idx]
		id, ok := st.answersItself(ls.answers)
		if !ok {
			break
		}
		ls.answers[st.Key] = id
		ls.idx += dir
	}
	if ls.idx < 0 {
		return p.finish(popupResult{})
	}
	if ls.idx >= len(p.req.Steps) {
		return p.finish(popupResult{Answers: ls.answers, Submit: true})
	}
	st := p.req.Steps[ls.idx]
	ls.missing = false
	if st.choice() {
		p.filter.Prompt = st.Prompt + " "
		p.filter.SetValue(ahead)
		p.filter.CursorEnd()
		p.filter.Focus()
		p.area.Blur()
		p.refilterStep()
		if prev, ok := ls.answers[st.Key]; ok {
			for i, it := range ls.shown {
				if it.ID == prev {
					p.idx = i
				}
			}
		}
		p.sizeLauncher()
		return p, nil
	}
	text, ok := ls.answers[st.Key]
	if !ok {
		text = st.Text
	}
	p.area.Placeholder = st.Hint
	p.area.SetValue(text + ahead)
	p.area.CursorEnd()
	p.area.Focus()
	p.filter.Blur()
	p.sizeLauncher()
	return p, nil
}

func (p *modal) refilterStep() {
	st := p.req.Steps[p.ls.idx]
	p.ls.shown = rankBy(st.choicesFor(p.ls.answers), func(it popupItem) (string, string, bool) { return it.ID, it.Title, true }, p.filter.Value())
	p.shown = p.ls.shown
	p.idx, p.top = 0, 0
}

// sizeLauncher fits the step to the popup: the title, the answers so far,
// and the question take the top, the footer the last line.
func (p *modal) sizeLauncher() {
	if p.width == 0 {
		return
	}
	p.area.SetWidth(p.width)
	h := 1
	if p.ls.idx < len(p.req.Steps) && p.req.Steps[p.ls.idx].Key == stepMessage {
		h = max(1, p.height-4)
	}
	p.area.SetHeight(h)
	p.filter.SetWidth(max(10, p.width-ansi.StringWidth(p.filter.Prompt)-1))
}

func (p *modal) launcherKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	ls := p.ls
	st := p.req.Steps[ls.idx]
	switch msg.String() {
	case "ctrl+c":
		return p.finish(popupResult{})
	case "esc", "shift+tab":
		// Back a step, keeping what was answered; before the first, close.
		ls.idx--
		return p.enterStep(-1, "")
	case "enter", "tab":
		if st.choice() {
			if p.idx >= len(ls.shown) {
				return p, nil
			}
			ls.answers[st.Key] = ls.shown[p.idx].ID
		} else {
			text := strings.TrimSpace(strings.ReplaceAll(p.area.Value(), "\n", " "))
			if text == "" && !st.Optional {
				ls.missing = true
				return p, nil
			}
			ls.answers[st.Key] = text
		}
		ls.idx++
		return p.enterStep(1, "")
	}
	if st.choice() {
		switch msg.String() {
		case "down", "ctrl+n":
			p.idx = min(p.idx+1, max(0, len(ls.shown)-1))
			p.keepVisible()
			return p, nil
		case "up", "ctrl+p":
			p.idx = max(p.idx-1, 0)
			p.keepVisible()
			return p, nil
		}
		var cmd tea.Cmd
		p.filter, cmd = p.filter.Update(msg)
		p.refilterStep()
		return p, cmd
	}
	ls.missing = false
	var cmd tea.Cmd
	p.area, cmd = p.area.Update(msg)
	return p, cmd
}

// launcherView: the title and the answers so far, the question, its text
// or its list, and what enter and esc do.
func (p *modal) launcherView(v tea.View) tea.View {
	ls := p.ls
	st := p.req.Steps[ls.idx]
	head := p.req.Prompt
	for _, prev := range p.req.Steps[:ls.idx] {
		if a := ls.answers[prev.Key]; a != "" && prev.Key != stepMessage {
			head += " · " + a
		}
	}
	// The last question is the one after which every step answers itself,
	// a choice's later steps judged by what is selected now.
	tentative := map[string]string{}
	for k, v := range ls.answers {
		tentative[k] = v
	}
	if st.choice() && p.idx < len(ls.shown) {
		tentative[st.Key] = ls.shown[p.idx].ID
	}
	last := true
	for _, next := range p.req.Steps[ls.idx+1:] {
		if _, ok := next.answersItself(tentative); !ok {
			last = false
		}
	}
	foot := "enter next · esc back"
	if last {
		foot = "enter makes it · esc back"
	}
	if ls.missing {
		foot = strings.TrimSuffix(st.Prompt, ":") + " is needed · esc back"
	}
	out := []string{dim.Render(ansi.Truncate(head, p.width, "…"))}
	var cur *tea.Cursor
	if st.choice() {
		out = append(out, p.filter.View())
		if c := p.filter.Cursor(); c != nil {
			c.Y = 1
			cur = c
		}
		rows := max(1, p.height-3)
		if p.idx < p.top {
			p.top = p.idx
		}
		if p.idx >= p.top+rows {
			p.top = p.idx - rows + 1
		}
		end := min(len(ls.shown), p.top+rows)
		for i := p.top; i < end; i++ {
			out = append(out, p.row(ls.shown[i], i == p.idx))
		}
	} else {
		out = append(out, ansi.Truncate(st.Prompt, p.width, "…"))
		out = append(out, strings.Split(p.area.View(), "\n")...)
		if c := p.area.Cursor(); c != nil {
			c.Y += 2
			cur = c
		}
	}
	for len(out) < p.height-1 {
		out = append(out, "")
	}
	out = out[:max(1, min(len(out), p.height-1))]
	out = append(out, dim.Render(ansi.Truncate(foot, p.width, "…")))
	v.SetContent(strings.Join(out, "\n"))
	v.Cursor = cur
	return v
}

// projectsHint names the checkouts a thread on main can use: the folders
// under main's own location on that host, which on a box is not this
// machine's [paths] projects.
func (m *Model) projectsHint(e *env, ws *model.Workspace) string {
	root := ws.Location
	if root == "" {
		root = m.cfg.Paths.Projects
	}
	var names []string
	if e != nil && e.Box == nil {
		if entries, err := os.ReadDir(root); err == nil {
			for _, d := range entries {
				if d.IsDir() && !strings.HasPrefix(d.Name(), ".") {
					names = append(names, d.Name())
				}
			}
		}
	}
	if len(names) > 0 {
		if len(names) > 6 {
			names = append(names[:6], "…")
		}
		return "checkouts under " + root + ": " + strings.Join(names, " ")
	}
	return "checkouts under " + root + " on " + e.Name + ", space separated"
}
