package tui

import (
	"context"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/Jlan45/Tlash/internal/mihomoapi"
	"github.com/Jlan45/Tlash/internal/workspace"
)

const trafficHistoryLen = 240

var statusPollInterval = time.Second

// session is the core state every page reads; only the app model mutates it.
type session struct {
	client    *mihomoapi.Client
	delayTest mihomoapi.DelayTest
	// ws is nil when attached to an external core via --controller.
	ws   *workspace.Workspace
	core coreState
	// busy maps a job key to its status-bar text while it runs.
	busy map[string]string
	// jobs tracks in-flight background jobs so exiting waits for saves/restarts to finish.
	jobs sync.WaitGroup
	// activePanel is the title of the focused panel.
	activePanel string

	connected bool
	lastErr   error
	version   mihomoapi.Version
	config    mihomoapi.Config
	connCount int
	// conns is the latest connections snapshot (refreshed with status) and when it was taken.
	conns   []mihomoapi.Connection
	connsAt time.Time

	traffic     mihomoapi.Traffic
	memory      int64
	upHistory   []int64
	downHistory []int64
}

func (s *session) recordTraffic(t mihomoapi.Traffic) {
	s.traffic = t
	s.upHistory = appendCapped(s.upHistory, t.Up, trafficHistoryLen)
	s.downHistory = appendCapped(s.downHistory, t.Down, trafficHistoryLen)
}

func appendCapped(xs []int64, v int64, limit int) []int64 {
	xs = append(xs, v)
	if len(xs) > limit {
		xs = xs[len(xs)-limit:]
	}
	return xs
}

type statusMsg struct {
	version mihomoapi.Version
	config  mihomoapi.Config
	conns   []mihomoapi.Connection
	at      time.Time
	err     error
}

func (s *session) applyStatus(msg statusMsg) {
	s.lastErr = msg.err
	s.connected = msg.err == nil
	if msg.err != nil {
		return
	}
	s.version, s.config = msg.version, msg.config
	s.conns, s.connsAt, s.connCount = msg.conns, msg.at, len(msg.conns)
}

type statusTickMsg struct{}

func statusTick() tea.Cmd {
	return tea.Tick(statusPollInterval, func(time.Time) tea.Msg { return statusTickMsg{} })
}

func fetchStatus(c *mihomoapi.Client) tea.Cmd {
	return func() tea.Msg {
		ctx := context.Background()
		v, err := c.Version(ctx)
		if err != nil {
			return statusMsg{err: err}
		}
		cfg, err := c.Config(ctx)
		if err != nil {
			return statusMsg{err: err}
		}
		msg := statusMsg{version: v, config: cfg, at: time.Now()}
		if snap, err := c.Connections(ctx); err == nil {
			msg.conns = snap.Connections
		}
		return msg
	}
}

// notifyMsg shows a transient message in the status bar.
type notifyMsg struct {
	text  string
	isErr bool
}

func notify(text string) tea.Cmd { return func() tea.Msg { return notifyMsg{text: text} } }

func notifyErr(prefix string, err error) tea.Cmd {
	return func() tea.Msg { return notifyMsg{text: prefix + ": " + err.Error(), isErr: true} }
}

// confirmMsg asks the user to confirm. onYes runs in Update (so it may touch session state)
// only after confirmation.
type confirmMsg struct {
	prompt string
	onYes  func() tea.Cmd
	// onNo, if set, runs when the user declines (n / esc / selecting 取消).
	onNo func() tea.Cmd
	// cursor: 0 = 确认, 1 = 取消.
	cursor int
}

// askChoice is askConfirm with an action for "no" too.
func askChoice(prompt string, onYes, onNo func() tea.Cmd) tea.Cmd {
	return func() tea.Msg { return confirmMsg{prompt: prompt, onYes: onYes, onNo: onNo} }
}

// openMenuMsg shows an action menu popup.
type openMenuMsg struct{ menu *actionMenu }

func showMenu(title string, items []action) tea.Cmd {
	return func() tea.Msg { return openMenuMsg{menu: &actionMenu{title: title, items: items}} }
}

func askConfirm(prompt string, onYes func() tea.Cmd) tea.Cmd {
	return func() tea.Msg { return confirmMsg{prompt: prompt, onYes: onYes} }
}

// apiCall runs fn in the background and reports failure (or okText on success) in the status bar.
func apiCall(errPrefix, okText string, fn func(ctx context.Context) error, then ...tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		if err := fn(context.Background()); err != nil {
			return notifyMsg{text: errPrefix + ": " + err.Error(), isErr: true}
		}
		cmds := append([]tea.Cmd{}, then...)
		if okText != "" {
			cmds = append(cmds, notify(okText))
		}
		return tea.BatchMsg(cmds)
	}
}
