package model

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/crush/internal/message"
	"github.com/charmbracelet/crush/internal/session"
	"github.com/charmbracelet/crush/internal/ui/attachments"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestQueueItemRendersSubagentReport(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	report := message.SubAgentReport{
		Label:  "nancy-roadrunner-recheck",
		Output: "Verification complete.\n\nFinal verdict below.",
	}
	got := ansi.Strip(queueList([]string{report.PromptText()}, u.com.Styles, 80))

	require.Equal(t, "Nancy roadrunner-recheck  finished", strings.TrimSpace(strings.TrimLeft(got, "•▶ ")))
}

func TestQueueItemKeepsMultilinePromptOnOneRow(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	got := ansi.Strip(queueList([]string{"first\nsecond", "third"}, u.com.Styles, 80))
	require.Equal(t, 2, strings.Count(got, "\n")+1)
	require.Contains(t, got, "first second")
}

func TestExpandedPillsLeaveRoomForAttachments(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.attachments = attachments.New(attachments.NewRenderer(u.com.Styles.Attachments), attachments.Keymap{})
	u.session = &session.Session{ID: "s1"}
	u.promptQueue.SetFetched([]string{"queued"})
	u.pills = pillsOpened

	u.updateLayoutAndSize()
	without := u.layout.pills.Dy()
	u.changeAttachments(func() bool {
		return u.attachments.Update(message.Attachment{FileName: "paste_1.txt", MimeType: "text/plain", Content: []byte("x")})
	})
	require.Equal(t, without+1, u.layout.pills.Dy(), "adding an attachment relays out")
	require.Equal(t, u.pillsAreaHeight(), strings.Count(u.pillsView, "\n")+1)

	u.pills = pillsClosed
	require.Equal(t, pillHeightWithBorder, u.pillsAreaHeight(), "a closed list needs no gap")
}

// A skill sent by itself has no text, and used to queue as an empty row.
func TestQueuedSkillShowsItsName(t *testing.T) {
	t.Parallel()
	label := message.QueuedLabel("", []message.Attachment{{FileName: "thermo-nuclear-code-review"}})
	require.Contains(t, ansi.Strip(queueList([]string{label}, newTestUI().com.Styles, 80)), "thermo-nuclear-code-review")
	require.Equal(t, "hi", message.QueuedLabel("hi", []message.Attachment{{FileName: "a.png"}}))
}

func TestOpenListsLeaveRoomForTheChat(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.width, u.height = 140, 40
	u.session = &session.Session{ID: "s1"}
	for i := range 15 {
		status := session.TodoStatusPending
		if i < 8 {
			status = session.TodoStatusCompleted
		} else if i == 8 {
			status = session.TodoStatusInProgress
		}
		u.session.Todos = append(u.session.Todos, session.Todo{Content: fmt.Sprintf("task %d.", i), Status: status})
	}
	u.setInterrupted(interruptedFixture())
	u.promptQueue.SetFetched(slices.Repeat([]string{"later"}, 10))
	u.updateLayoutAndSize()

	view := ansi.Strip(u.pillsView)
	require.LessOrEqual(t, u.pillsAreaHeight(), pillHeightWithBorder+10)
	require.Equal(t, u.pillsAreaHeight(), lipgloss.Height(u.pillsView))
	require.Greater(t, u.layout.main.Dy(), 10)
	require.Contains(t, view, "task 8.", "finished items are hidden first")
	require.NotContains(t, view, "task 0.")
	require.Contains(t, view, "more")
}

func TestNarrowPillsAreNotCut(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.session = &session.Session{ID: "s1", Todos: []session.Todo{{Content: "a", Status: session.TodoStatusPending}}}
	u.setInterrupted(interruptedFixture())
	u.promptQueue.SetFetched([]string{"later"})
	for _, width := range []int{40, 50, 60, 80} {
		u.layout.pills.Max.X = u.layout.pills.Min.X + width
		u.renderPills()
		top, _, _ := strings.Cut(ansi.Strip(u.pillsView), "\n")
		require.Equal(t, 3, strings.Count(top, "╮"), "width %d:\n%s", width, u.pillsView)
	}
}
