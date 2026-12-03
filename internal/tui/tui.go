// Package tui is SocioTerm's terminal interface: a chat list on the left, the
// open conversation on the right, and a status bar.
package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/AbrarZaved/SocioTerm/internal/core"
)

const (
	chatLimit    = 100
	historyLimit = 60
	rpcTimeout   = 30 * time.Second
)

type focusArea int

// Chat list categories, shown as tabs above the list.
type category int

const (
	catAll category = iota
	catPeople
	catGroups
	catChannels
	numCategories
)

var categoryNames = [numCategories][2]string{
	{"All", "All"},
	{"People", "Ppl"},
	{"Groups", "Grp"},
	{"Channels", "Chan"},
}

// matches reports whether a chat belongs in a category.
func (c category) matches(k core.ChatKind) bool {
	switch c {
	case catPeople:
		return k == core.KindPerson
	case catGroups:
		return k == core.KindGroup
	case catChannels:
		return k == core.KindChannel
	}
	return true
}

const (
	focusChats focusArea = iota
	focusInput
)

// Messages produced by commands.
type (
	eventMsg     struct{ ev core.Event }
	hubClosedMsg struct{}
	chatsMsg     struct {
		p     core.Platform
		chats []core.Chat
		err   error
	}
	historyMsg struct {
		ref  core.ChatRef
		msgs []core.Message
		err  error
	}
	sentMsg struct {
		ref core.ChatRef
		msg core.Message
		err error
	}
)

// Model is the Bubble Tea model of the whole screen.
type Model struct {
	ctx    context.Context
	hub    *core.Hub
	events <-chan core.Event

	w, h    int
	chats   []core.Chat   // every chat, newest first
	cat     category      // tab shown
	app     core.Platform // "" shows every platform
	sel     core.ChatRef  // highlighted in the list
	open    core.ChatRef  // shown on the right
	chatTop int           // first visible row of the chat list
	msgs    map[core.ChatRef][]core.Message
	status  map[core.Platform]core.StatusEvent
	focus   focusArea
	flash   string

	// notify, if set, is told about incoming messages for desktop
	// notifications; termFocused tracks whether the window is in front.
	notify      func(chatTitle string, m core.Message)
	termFocused bool

	vp    viewport.Model
	input textinput.Model
}

// New builds the UI model. Start the hub before running it.
func New(ctx context.Context, hub *core.Hub) Model {
	in := textinput.New()
	in.Prompt = "> "
	in.Placeholder = "Type a message…"
	in.CharLimit = 4096

	m := Model{
		ctx:    ctx,
		hub:    hub,
		events: hub.Events(),
		msgs:   make(map[core.ChatRef][]core.Message),
		status: make(map[core.Platform]core.StatusEvent),
		vp:     viewport.New(),
		input:  in,

		termFocused: true, // until the terminal says otherwise
	}
	for _, p := range hub.Platforms() {
		m.status[p] = core.StatusEvent{Platform: p, Text: "connecting…"}
	}
	return m
}

// Run starts the hub and shows the UI until the user quits. notify, if not
// nil, is called for every incoming message except those in the chat that
// is open while the window is in front.
func Run(ctx context.Context, hub *core.Hub, notify func(chatTitle string, m core.Message)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	hub.Start(ctx)
	m := New(ctx, hub)
	m.notify = notify
	_, err := tea.NewProgram(m, tea.WithContext(ctx)).Run()
	if err != nil && ctx.Err() != nil {
		return nil
	}
	return err
}

func (m Model) Init() tea.Cmd { return m.waitEvent() }

// ---- commands ----

func (m Model) waitEvent() tea.Cmd {
	return func() tea.Msg {
		select {
		case e, ok := <-m.events:
			if !ok {
				return hubClosedMsg{}
			}
			return eventMsg{e}
		case <-m.ctx.Done():
			return hubClosedMsg{}
		}
	}
}

func (m Model) loadChats(p core.Platform) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, rpcTimeout)
		defer cancel()
		chats, err := m.hub.Chats(ctx, p, chatLimit)
		return chatsMsg{p, chats, err}
	}
}

func (m Model) loadHistory(ref core.ChatRef) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, rpcTimeout)
		defer cancel()
		msgs, err := m.hub.History(ctx, ref, historyLimit)
		return historyMsg{ref, msgs, err}
	}
}

func (m Model) send(ref core.ChatRef, text string) tea.Cmd {
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(m.ctx, rpcTimeout)
		defer cancel()
		msg, err := m.hub.Send(ctx, ref, text)
		return sentMsg{ref, msg, err}
	}
}

// ---- update ----

func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.w, m.h = msg.Width, msg.Height
		m.layout()
		m.ensureVisible()
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)

	case tea.FocusMsg:
		m.termFocused = true
		return m, nil

	case tea.BlurMsg:
		m.termFocused = false
		return m, nil

	case eventMsg:
		cmd := m.handleEvent(msg.ev)
		return m, tea.Batch(cmd, m.waitEvent())

	case hubClosedMsg:
		return m, nil

	case chatsMsg:
		if msg.err != nil {
			m.flash = fmt.Sprintf("%s: %v", msg.p, msg.err)
			return m, nil
		}
		m.mergeChats(msg.p, msg.chats)
		return m, nil

	case historyMsg:
		if msg.err != nil {
			m.flash = fmt.Sprintf("history: %v", msg.err)
			return m, nil
		}
		for _, x := range msg.msgs {
			m.addMessage(x)
		}
		if msg.ref == m.open {
			m.refreshMessages(true)
		}
		return m, nil

	case sentMsg:
		if msg.err != nil {
			m.flash = fmt.Sprintf("send failed: %v", msg.err)
			return m, nil
		}
		m.addMessage(msg.msg)
		m.touchChat(msg.msg)
		if msg.ref == m.open {
			m.refreshMessages(true)
		}
		return m, nil
	}

	if m.focus == focusInput {
		var cmd tea.Cmd
		m.input, cmd = m.input.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m Model) handleKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	switch key {
	case "ctrl+c":
		return m, tea.Quit
	case "ctrl+r":
		var cmds []tea.Cmd
		for p, st := range m.status {
			if st.Connected {
				cmds = append(cmds, m.loadChats(p))
			}
		}
		m.flash = ""
		return m, tea.Batch(cmds...)
	case "tab", "shift+tab":
		return m.toggleFocus()
	}

	if m.focus == focusChats {
		switch key {
		case "q":
			return m, tea.Quit
		case "left", "h":
			m.setFilter((m.cat+numCategories-1)%numCategories, m.app)
		case "right", "l":
			m.setFilter((m.cat+1)%numCategories, m.app)
		case "1", "2", "3", "4":
			m.setFilter(category(key[0]-'1'), m.app)
		case "a":
			m.setFilter(m.cat, m.nextApp())
		case "up", "k":
			m.moveSel(-1)
		case "down", "j":
			m.moveSel(1)
		case "home", "g":
			m.moveSel(-len(m.chats))
		case "end", "G":
			m.moveSel(len(m.chats))
		case "enter":
			return m.openSelected()
		}
		return m, nil
	}

	switch key {
	case "esc":
		m.focus = focusChats
		m.input.Blur()
		return m, nil
	case "pgup":
		m.vp.PageUp()
		return m, nil
	case "pgdown":
		m.vp.PageDown()
		return m, nil
	case "enter":
		text := strings.TrimSpace(m.input.Value())
		if text == "" || m.open == (core.ChatRef{}) {
			return m, nil
		}
		m.input.Reset()
		m.flash = ""
		return m, m.send(m.open, text)
	}
	var cmd tea.Cmd
	m.input, cmd = m.input.Update(k)
	return m, cmd
}

func (m Model) toggleFocus() (tea.Model, tea.Cmd) {
	if m.focus == focusChats {
		if m.open == (core.ChatRef{}) {
			return m.openSelected()
		}
		m.focus = focusInput
		return m, m.input.Focus()
	}
	m.focus = focusChats
	m.input.Blur()
	return m, nil
}

func (m Model) openSelected() (tea.Model, tea.Cmd) {
	i := m.index(m.sel)
	if i < 0 {
		return m, nil
	}
	m.open = m.sel
	m.chats[i].Unread = 0
	m.focus = focusInput
	m.flash = ""
	m.refreshMessages(true)
	return m, tea.Batch(m.input.Focus(), m.loadHistory(m.open))
}

func (m *Model) handleEvent(ev core.Event) tea.Cmd {
	switch e := ev.(type) {
	case core.MessageEvent:
		if m.addMessage(e.Message) {
			m.touchChat(e.Message)
			if e.Message.Chat == m.open {
				m.refreshMessages(false)
			}
			if m.shouldNotify(e.Message) {
				title := ""
				if i := m.index(e.Message.Chat); i >= 0 {
					title = m.chats[i].Title
				}
				m.notify(title, e.Message)
			}
		}
	case core.StatusEvent:
		m.status[e.Platform] = e
		if e.Err != nil {
			m.flash = fmt.Sprintf("%s: %v", e.Platform, e.Err)
		}
		if e.Connected {
			return m.loadChats(e.Platform)
		}
	case core.ChatsChangedEvent:
		if m.status[e.Platform].Connected {
			return m.loadChats(e.Platform)
		}
	}
	return nil
}

// ---- state helpers ----

// shouldNotify reports whether an incoming message deserves a desktop
// notification: someone else's message in a one-to-one chat that isn't
// the one being read right now. Groups and channels only update the list.
func (m *Model) shouldNotify(x core.Message) bool {
	if m.notify == nil || x.Outgoing {
		return false
	}
	if m.termFocused && x.Chat == m.open {
		return false
	}
	kind := x.ChatKind
	if kind == core.KindUnknown {
		if i := m.index(x.Chat); i >= 0 {
			kind = m.chats[i].Kind
		}
	}
	// A chat we know nothing about is most likely a new person writing.
	return kind == core.KindPerson || kind == core.KindUnknown
}

func (m *Model) index(ref core.ChatRef) int {
	for i, c := range m.chats {
		if c.Ref == ref {
			return i
		}
	}
	return -1
}

// shown reports whether a chat passes the current tab and app filter.
func (m *Model) shown(c core.Chat) bool {
	return m.cat.matches(c.Kind) && (m.app == "" || c.Ref.Platform == m.app)
}

// visible is the chat list as filtered by the tab and app filter.
func (m *Model) visible() []core.Chat {
	out := make([]core.Chat, 0, len(m.chats))
	for _, c := range m.chats {
		if m.shown(c) {
			out = append(out, c)
		}
	}
	return out
}

func visibleIndex(list []core.Chat, ref core.ChatRef) int {
	for i, c := range list {
		if c.Ref == ref {
			return i
		}
	}
	return -1
}

// setFilter switches tab and app filter, keeping the selection if it is
// still listed.
func (m *Model) setFilter(c category, app core.Platform) {
	m.cat, m.app = c, app
	m.chatTop = 0
	list := m.visible()
	if visibleIndex(list, m.sel) < 0 {
		m.sel = core.ChatRef{}
		if len(list) > 0 {
			m.sel = list[0].Ref
		}
	}
	m.ensureVisible()
}

// nextApp cycles the app filter: all apps, then each connected one.
func (m *Model) nextApp() core.Platform {
	apps := append([]core.Platform{""}, m.hub.Platforms()...)
	for i, p := range apps {
		if p == m.app {
			return apps[(i+1)%len(apps)]
		}
	}
	return ""
}

func (m *Model) moveSel(d int) {
	list := m.visible()
	if len(list) == 0 {
		return
	}
	i := visibleIndex(list, m.sel) + d
	i = max(0, min(i, len(list)-1))
	m.sel = list[i].Ref
	m.ensureVisible()
}

func (m *Model) listRows() int { return max(1, m.h-2) } // minus header and status bar

func (m *Model) ensureVisible() {
	list := m.visible()
	i := visibleIndex(list, m.sel)
	if i < 0 {
		return
	}
	rows := m.listRows()
	if i < m.chatTop {
		m.chatTop = i
	}
	if i >= m.chatTop+rows {
		m.chatTop = i - rows + 1
	}
	m.chatTop = max(0, min(m.chatTop, max(0, len(list)-rows)))
}

func (m *Model) sortChats() {
	sort.SliceStable(m.chats, func(i, j int) bool {
		return m.chats[i].LastTime.After(m.chats[j].LastTime)
	})
}

// mergeChats replaces one platform's chats with a fresh list.
func (m *Model) mergeChats(p core.Platform, fresh []core.Chat) {
	kept := m.chats[:0:0]
	for _, c := range m.chats {
		if c.Ref.Platform != p {
			kept = append(kept, c)
		}
	}
	for _, c := range fresh {
		if c.Ref == m.open {
			c.Unread = 0
		}
		kept = append(kept, c)
	}
	m.chats = kept
	m.sortChats()
	if list := m.visible(); visibleIndex(list, m.sel) < 0 && len(list) > 0 {
		m.sel = list[0].Ref
	}
	m.ensureVisible()
}

// addMessage stores a message unless it is already known. It reports
// whether the message was new.
func (m *Model) addMessage(x core.Message) bool {
	list := m.msgs[x.Chat]
	for i := len(list) - 1; i >= 0; i-- {
		if list[i].ID == x.ID {
			return false
		}
	}
	list = append(list, x)
	if n := len(list); n > 1 && list[n-1].Time.Before(list[n-2].Time) {
		sort.SliceStable(list, func(i, j int) bool { return list[i].Time.Before(list[j].Time) })
	}
	m.msgs[x.Chat] = list
	return true
}

// touchChat moves a chat to the top after a new message.
func (m *Model) touchChat(x core.Message) {
	i := m.index(x.Chat)
	if i < 0 {
		title := x.Sender
		if x.Outgoing {
			title = x.Chat.ID
		}
		m.chats = append(m.chats, core.Chat{Ref: x.Chat, Kind: x.ChatKind, Title: title})
		i = len(m.chats) - 1
	}
	c := &m.chats[i]
	if !x.Time.Before(c.LastTime) {
		c.LastText, c.LastTime = x.Text, x.Time
	}
	if !x.Outgoing && x.Chat != m.open {
		c.Unread++
	}
	m.sortChats()
	if m.sel == (core.ChatRef{}) && m.shown(m.chats[m.index(x.Chat)]) {
		m.sel = x.Chat
	}
	m.ensureVisible()
}

// ---- layout & rendering ----

var (
	faint    = lipgloss.NewStyle().Faint(true)
	bold     = lipgloss.NewStyle().Bold(true)
	selected = lipgloss.NewStyle().Reverse(true)
	errStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("203"))
	youStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("78")).Bold(true)
	themStyl = lipgloss.NewStyle().Foreground(lipgloss.Color("117")).Bold(true)
	unreadSt = lipgloss.NewStyle().Foreground(lipgloss.Color("214")).Bold(true)

	platformColors = map[core.Platform]string{
		core.Telegram:  "39",
		core.WhatsApp:  "35",
		core.Messenger: "33",
		core.Mock:      "213",
	}
)

func tag(p core.Platform) string {
	c, ok := platformColors[p]
	if !ok {
		c = "250"
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Bold(true).Render(p.Short())
}

func (m *Model) leftWidth() int { return max(20, min(36, m.w/3)) }
func (m *Model) rightWidth() int {
	return max(10, m.w-m.leftWidth()-1)
}

// The right pane is: title, messages, divider, input.
func (m *Model) layout() {
	rw := m.rightWidth()
	m.vp.SetWidth(rw)
	m.vp.SetHeight(max(1, m.h-1-3))
	m.input.SetWidth(max(5, rw-lipgloss.Width(m.input.Prompt)-1))
	m.refreshMessages(false)
}

func (m *Model) refreshMessages(toBottom bool) {
	atBottom := m.vp.AtBottom()
	m.vp.SetContent(m.renderMessages(m.rightWidth()))
	if toBottom || atBottom {
		m.vp.GotoBottom()
	}
}

func (m *Model) renderMessages(width int) string {
	if m.open == (core.ChatRef{}) {
		return ""
	}
	list := m.msgs[m.open]
	if len(list) == 0 {
		return faint.Render("Loading messages…")
	}
	var b strings.Builder
	var lastDay string
	for _, x := range list {
		local := x.Time.Local()
		if day := local.Format("Mon, 2 Jan 2006"); day != lastDay {
			lastDay = day
			b.WriteString(faint.Render("── "+day+" ──") + "\n")
		}
		who := themStyl.Render(x.Sender)
		if x.Outgoing {
			who = youStyle.Render(x.Sender)
		}
		line := faint.Render(local.Format("15:04")) + " " + who + ": " + x.Text
		b.WriteString(ansi.Wrap(line, width, " ") + "\n")
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// fit pads or cuts s to exactly w cells.
func fit(s string, w int) string {
	if w <= 0 {
		return ""
	}
	if lipgloss.Width(s) > w {
		s = ansi.Truncate(s, w, "…")
	}
	return s + strings.Repeat(" ", max(0, w-lipgloss.Width(s)))
}

// fitLines makes s exactly h lines of w cells.
func fitLines(s string, w, h int) []string {
	lines := strings.Split(s, "\n")
	out := make([]string, h)
	for i := range out {
		if i < len(lines) {
			out[i] = fit(lines[i], w)
		} else {
			out[i] = strings.Repeat(" ", w)
		}
	}
	return out
}

func (m Model) View() tea.View {
	v := tea.NewView(m.render())
	v.AltScreen = true
	v.ReportFocus = true
	v.WindowTitle = "SocioTerm"
	return v
}

func (m Model) render() string {
	if m.w == 0 {
		return "Starting SocioTerm…"
	}
	if m.w < 40 || m.h < 8 {
		return "Window too small for SocioTerm (need 40×8)."
	}
	lw, rw, bh := m.leftWidth(), m.rightWidth(), m.h-1

	left := m.renderList(lw, bh)
	right := m.renderRight(rw, bh)
	sep := faint.Render("│")

	var b strings.Builder
	for i := 0; i < bh; i++ {
		b.WriteString(left[i] + sep + right[i] + "\n")
	}
	b.WriteString(m.renderStatus())
	return b.String()
}

// renderTabs draws the category tabs, marking those with unread chats,
// after the app filter's tag when one is set.
func (m Model) renderTabs(w int) string {
	unread := [numCategories]bool{}
	for _, c := range m.chats {
		if c.Unread == 0 || (m.app != "" && c.Ref.Platform != m.app) {
			continue
		}
		for cat := category(0); cat < numCategories; cat++ {
			if cat.matches(c.Kind) {
				unread[cat] = true
			}
		}
	}
	build := func(short int) string {
		s := ""
		if m.app != "" {
			s += " " + tag(m.app)
		}
		for cat := category(0); cat < numCategories; cat++ {
			name := categoryNames[cat][short]
			if unread[cat] {
				name += unreadSt.Render("•")
			}
			if cat == m.cat {
				name = selected.Render(" " + ansi.Strip(name) + " ")
			} else {
				name = faint.Render(" " + name + " ")
			}
			s += name
		}
		return s
	}
	s := build(0)
	if lipgloss.Width(s) > w {
		s = build(1)
	}
	return s
}

func (m Model) renderList(w, h int) []string {
	lines := []string{fit(m.renderTabs(w), w)}
	list := m.visible()
	switch {
	case len(m.chats) == 0:
		lines = append(lines, fit(faint.Render(" (no chats yet)"), w))
	case len(list) == 0:
		lines = append(lines, fit(faint.Render(" (no chats here)"), w))
	}
	rows := h - 1
	for i := m.chatTop; i < len(list) && i < m.chatTop+rows; i++ {
		c := list[i]
		badge := ""
		if c.Unread > 0 {
			badge = " " + unreadSt.Render(fmt.Sprintf("(%d)", c.Unread))
		}
		title := c.Title
		room := w - 4 - lipgloss.Width(badge)
		if lipgloss.Width(title) > room {
			title = ansi.Truncate(title, max(1, room), "…")
		}
		row := " " + tag(c.Ref.Platform) + " " + title + badge
		switch {
		case c.Ref == m.sel && m.focus == focusChats:
			row = selected.Render(ansi.Strip(fit(row, w)))
		case c.Ref == m.open:
			row = bold.Render(row)
		}
		lines = append(lines, fit(row, w))
	}
	return fitLines(strings.Join(lines, "\n"), w, h)
}

func (m Model) renderRight(w, h int) []string {
	if m.open == (core.ChatRef{}) {
		help := []string{
			"",
			bold.Render(" Welcome to SocioTerm"),
			"",
			" ↑/↓ or j/k   pick a chat",
			" enter        open it",
			" ←/→ or 1-4   All · People · Groups · Channels",
			" a            show one app only (again: next app)",
			" tab / esc    switch between list and input",
			" pgup/pgdown  scroll messages",
			" ctrl+r       reload chats",
			" ctrl+c       quit",
		}
		return fitLines(strings.Join(help, "\n"), w, h)
	}

	title := m.open.ID
	if i := m.index(m.open); i >= 0 {
		title = m.chats[i].Title
	}
	lines := []string{fit(" "+tag(m.open.Platform)+" "+bold.Render(title), w)}
	lines = append(lines, fitLines(m.vp.View(), w, h-3)...)
	lines = append(lines, faint.Render(strings.Repeat("─", w)))
	lines = append(lines, fit(m.input.View(), w))
	return lines
}

func (m Model) renderStatus() string {
	var parts []string
	for _, p := range m.hub.Platforms() {
		st := m.status[p]
		dot := lipgloss.NewStyle().Foreground(lipgloss.Color("220")).Render("●")
		switch {
		case st.Connected:
			dot = lipgloss.NewStyle().Foreground(lipgloss.Color("78")).Render("●")
		case st.Err != nil:
			dot = errStyle.Render("●")
		}
		parts = append(parts, tag(p)+" "+dot+" "+st.Text)
	}
	s := " " + strings.Join(parts, "  ")
	if m.flash != "" {
		s += "  " + errStyle.Render(m.flash)
	} else {
		s += "  " + faint.Render("←→ type · a app · tab switch · ctrl+c quit")
	}
	return fit(s, m.w)
}
