package model

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/chat"
	"github.com/charmbracelet/crush/internal/ui/keyhint"
	"github.com/charmbracelet/crush/internal/ui/styles"
	"github.com/charmbracelet/x/ansi"
)

const (
	// pillHeightWithBorder is the height of a pill including its border.
	pillHeightWithBorder = 3
	// minTodoPillWidth fits the to-do pill without a task name.
	minTodoPillWidth = 16
	// maxTaskDisplayLength is the maximum length of a task name in the pill.
	maxTaskDisplayLength = 40
	// maxQueueDisplayLength is the maximum length of a queue item in the list.
	maxQueueDisplayLength = 60
)

// hasIncompleteTodos returns true if there are any non-completed todos.
func hasIncompleteTodos(todos []session.Todo) bool {
	return session.HasIncompleteTodos(todos)
}

// hasInProgressTodo returns true if there is at least one in-progress todo.
func hasInProgressTodo(todos []session.Todo) bool {
	for _, todo := range todos {
		if todo.Status == session.TodoStatusInProgress {
			return true
		}
	}
	return false
}

// queuePill counts the prompts that wait. The short form is only the number.
func queuePill(queue int, short bool, t *styles.Styles) string {
	if queue <= 0 {
		return ""
	}
	triangles := styles.ForegroundGrad(t.Pills.QueueIconBase, "▶▶▶▶▶▶▶▶▶", false, t.Pills.QueueGradFromColor, t.Pills.QueueGradToColor)
	if queue < len(triangles) {
		triangles = triangles[:queue]
	}

	label := fmt.Sprintf("%d Queued", queue)
	if short {
		triangles, label = triangles[:1], strconv.Itoa(queue)
	}
	text := t.Pills.QueueLabel.Render(label)
	content := fmt.Sprintf("%s %s", strings.Join(triangles, ""), text)
	return t.Pills.Focused.Render(content)
}

// todoPill renders the todo progress pill with optional spinner and task name.
// maxWidth bounds the whole pill, frame included, so the task text shrinks
// (or drops) before it pushes the ctrl+t hint off the row.
func todoPill(todos []session.Todo, spinnerView string, expanded bool, t *styles.Styles, maxWidth int) string {
	if !hasIncompleteTodos(todos) {
		return ""
	}

	completed := 0
	var currentTodo *session.Todo
	for i := range todos {
		switch todos[i].Status {
		case session.TodoStatusCompleted:
			completed++
		case session.TodoStatusInProgress:
			if currentTodo == nil {
				currentTodo = &todos[i]
			}
		}
	}

	total := len(todos)

	label := t.Pills.TodoLabel.Render("To-Do")
	progress := t.Pills.TodoProgress.Render(fmt.Sprintf("%d/%d", completed, total))

	var content string
	if expanded {
		content = fmt.Sprintf("%s %s", label, progress)
	} else if currentTodo != nil {
		taskText := currentTodo.Content
		if currentTodo.ActiveForm != "" {
			taskText = currentTodo.ActiveForm
		}
		content = fmt.Sprintf("%s %s %s", spinnerView, label, progress)
		taskWidth := min(maxTaskDisplayLength, maxWidth-t.Pills.Focused.GetHorizontalFrameSize()-lipgloss.Width(content)-2)
		if taskWidth >= 4 {
			if ansi.StringWidth(taskText) > taskWidth {
				taskText = ansi.Truncate(taskText, taskWidth-1, "…")
			}
			content += "  " + t.Pills.TodoCurrentTask.Render(taskText)
		}
	} else {
		content = fmt.Sprintf("%s %s", label, progress)
	}

	return t.Pills.Focused.Render(content)
}

// compactionPill renders an in-flight compaction in the todo pill's shape. The
// note's " · " separated parts read from most to least important: what is
// happening, how much, then the current phase.
func compactionPill(note, spinnerView string, t *styles.Styles, maxWidth int) string {
	parts := strings.Split(note, " \u00b7 ")
	segments := make([]string, len(parts))
	for i, part := range parts {
		switch i {
		case 0:
			segments[i] = t.Pills.TodoLabel.Render(part)
		case 1:
			segments[i] = t.Pills.TodoProgress.Render(part)
		default:
			segments[i] = t.Pills.TodoCurrentTask.Render(part)
		}
	}
	content := spinnerView + " " + strings.Join(segments, t.Pills.HelpText.Render(" \u2022 "))
	contentWidth := max(1, maxWidth-t.Pills.Focused.GetHorizontalFrameSize())
	return t.Pills.Focused.Render(ansi.Truncate(content, contentWidth, "\u2026"))
}

// queueList renders the expanded queue items list.
func queueList(queueItems []string, t *styles.Styles, width int) string {
	prefix := t.Pills.QueueItemPrefix.Render() + " "
	room := max(0, min(maxQueueDisplayLength, width-lipgloss.Width(prefix)))
	lines := make([]string, len(queueItems))
	for i, item := range queueItems {
		lines[i] = prefix + queueItem(item, t, room)
	}
	return strings.Join(lines, "\n")
}

// queueItem renders one queued prompt on a single line. A report is named for
// the subagent or job that sent it.
func queueItem(item string, t *styles.Styles, width int) string {
	report, ok := message.ParseSubAgentReportPrompt(item)
	if !ok {
		return ansi.Truncate(t.Pills.QueueItemText.Render(singleLine(item)), width, "…")
	}
	name := chat.RenderWorkLabel(t, singleLine(report.Label), report.IsJob())
	const outcome = "  finished"
	return ansi.Truncate(ansi.Truncate(name, max(1, width-len(outcome)), "…")+t.Pills.HelpText.Render(outcome), width, "…")
}

// singleLine collapses runs of whitespace, newlines included, so a queued
// item takes exactly the one row the pills area reserves for it.
func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// pillsOpenHeight is the terminal height from which the lists start open.
const pillsOpenHeight = 40

// pillsState is what the user chose with ctrl+t. It holds for every session.
type pillsState int

const (
	pillsAuto pillsState = iota
	pillsOpened
	pillsClosed
)

// pillsExpanded reports whether the lists below the pills are open.
func (m *UI) pillsExpanded() bool {
	if m.pills == pillsAuto {
		return m.height >= pillsOpenHeight
	}
	return m.pills == pillsOpened
}

// pillPanel is the list below a pill, one item to a line.
type pillPanel struct {
	// total is how many items there are, and rows how many lines they get.
	total, rows int
	// done is how many of the first items are finished, and hidden first.
	done int
	list func(width int) string
}

// render cuts the list to its rows, the last saying how many are hidden.
func (p pillPanel) render(t *styles.Styles, width int) string {
	list := p.list(width)
	if p.rows >= p.total {
		return list
	}
	lines, shown := strings.Split(list, "\n"), p.rows-1
	start := min(p.done, p.total-shown)
	more := t.Pills.HelpText.Render(fmt.Sprintf("… %d more", p.total-shown))
	return strings.Join(append(slices.Clone(lines[start:start+shown]), ansi.Truncate(more, width, "…")), "\n")
}

// fitPanels shortens the longest lists until all fit in budget lines, with a
// blank one between them. Each keeps at least one.
func fitPanels(panels []pillPanel, budget int) {
	used := len(panels) - 1
	for i := range panels {
		panels[i].rows = panels[i].total
		used += panels[i].total
	}
	for ; used > budget; used-- {
		longest := 0
		for i := range panels {
			if panels[i].rows > panels[longest].rows {
				longest = i
			}
		}
		if panels[longest].rows <= 1 {
			return
		}
		panels[longest].rows--
	}
}

// pillPanels returns the panels that have content, in the order their pills
// show.
func (m *UI) pillPanels() []pillPanel {
	if !m.hasSession() {
		return nil
	}
	t := m.com.Styles
	todos, done := 0, 0
	if hasIncompleteTodos(m.session.Todos) {
		todos = len(m.session.Todos)
		for _, todo := range m.session.Todos {
			if todo.Status == session.TodoStatusCompleted {
				done++
			}
		}
	}
	panels := slices.DeleteFunc([]pillPanel{
		{total: todos, done: done, list: func(width int) string {
			return chat.FormatTodosList(t, m.session.Todos, m.todoIcon(), width)
		}},
		{total: len(m.interrupted), list: func(width int) string {
			return interruptedList(m.interrupted, m.mode == uiInputModePlan, t, width)
		}},
		// The queue is memoized: rendering must not wait on the workspace.
		{total: m.promptQueue.Shown(), list: func(width int) string {
			return queueList(m.promptQueue.Items(), t, width)
		}},
	}, func(p pillPanel) bool { return p.total == 0 })
	fitPanels(panels, m.height/4)
	return panels
}

// todoIcon marks the item in progress, spinning while the agent works on it.
func (m *UI) todoIcon() string {
	t := m.com.Styles
	if !m.todoIsSpinning {
		return t.Tool.TodoInProgressIcon.Render(styles.SpinnerIcon)
	}
	m.lastTodoSpinnerFrame = spinnerFrameIndex(m.animClock.clock())
	return t.Pills.TodoSpinner.Render(subAgentSpinnerFrames[m.lastTodoSpinnerFrame])
}

// togglePillsExpanded opens or closes the lists below the pills.
func (m *UI) togglePillsExpanded() {
	if len(m.pillPanels()) == 0 {
		return
	}
	if m.pillsExpanded() {
		m.pills = pillsClosed
	} else {
		m.pills = pillsOpened
	}
	m.updateLayoutAndSize()
	if m.chat.Follow() {
		m.chat.ScrollToBottom()
	}
}

// pillsAttachmentGap reports whether the open list needs a blank row above
// the attachments, which otherwise sit flush against it.
func (m *UI) pillsAttachmentGap() bool {
	return m.pillsExpanded() && m.hasAttachments()
}

// hasAttachments reports whether the editor holds any attachments.
func (m *UI) hasAttachments() bool {
	return m.attachments != nil && len(m.attachments.List()) > 0
}

// syncAttachmentsFocus hides the textarea cursor while the keyboard is on
// the attachment chips and brings it back when it leaves them. wasFocused
// is whether the chips had the keyboard before the change.
func (m *UI) syncAttachmentsFocus(wasFocused bool) tea.Cmd {
	switch focused := m.attachments.Focused(); {
	case focused == wasFocused:
		return nil
	case focused:
		m.textarea.Blur()
		return nil
	case m.focus == uiFocusEditor:
		return m.textarea.Focus()
	}
	return nil
}

// changeAttachments runs change and relays out if it moved the pills gap.
func (m *UI) changeAttachments(change func() bool) bool {
	hadGap := m.pillsAttachmentGap()
	changed := change()
	if m.pillsAttachmentGap() != hadGap {
		m.updateLayoutAndSize()
		m.invalidateFrames()
	}
	return changed
}

// pillsAreaHeight calculates the total height needed for the pills area.
func (m *UI) pillsAreaHeight() int {
	if !m.hasSession() {
		return 0
	}
	// Suppress pills when an inline editor (e.g. question form) is active
	// to avoid competing for screen space.
	if m.activeInline != nil {
		return 0
	}
	if m.compactionVisible() {
		return pillHeightWithBorder
	}
	panels := m.pillPanels()
	if len(panels) == 0 {
		return 0
	}

	pillsAreaHeight := pillHeightWithBorder
	if m.pillsExpanded() {
		// A blank row separates the lists.
		pillsAreaHeight += len(panels) - 1
		for _, panel := range panels {
			pillsAreaHeight += panel.rows
		}
		if m.pillsAttachmentGap() {
			pillsAreaHeight++
		}
	}
	return pillsAreaHeight
}

// todoSpinnerVisible reports whether the pills show a spinning in-progress
// todo or compaction, so the animation clock must keep ticking for it. Like the subagent
// spinner its frame is derived from the time (see spinnerFrameIndex). The
// pills stay visible behind dialogs, so an open dialog does not stop it.
func (m *UI) todoSpinnerVisible() bool {
	return m.state == uiChat &&
		m.hasSession() &&
		(m.compactionVisible() || m.todoIsSpinning && hasInProgressTodo(m.session.Todos)) &&
		m.activeInline == nil &&
		m.layout.pills.Dx() > 0
}

// renderPills renders the pills panel and stores it in m.pillsView.
func (m *UI) renderPills() {
	m.pillsView = ""
	if !m.hasSession() {
		return
	}
	// Suppress pills when an inline editor (e.g. question form) is active.
	if m.activeInline != nil {
		return
	}

	width := m.layout.pills.Dx()
	if width <= 0 {
		return
	}

	paddingLeft := 3
	contentWidth := max(width-paddingLeft, 0)
	t := m.com.Styles

	// A running compaction replaces the todos and the queue: until it
	// finishes neither can move, and the wait is what needs explaining.
	if m.compactionVisible() {
		m.lastTodoSpinnerFrame = spinnerFrameIndex(m.animClock.clock())
		spinner := t.Pills.TodoSpinner.Render(subAgentSpinnerFrames[m.lastTodoSpinnerFrame])
		m.pillsView = t.Pills.Area.MaxWidth(width).PaddingLeft(paddingLeft).Render(
			compactionPill(m.summarizingNote, spinner, t, contentWidth),
		)
		return
	}

	panels := m.pillPanels()
	if len(panels) == 0 {
		return
	}
	expanded := m.pillsExpanded()

	helpDesc := "open"
	if expanded {
		helpDesc = "close"
	}
	helpKey := t.Pills.HelpKey.Render(keyhint.Label("ctrl+t"))
	helpText := t.Pills.HelpText.Render(helpDesc)
	helpHint := lipgloss.JoinHorizontal(lipgloss.Center, helpKey, " ", helpText)

	queue := queuePill(m.promptQueue.Shown(), false, t)
	interrupted := interruptedPill(len(m.interrupted), false, t)
	todoRoom := 0
	if hasIncompleteTodos(m.session.Todos) {
		todoRoom = minTodoPillWidth
	}
	room := contentWidth - lipgloss.Width(queue) - lipgloss.Width(helpHint) - 1
	if room < lipgloss.Width(interrupted)+todoRoom {
		interrupted = interruptedPill(len(m.interrupted), true, t)
		queue = queuePill(m.promptQueue.Shown(), true, t)
		room = contentWidth - lipgloss.Width(queue) - lipgloss.Width(helpHint) - 1
	}
	todos := todoPill(m.session.Todos, m.todoIcon(), expanded, t, room-lipgloss.Width(interrupted))
	pills := slices.DeleteFunc([]string{todos, interrupted, queue}, func(pill string) bool { return pill == "" })

	var expandedList string
	if expanded {
		lists := make([]string, len(panels))
		for i, panel := range panels {
			lists[i] = panel.render(t, contentWidth)
		}
		expandedList = strings.Join(lists, "\n\n")
	}

	pillsRow := lipgloss.JoinHorizontal(lipgloss.Top, pills...)
	if lipgloss.Width(pillsRow)+1+lipgloss.Width(helpHint) <= contentWidth {
		pillsRow = lipgloss.JoinHorizontal(lipgloss.Center, pillsRow, " ", helpHint)
	}

	pillsArea := pillsRow
	if expandedList != "" {
		pillsArea = lipgloss.JoinVertical(lipgloss.Left, pillsRow, expandedList)
	}
	if m.pillsAttachmentGap() {
		pillsArea += "\n"
	}

	m.pillsView = t.Pills.Area.MaxWidth(width).PaddingLeft(paddingLeft).Render(pillsArea)
}
