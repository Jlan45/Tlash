package tui

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/Jlan45/Tlash/internal/appsettings"
	"github.com/Jlan45/Tlash/internal/mihomoapi"
	"github.com/Jlan45/Tlash/internal/override"
	"github.com/Jlan45/Tlash/internal/profile"
	"github.com/Jlan45/Tlash/internal/selfupdate"
	"github.com/Jlan45/Tlash/internal/workspace"
)

func TestFormatBytes(t *testing.T) {
	cases := map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KB", 1536: "1.5 KB", 150 << 20: "150 MB", 3 << 30: "3.0 GB"}
	for in, want := range cases {
		if got := formatBytes(in); got != want {
			t.Errorf("formatBytes(%d) = %q, want %q", in, got, want)
		}
	}
}

func TestSparkline(t *testing.T) {
	if got := sparkline([]int64{0, 1, 2, 4, 8}, 5); got != " ▁▂▄█" {
		t.Errorf("sparkline = %q", got)
	}
	// Short history is right-aligned; long history keeps the newest samples.
	if got := sparkline([]int64{8}, 3); got != "  █" {
		t.Errorf("sparkline short = %q", got)
	}
	if got := sparkline([]int64{8, 8, 1, 1}, 2); got != "██" {
		t.Errorf("sparkline long = %q", got)
	}
}

func sampleProxies() map[string]mihomoapi.Proxy {
	hist := func(d int) []mihomoapi.DelayHistory { return []mihomoapi.DelayHistory{{Delay: d}} }
	return map[string]mihomoapi.Proxy{
		"GLOBAL": {Name: "GLOBAL", Type: "Selector", All: []string{"DIRECT", "B 组", "A 组", "hk", "jp", "us"}},
		"A 组":    {Name: "A 组", Type: "Selector", All: []string{"us", "hk", "jp", "sg"}, Now: "hk"},
		"B 组":    {Name: "B 组", Type: "URLTest", All: []string{"hk"}, Now: "hk"},
		"hidden": {Name: "hidden", Type: "Selector", All: []string{"hk"}, Hidden: true},
		"hk":     {Name: "hk", Type: "Shadowsocks", History: hist(120)},
		"jp":     {Name: "jp", Type: "Vmess", History: hist(0)},
		"us":     {Name: "us", Type: "Trojan", History: hist(40)},
		"sg":     {Name: "sg", Type: "Trojan"},
		"DIRECT": {Name: "DIRECT", Type: "Direct"},
	}
}

func TestOrderedGroupsFollowsGlobal(t *testing.T) {
	var names []string
	for _, g := range orderedGroups(sampleProxies(), false) {
		names = append(names, g.Name)
	}
	if got := strings.Join(names, ","); got != "B 组,A 组" {
		t.Errorf("groups = %s", got)
	}
	if n := len(orderedGroups(sampleProxies(), true)); n != 3 {
		t.Errorf("with GLOBAL: %d groups", n)
	}
}

func TestSortedMembers(t *testing.T) {
	ps := sampleProxies()
	g := ps["A 组"]
	check := func(sort proxySort, filter, want string) {
		t.Helper()
		if got := strings.Join(sortedMembers(g, ps, sort, filter), ","); got != want {
			t.Errorf("sort=%v filter=%q: %s, want %s", sort, filter, got, want)
		}
	}
	check(sortConfigOrder, "", "us,hk,jp,sg")
	check(sortByName, "", "hk,jp,sg,us")
	check(sortByDelay, "", "us,hk,jp,sg") // 40, 120, timeout, untested
	check(sortConfigOrder, "S", "us,sg")
}

func TestLogBufferTrims(t *testing.T) {
	b := newLogBuffer(100)
	for i := range 250 {
		b.add(logMsg{entry: mihomoapi.LogEntry{Type: "info", Payload: fmt.Sprint(i)}})
	}
	if len(b.entries) > 100 || b.entries[len(b.entries)-1].entry.Payload != "249" {
		t.Fatalf("len=%d last=%v", len(b.entries), b.entries[len(b.entries)-1])
	}
	b.add(logMsg{entry: mihomoapi.LogEntry{Type: "warning", Payload: "Dial ERROR"}})
	if got := b.matching("dial error"); len(got) != 1 {
		t.Fatalf("matching = %d", len(got))
	}
}

func TestFitBlockIsExact(t *testing.T) {
	out := fitBlock("香港节点很长很长很长\nb", 8, 3)
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		t.Fatalf("lines = %d", len(lines))
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w != 8 {
			t.Errorf("width %d for %q", w, l)
		}
	}
}

// assertFits checks the screen is exactly height lines, none wider than width.
func assertFits(t *testing.T, app *App, label string) {
	t.Helper()
	lines := strings.Split(app.render(), "\n")
	if len(lines) != app.height {
		t.Errorf("%s: %d lines, want %d", label, len(lines), app.height)
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > app.width {
			t.Errorf("%s: line width %d > %d: %q", label, w, app.width, ansi.Strip(l))
			return
		}
	}
}

// Every panel, tab, focus and screen mode must fit the terminal, popups included.
func TestLayoutFitsEverywhere(t *testing.T) {
	dir, err := os.MkdirTemp("", "tlr")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	for _, external := range []bool{false, true} {
		opts := Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}}
		if external {
			opts = Options{Client: mihomoapi.New(ep, ""), DelayTest: opts.DelayTest}
		}
		app := New(opts)
		app.sess.connected = true
		app.sess.core = coreState{known: true, installed: true, running: true, version: "v1.19.34", kind: "systemd"}
		app.sess.conns = []mihomoapi.Connection{{ID: "c1", Metadata: mihomoapi.ConnectionMetadata{Host: "一个很长很长的域名.example.com", DestinationPort: "443"}, Chains: []string{"香港 01", "🚀 节点选择"}}}
		app.broadcast(statusMsg{conns: app.sess.conns})
		app.broadcast(proxiesMsg{proxies: sampleProxies()})
		if !external {
			app.broadcast(profilesMsg{profiles: []profile.Profile{{
				ID: "a", Name: "一个名字非常非常非常非常长的机场订阅", Kind: profile.KindRemote, URL: "https://sub.example.com/x?token=1",
				Usage: &profile.Usage{Upload: 1 << 30, Download: 5 << 30, Total: 100 << 30, Expire: time.Now().Add(72 * time.Hour)},
			}}})
		}
		for _, size := range [][2]int{{40, 12}, {79, 24}, {100, 30}, {200, 60}} {
			app.Update(teaWindowSize(size[0], size[1]))
			for mode := range 3 {
				app.mode = screenMode(mode)
				for i, p := range app.panels {
					app.focus = i
					for tab := range p.tabs() {
						app.tabs[i] = tab
						for _, inMain := range []bool{false, true} {
							app.inMain = inMain
							assertFits(t, app, fmt.Sprintf("ext=%v %dx%d mode=%d %s/%s main=%v", external, size[0], size[1], mode, p.title(), p.tabs()[tab], inMain))
						}
					}
				}
			}
			app.mode, app.focus, app.inMain = modeNormal, 0, false
			app.help = true
			assertFits(t, app, fmt.Sprintf("help %dx%d", size[0], size[1]))
			app.help = false
			app.menu = &actionMenu{title: "菜单", items: app.contextActions()}
			assertFits(t, app, fmt.Sprintf("menu %dx%d", size[0], size[1]))
			app.menu = nil
			app.form = newInputForm("添加订阅", func([]string) tea.Cmd { return nil }).addText("订阅链接", "", "https://...", "需要 Clash 格式")
			assertFits(t, app, fmt.Sprintf("form %dx%d", size[0], size[1]))
			app.form = nil
		}
		app.Close()
	}
}

// Unfocused panels shrink so the focused one gets the room.
func TestSideHeightsFavorFocus(t *testing.T) {
	app := &App{panels: make([]panel, 7), focus: 2}
	hs := app.sideHeights(23, []int{2, 5, 20, 3, 40, 100, 8}, false)
	total := 0
	for _, h := range hs {
		total += h
	}
	if total != 23 || hs[2] < 5 {
		t.Errorf("heights = %v (total %d)", hs, total)
	}
	if hs := app.sideHeights(60, []int{2, 5, 20, 3, 40, 100, 8}, false); hs[0] != 4 || hs[1] != 5 {
		t.Errorf("roomy heights = %v", hs)
	}
}

// Terminals deliver pastes as one PasteMsg (bracketed paste), not as key presses.
func TestPasteReachesTextFields(t *testing.T) {
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))

	var got []string
	app.form = newInputForm("添加订阅", func(v []string) tea.Cmd { got = v; return nil }).
		addText("订阅链接", "", "", "").addText("名称", "", "", "")
	app.Update(tea.PasteMsg{Content: "https://sub.example.com/api?token=abc"})
	press(app, "tab")
	app.Update(tea.PasteMsg{Content: "机场A"})
	press(app, "enter")
	if len(got) != 2 || got[0] != "https://sub.example.com/api?token=abc" || got[1] != "机场A" {
		t.Fatalf("form values = %q", got)
	}

	// The side-list filter and the logs filter take pastes too.
	app.broadcast(proxiesMsg{proxies: sampleProxies()})
	press(app, "2", "/")
	app.Update(tea.PasteMsg{Content: "hk"})
	if v := app.cur().list().filter.value(); v != "hk" {
		t.Fatalf("list filter = %q", v)
	}
	press(app, "enter", "1", "]", "enter", "/")
	app.Update(tea.PasteMsg{Content: "dial"})
	if v := app.status.logs.filter.value(); v != "dial" {
		t.Fatalf("logs filter = %q", v)
	}
}

// Arrowing past a panel's ends moves into the neighbouring panel.
func TestSideCursorCrossesPanels(t *testing.T) {
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))
	app.broadcast(proxiesMsg{proxies: sampleProxies()}) // 2 visible groups
	title := func() string { return app.cur().title() }

	press(app, "down") // status is one item: straight into 代理组
	if title() != "代理组" || app.cur().list().cursor != 0 {
		t.Fatalf("after down from status: %s cursor %d", title(), app.cur().list().cursor)
	}
	press(app, "down")
	if title() != "代理组" || app.cur().list().cursor != 1 {
		t.Fatalf("second down should stay in groups: %s cursor %d", title(), app.cur().list().cursor)
	}
	press(app, "down") // past the last group
	if title() != "连接" {
		t.Fatalf("down past last group: %s", title())
	}
	press(app, "up") // empty list: back up to the groups' last row
	if title() != "代理组" || app.cur().list().cursor != 1 {
		t.Fatalf("up into groups: %s cursor %d", title(), app.cur().list().cursor)
	}
	press(app, "k", "k")
	if title() != "状态" {
		t.Fatalf("up past first group: %s", title())
	}
	press(app, "up") // top panel: stays put
	if title() != "状态" {
		t.Fatalf("up at top moved to %s", title())
	}
	press(app, "5", "j") // bottom panel (设置, external mode has one category): stays put
	if title() != "设置" {
		t.Fatalf("down at bottom moved to %s", title())
	}
}

// The rate box stays at the bottom-left whatever is focused.
func TestRateBoxPinnedBottomLeft(t *testing.T) {
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.sess.connected = true
	for _, v := range []int64{0, 1 << 20, 3 << 20, 8 << 20} {
		app.sess.recordTraffic(mihomoapi.Traffic{Down: v, Up: v / 8})
	}
	for _, h := range []int{30, 16, 12} {
		app.Update(teaWindowSize(120, h))
		for _, focus := range []string{"1", "2", "5"} {
			press(app, focus)
			lines := strings.Split(screen(app), "\n")
			for i := range lines {
				lines[i] = ansi.Truncate(lines[i], app.sideW, "") // left column only
			}
			// Bottom border of the rate box sits right above the status bar.
			bottom := lines[len(lines)-2]
			box := strings.Join(lines[max(len(lines)-6, 0):len(lines)-1], "\n")
			if h >= 14 && (!strings.HasPrefix(bottom, "╰") || !strings.Contains(box, "速率") || !strings.Contains(box, "8.0 MB/s")) {
				t.Fatalf("h=%d focus=%s: rate box missing:\n%s", h, focus, strings.Join(lines, "\n"))
			}
			if h < 14 && strings.Contains(box, "速率") {
				t.Fatalf("h=%d: rate box should be hidden on very short terminals", h)
			}
		}
	}
	// Main-panel fullscreen hides it.
	app.Update(teaWindowSize(120, 30))
	app.mode, app.inMain = modeFull, true
	if strings.Contains(screen(app), "速率") {
		t.Fatal("rate box shown in main fullscreen")
	}
}

// Inside the main panel ←/→ move across tabs and ← from tab 0 returns to the side list.
func TestMainArrowsSwitchTabs(t *testing.T) {
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))
	press(app, "enter") // status panel: 概览 / 日志
	tab := func() int { return app.tabs[app.focus] }
	press(app, "right")
	if !app.inMain || tab() != 1 {
		t.Fatalf("right: inMain=%v tab=%d", app.inMain, tab())
	}
	press(app, "l") // stays on last tab
	if tab() != 1 || !app.inMain {
		t.Fatalf("l at last tab should stay on 1, got inMain=%v tab=%d", app.inMain, tab())
	}
	press(app, "left")
	if tab() != 0 || !app.inMain {
		t.Fatalf("left from tab 1: inMain=%v tab=%d", app.inMain, tab())
	}
	press(app, "left") // from tab 0 returns to side list
	if app.inMain {
		t.Fatal("left from tab 0 should return to the side list")
	}
	press(app, "left") // on the side, ← does nothing
	if app.inMain || app.cur().title() != "状态" {
		t.Fatalf("side left: inMain=%v panel=%s", app.inMain, app.cur().title())
	}
	press(app, "right") // on the side, → enters the main panel
	if !app.inMain || app.cur().title() != "状态" {
		t.Fatalf("side right: inMain=%v panel=%s", app.inMain, app.cur().title())
	}
	press(app, "esc", "tab")
	if app.cur().title() != "代理组" {
		t.Fatalf("tab went to %s", app.cur().title())
	}
}

func TestExitProxyFallsBack(t *testing.T) {
	for _, c := range []struct {
		cfg  mihomoapi.Config
		want string
	}{
		{mihomoapi.Config{MixedPort: 7890, Port: 8080}, "http://127.0.0.1:7890"},
		{mihomoapi.Config{Port: 8080, SocksPort: 1080}, "http://127.0.0.1:8080"},
		{mihomoapi.Config{SocksPort: 1080}, "socks5://127.0.0.1:1080"},
	} {
		u, err := exitProxy(c.cfg)
		if err != nil || u.String() != c.want {
			t.Errorf("exitProxy(%+v) = %v, %v; want %s", c.cfg, u, err, c.want)
		}
	}
	if _, err := exitProxy(mihomoapi.Config{}); err == nil {
		t.Error("want error when no inbound port is open")
	}
}

func TestFlagsRenderAsLetters(t *testing.T) {
	if got := flagsToText("赔钱机场-🇸🇬新加坡02 🇭🇰"); got != "赔钱机场-SG新加坡02 HK" {
		t.Errorf("flagsToText = %q", got)
	}
	// Same cell width, so layouts computed on the original names still line up.
	if a, b := ansi.StringWidth("🇸🇬新加坡"), ansi.StringWidth("SG新加坡"); a != b {
		t.Errorf("width changed: %d vs %d", a, b)
	}

	// Node names reach mihomo untouched; only the screen is rewritten.
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))
	app.sess.connected = true
	app.broadcast(proxiesMsg{proxies: map[string]mihomoapi.Proxy{
		"GLOBAL":  {Name: "GLOBAL", Type: "Selector", All: []string{"选择"}},
		"选择":      {Name: "选择", Type: "Selector", All: []string{"🇸🇬新加坡02"}, Now: "🇸🇬新加坡02"},
		"🇸🇬新加坡02": {Name: "🇸🇬新加坡02", Type: "Vless"},
	}})
	press(app, "2")
	out := screen(app)
	if !strings.Contains(out, "SG新加坡02") || strings.ContainsRune(out, 0x1F1F8) {
		t.Fatalf("flag not converted:\n%s", out)
	}
	if _, node, _ := app.panels[1].(*groupsPanel).currentNode(); node != "🇸🇬新加坡02" {
		t.Fatalf("underlying node name changed: %q", node)
	}
}

// Panel actions must not shadow the shell's navigation keys, or they silently never run
// (or navigation breaks), e.g. "g" is "jump to first row" on the side list.
func TestActionKeysDontClashWithNavigation(t *testing.T) {
	sideReserved := map[string]bool{}
	for _, k := range []string{"up", "down", "j", "k", "g", "G", "home", "end", "pgup", "pgdown", "ctrl+u", "ctrl+d",
		"enter", "esc", "/", "tab", "shift+tab", "left", "right", "h", "l", "q", "?", "x", "+", "_", "[", "]",
		"0", "1", "2", "3", "4", "5", "6", "7", "8", "9"} {
		sideReserved[k] = true
	}
	mainReserved := map[string]bool{"esc": true, "tab": true, "left": true, "right": true, "h": true, "l": true,
		"q": true, "?": true, "x": true, "+": true, "_": true, "[": true, "]": true}

	dir, _ := os.MkdirTemp("", "tlk")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.sess.connected = true
	app.broadcast(proxiesMsg{proxies: sampleProxies()})
	app.broadcast(profilesMsg{profiles: []profile.Profile{{ID: "a", Name: "a", Kind: profile.KindRemote}}})
	app.broadcast(overridesMsg{items: []override.Override{{ID: "o", Name: "o"}}})
	app.broadcast(statusMsg{conns: []mihomoapi.Connection{{ID: "c"}}})
	app.broadcast(rulesMsg{rules: []mihomoapi.Rule{{Type: "Match"}}})

	check := func(where string, acts []action, reserved map[string]bool) {
		seen := map[string]bool{}
		for _, a := range acts {
			if reserved[a.key] {
				t.Errorf("%s: action %q (%s) uses a navigation key", where, a.key, a.desc)
			}
			if seen[a.key] {
				t.Errorf("%s: key %q bound twice", where, a.key)
			}
			seen[a.key] = true
		}
	}
	for _, p := range app.panels {
		if sp, ok := p.(*settingsPanel); ok {
			for i, c := range sp.categories {
				sp.ls.cursor = i
				check("设置/"+c.name, sp.actions(), sideReserved)
				check("设置/"+c.name+"（主面板）", sp.mainActions(0), mainReserved)
			}
			continue
		}
		check(p.title(), p.actions(), sideReserved)
		for tab, name := range p.tabs() {
			// Main-panel actions may deliberately override a side action (t tests the node, not the group).
			check(p.title()+"/"+name+"（主面板）", p.mainActions(tab), mainReserved)
		}
	}
}

func TestTrafficChart(t *testing.T) {
	var down, up []int64
	for i := range 60 {
		down = append(down, int64(i%20)<<18)
		up = append(up, int64(i%7)<<16)
	}
	lines := trafficChart(down, up, 70, 6)
	if len(lines) != 6 {
		t.Fatalf("rows = %d", len(lines))
	}
	for _, l := range lines {
		if w := ansi.StringWidth(l); w > 70 {
			t.Errorf("width %d > 70", w)
		}
	}
	plain := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(plain, "4.8 MB/s") || !strings.Contains(plain, "█") || !strings.Contains(ansi.Strip(lines[5]), "0 │") {
		t.Errorf("chart:\n%s", plain)
	}
	// No data: just the axis, no panic.
	if l := trafficChart(nil, nil, 30, 3); len(l) != 3 {
		t.Fatal("empty chart")
	}
}

func manyNodes(n int) map[string]mihomoapi.Proxy {
	ps := map[string]mihomoapi.Proxy{}
	var names []string
	for i := range n {
		name := fmt.Sprintf("HK 香港 %02d", i+1)
		names = append(names, name)
		ps[name] = mihomoapi.Proxy{Name: name, Type: "Vless", History: []mihomoapi.DelayHistory{{Delay: 40 + i*13%500}}}
	}
	ps["选择"] = mihomoapi.Proxy{Name: "选择", Type: "Selector", All: names, Now: names[0]}
	ps["GLOBAL"] = mihomoapi.Proxy{Name: "GLOBAL", Type: "Selector", All: []string{"选择"}}
	return ps
}

func TestNodeGrid(t *testing.T) {
	ep, _ := mihomoapi.ParseEndpoint("127.0.0.1:1")
	app := New(Options{Client: mihomoapi.New(ep, ""), DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))
	app.broadcast(proxiesMsg{proxies: manyNodes(120)})
	press(app, "2", "enter")
	gp := app.cur().(*groupsPanel)
	out := screen(app)
	// Several nodes share a line.
	multi := false
	for _, l := range strings.Split(out, "\n") {
		if strings.Count(l, "香港") >= 2 {
			multi = true
		}
	}
	if !multi || !strings.Contains(out, "第 1/") {
		t.Fatalf("not a paged grid:\n%s", out)
	}
	if strings.Count(out, "t ") > 0 && strings.Contains(out, "整组测速") {
		t.Errorf("shadowed side action still hinted:\n%s", out)
	}
	press(app, "down")
	if gp.nodes.cursor != 1 {
		t.Fatalf("down: cursor %d", gp.nodes.cursor)
	}
	press(app, "right") // move right one column in the grid
	if gp.nodes.cursor != 1+gp.gridRows {
		t.Fatalf("right in grid: cursor %d, rows %d", gp.nodes.cursor, gp.gridRows)
	}
	press(app, "left") // move left back to column 0
	if gp.nodes.cursor != 1 {
		t.Fatalf("left in grid: cursor %d", gp.nodes.cursor)
	}
	press(app, "left") // at column 0: exits to left side panel
	if app.inMain {
		t.Fatal("left at column 0 should exit to side panel")
	}
	press(app, "right") // re-enter main panel
	if !app.inMain {
		t.Fatal("right should re-enter main panel")
	}
	press(app, "pgdown") // one column down the list
	if gp.nodes.cursor != 1+gp.gridRows {
		t.Fatalf("pgdown: cursor %d, rows %d", gp.nodes.cursor, gp.gridRows)
	}
	press(app, "G")
	if out = screen(app); !strings.Contains(out, "HK 香港 120") {
		t.Fatalf("last page lacks the last node:\n%s", out)
	}
	assertFits(t, app, "grid")
}

func TestGroupsDoNotAutoDelayTest(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tla")
	defer os.RemoveAll(dir)
	ws, _ := workspace.Open(dir)
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))
	app.broadcast(proxiesMsg{proxies: manyNodes(3)})
	gp := app.panels[2].(*groupsPanel)
	press(app, panelKey(t, app, "代理组"))
	for range 10 {
		app.broadcast(statusMsg{})
	}
	if gp.testing["选择"] {
		t.Fatal("proxy group was auto delay-tested on display")
	}
}

func TestProfilesAddRowAndFormArrowsEnter(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tlp")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))

	// Focus 订阅: empty list still shows dedicated "+ 添加订阅" and "+ 导入本地配置" rows.
	press(app, panelKey(t, app, "订阅"))
	out := screen(app)
	if !strings.Contains(out, "+ 添加订阅") || !strings.Contains(out, "+ 导入本地配置") {
		t.Fatalf("profiles panel missing add rows:\n%s", out)
	}
	// Enter on "+ 添加订阅" opens the popup form directly.
	press(app, "enter")
	if app.form == nil || app.form.title != "添加订阅" {
		t.Fatalf("enter on + 添加订阅 did not open form: %+v", app.form)
	}
	// Up/down switch fields, and enter submits immediately from any field.
	var submitted []string
	app.form.onSubmit = func(v []string) tea.Cmd { submitted = v; return nil }
	app.Update(tea.PasteMsg{Content: "https://example.com/sub"})
	press(app, "down")
	app.Update(tea.PasteMsg{Content: "测试订阅"})
	press(app, "up")
	press(app, "enter")
	if app.form != nil {
		t.Fatal("enter did not submit and close form")
	}
	if len(submitted) < 2 || submitted[0] != "https://example.com/sub" || submitted[1] != "测试订阅" {
		t.Fatalf("submitted = %q", submitted)
	}
}

func TestSettingsEnterAndLeftReturn(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tls")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(130, 40))

	sp := app.panels[len(app.panels)-1].(*settingsPanel)
	hasAction := func(cat, key string) bool {
		prev := sp.ls.cursor
		defer func() { sp.ls.cursor = prev }()
		for i, c := range sp.categories {
			if c.name == cat {
				sp.ls.cursor = i
				for _, a := range sp.actions() {
					if a.key == key {
						return true
					}
				}
				return false
			}
		}
		t.Fatalf("missing category %q", cat)
		return false
	}

	for _, removed := range [][2]string{
		{"内核", "c"}, {"内核", "M"}, {"内核", "A"},
		{"TUN", "t"}, {"TUN", "a"},
		{"DNS", "T"}, {"嗅探", "T"},
		{"资源", "m"}, {"资源", "w"},
		{"定时任务", "t"}, {"定时任务", "v"},
	} {
		if hasAction(removed[0], removed[1]) {
			t.Errorf("%s still binds removed key %q", removed[0], removed[1])
		}
	}

	// 内核: enter switches 更新通道 and 存放位置; ← returns to side list without mutating.
	press(app, panelKey(t, app, "设置"), "right", "down", "down", "down") // cursor on 更新通道
	press(app, "enter")
	if got := ws.Settings().Core.Channel; got != appsettings.ChannelAlpha {
		t.Fatalf("channel after enter = %s, want alpha", got)
	}
	press(app, "enter")
	if got := ws.Settings().Core.Channel; got != appsettings.ChannelStable {
		t.Fatalf("channel after 2nd enter = %s, want stable", got)
	}
	press(app, "left") // returns to side list, must not mutate channel
	if app.inMain || ws.Settings().Core.Channel != appsettings.ChannelStable {
		t.Fatalf("left in settings: inMain=%v channel=%s", app.inMain, ws.Settings().Core.Channel)
	}
	press(app, "right", "down", "enter") // 下载镜像: enter opens form
	if app.form == nil {
		t.Fatal("enter did not open mirror form")
	}
	press(app, "esc", "down", "enter") // 存放位置
	if got := ws.Settings().Core.Location; got != appsettings.CoreCompressed {
		t.Fatalf("core location after enter = %q", got)
	}

	// 接管: enter toggles bool and cycles enum.
	press(app, "left", "down", "right")
	press(app, "down", "enter") // 允许局域网: default false -> true
	if v := ws.Settings().Managed.AllowLan; v == nil || !*v {
		t.Fatalf("AllowLan after enter = %v", v)
	}
	press(app, "down", "down", "down", "enter") // 日志级别: info -> warning
	if v := ws.Settings().Managed.LogLevel; v == nil || *v != "warning" {
		t.Fatalf("LogLevel after enter = %v", v)
	}

	// DNS: enter on 状态 turns takeover on, editing a DNS list row must not panic,
	// and second enter on 状态 asks confirm; ←/→ + enter selects button.
	press(app, "left", "down", "down", "right", "enter") // TUN -> DNS, right, enter
	if ws.Settings().Managed.DNS == nil {
		t.Fatal("DNS takeover not enabled by enter")
	}
	press(app, "down", "down", "down", "down", "down", "down", "enter") // 默认 DNS
	if app.form == nil || app.form.title != "默认 DNS" {
		t.Fatalf("expected 默认 DNS form, got %+v", app.form)
	}
	app.form.fields[0].input.SetValue("223.5.5.5, 114.114.114.114")
	press(app, "enter")
	if got := strings.Join(ws.Settings().Managed.DNS.DefaultNameserver, ","); got != "223.5.5.5,114.114.114.114" {
		t.Fatalf("DefaultNameserver after edit = %q", got)
	}
	press(app, "g", "enter") // back to 状态, enter asks confirm
	if app.confirm == nil {
		t.Fatal("handing back DNS did not ask confirmation")
	}
	press(app, "right", "enter") // select 取消 and confirm
	if ws.Settings().Managed.DNS == nil {
		t.Fatal("selecting 取消 should keep DNS takeover")
	}
	press(app, "enter", "enter") // default 确认 and confirm
	if ws.Settings().Managed.DNS != nil {
		t.Fatal("confirming did not hand back DNS")
	}

	// 资源: enter toggles 资源下载.
	_ = ws.UpdateSettings(func(s *appsettings.Settings) { s.Mirror = "https://ghfast.top/" })
	press(app, "left", "down", "down", "right", "down", "enter") // 资源 -> 资源下载
	if got := ws.Settings().Managed.ResourceMirror; got != "https://ghfast.top/" {
		t.Fatalf("ResourceMirror after enter = %q", got)
	}

	// Web 面板: enabling Web UI automatically turns on HTTP controller (0.0.0.0:9090).
	press(app, "left", "down", "right", "down", "enter") // Web 面板 -> Web UI 面板: "" -> zashboard
	if got := ws.Settings().Managed.Dashboard; got != "zashboard" {
		t.Fatalf("Dashboard after enter = %q", got)
	}
	if got := ws.Settings().Managed.ExternalController; got != "0.0.0.0:9090" {
		t.Fatalf("ExternalController not auto-enabled: %q", got)
	}
	// Editing HTTP 控制接口 accepts bare port "9091" and normalizes to "0.0.0.0:9091".
	press(app, "up", "enter")
	if app.form == nil || app.form.title != "HTTP 控制接口" {
		t.Fatalf("expected HTTP 控制接口 form, got %+v", app.form)
	}
	app.form.fields[0].input.SetValue("9091")
	press(app, "enter")
	if got := ws.Settings().Managed.ExternalController; got != "0.0.0.0:9091" {
		t.Fatalf("ExternalController after 9091 = %q", got)
	}
	if out := screen(app); !strings.Contains(out, "http://0.0.0.0:9091") || !strings.Contains(out, "API 密钥") {
		t.Fatalf("Web 面板 screen missing controller or secret:\n%s", out)
	}
}

func TestTunSettingsFilterAndStatusOverview(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tltun")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(130, 40))

	sp := app.panels[len(app.panels)-1].(*settingsPanel)
	sp.state.gateway.checks = []workspace.GatewayCheck{
		{Name: "root 权限", Level: workspace.CheckOK},
		{Name: "DNS 监听 0.0.0.0:53", Level: workspace.CheckFail, GatewayOnly: true},
	}

	// Focus 设置 → TUN.
	press(app, panelKey(t, app, "设置"), "down", "down")
	hasLabel := func(label string) bool {
		for _, it := range sp.gatewayItems() {
			if it.label == label {
				return true
			}
		}
		return false
	}
	hasCheck := func(name string) bool {
		for _, it := range sp.gatewayItems() {
			if strings.Contains(it.value, name) {
				return true
			}
		}
		return false
	}

	// 关闭 and 仅本机 hide gateway-only rows, checks, and the 'a' action.
	for _, g := range []appsettings.Gateway{
		{Enabled: false},
		{Enabled: true, LocalOnly: true},
	} {
		_ = ws.UpdateSettings(func(s *appsettings.Settings) { s.Gateway = g })
		if hasLabel("代理范围") || hasLabel("DNS 监听") {
			t.Fatalf("mode %s showed gateway-only rows", g.Mode())
		}
		if !hasCheck("root 权限") || hasCheck("DNS 监听 0.0.0.0:53") {
			t.Fatalf("mode %s wrong preflight check filter", g.Mode())
		}
		if len(sp.actions()) != 0 {
			t.Fatalf("mode %s should have no side actions, got %+v", g.Mode(), sp.actions())
		}
	}

	// Gateway mode shows them all.
	_ = ws.UpdateSettings(func(s *appsettings.Settings) { s.Gateway = appsettings.Gateway{Enabled: true} })
	if !hasLabel("代理范围") || !hasLabel("DNS 监听") || !hasCheck("DNS 监听 0.0.0.0:53") {
		t.Fatal("gateway mode missing gateway rows or checks")
	}
	if len(sp.actions()) != 1 || sp.actions()[0].key != "a" {
		t.Fatalf("gateway actions = %+v", sp.actions())
	}

	// Status panel overview shows current TUN mode.
	app.sess.connected = true
	press(app, "1")
	if out := screen(app); !strings.Contains(out, "TUN") || !strings.Contains(out, "本机 + 局域网（网关）") {
		t.Fatalf("overview missing gateway TUN mode:\n%s", out)
	}
	_ = ws.UpdateSettings(func(s *appsettings.Settings) { s.Gateway = appsettings.Gateway{Enabled: true, LocalOnly: true} })
	if out := screen(app); !strings.Contains(out, "仅本机") {
		t.Fatalf("overview missing local TUN mode:\n%s", out)
	}
	_ = ws.UpdateSettings(func(s *appsettings.Settings) { s.Gateway = appsettings.Gateway{} })
	if out := screen(app); !strings.Contains(out, "关闭（7 设置 → TUN）") {
		t.Fatalf("overview missing off TUN mode:\n%s", out)
	}
}

func TestSettingsBusyGuardPreventsConcurrentReload(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tlbusy")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))

	app.sess.busy["core-config"] = "应用设置"
	press(app, panelKey(t, app, "设置"), "down", "enter", "down") // 接管 → 允许局域网
	_, cmd := app.Update(key("enter"))
	if v := ws.Settings().Managed.AllowLan; v == nil || *v {
		t.Fatalf("AllowLan mutated while core-config busy: %v", v)
	}
	if cmd == nil {
		t.Fatal("expected busy notification command")
	}
	nm, ok := cmd().(notifyMsg)
	if !ok || !strings.Contains(nm.text, "请稍候") {
		t.Fatalf("expected busy toast, got %#v", nm)
	}
}

func TestSelfUpdateInSettings(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `[{"tag_name":"v9.9.9","published_at":"2026-12-01T00:00:00Z"}]`)
	}))
	defer srv.Close()

	dir, _ := os.MkdirTemp("", "tlself")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(130, 40))

	sp := app.panels[len(app.panels)-1].(*settingsPanel)
	sp.newUpdater = func(mirror string) *selfupdate.Updater {
		return &selfupdate.Updater{Mirror: mirror, APIBase: srv.URL, DownloadBase: srv.URL, HTTP: srv.Client()}
	}

	// Navigate to 设置 → Tlash 更新 (last category).
	press(app, panelKey(t, app, "设置"), "G")
	if got := sp.category().name; got != "Tlash 更新" {
		t.Fatalf("last category = %q, want Tlash 更新", got)
	}
	// Enter main panel and press enter on 当前版本 -> checks latest and shows confirm popup.
	press(app, "right", "enter")
	if app.confirm == nil || !strings.Contains(app.confirm.prompt, "v9.9.9") {
		t.Fatalf("expected self-update confirm for v9.9.9, got %+v", app.confirm)
	}
	// Cancel confirm via → + enter.
	press(app, "right", "enter")
	if app.confirm != nil {
		t.Fatal("confirm did not close")
	}
	// Move to 指定版本升级 and press enter -> opens version form.
	press(app, "down", "down", "enter")
	if app.form == nil || app.form.title != "指定版本升级 Tlash" {
		t.Fatalf("expected version input form, got %+v", app.form)
	}
}

func TestURLTestSelectPinsEvenWhenAlreadyCurrent(t *testing.T) {
	var selected, unfixed bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/proxies/"):
			selected = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/proxies/"):
			unfixed = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && r.URL.Path == "/proxies":
			fixed := ""
			if selected && !unfixed {
				fixed = "hk"
			}
			fmt.Fprintf(w, `{"proxies":{"GLOBAL":{"name":"GLOBAL","type":"Selector","all":["自动"]},"自动":{"name":"自动","type":"URLTest","all":["hk","jp"],"now":"hk","fixed":%q},"hk":{"name":"hk","type":"Shadowsocks"},"jp":{"name":"jp","type":"Shadowsocks"}}}`, fixed)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	dir, _ := os.MkdirTemp("", "tlpin")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	ep, _ := mihomoapi.ParseEndpoint(srv.URL)
	app := New(Options{Client: mihomoapi.New(ep, ""), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))

	// Focus 代理组 and enter 节点 tab: "hk" is already Now, but Fixed is "".
	press(app, panelKey(t, app, "代理组"), "right", "enter")
	if !selected {
		t.Fatal("enter on URLTest current node did not call SelectProxy to pin it")
	}
	if got := ws.Settings().PinnedProxies["自动"]; got != "hk" {
		t.Fatalf("PinnedProxies[自动] = %q, want hk", got)
	}
	// Unfix clears both mihomo and persisted pin.
	press(app, "u")
	if !unfixed {
		t.Fatal("u did not call UnfixProxy")
	}
	if got := ws.Settings().PinnedProxies["自动"]; got != "" {
		t.Fatalf("PinnedProxies[自动] after unfix = %q, want empty", got)
	}
}

func TestAllManagedDNSAndSnifferRowsEditWithoutPanic(t *testing.T) {
	dir, _ := os.MkdirTemp("", "tlrows")
	defer os.RemoveAll(dir)
	ws, err := workspace.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = ws.UpdateSettings(func(s *appsettings.Settings) {
		s.Managed.DNS = appsettings.DefaultDNS()
		s.Managed.Sniffer = appsettings.DefaultSniffer()
	})
	app := New(Options{Client: ws.Client(), Workspace: ws, DelayTest: mihomoapi.DelayTest{URL: "http://x", Timeout: time.Second}})
	defer app.Close()
	app.Update(teaWindowSize(120, 30))

	for _, group := range [][]managedRow{managedRows, dnsRows, snifferRows} {
		for _, r := range group {
			if r.isBool || r.options != nil {
				run(app, stepManaged(app.sess, r, 1))
				continue
			}
			run(app, editManaged(app.sess, r))
			if app.form == nil {
				t.Fatalf("row %q did not open form", r.label)
			}
			press(app, "enter") // submits current value through probe + applyManaged
			if app.form != nil {
				t.Fatalf("row %q form did not close on enter", r.label)
			}
		}
	}
}
