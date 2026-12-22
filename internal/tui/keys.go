package tui

import "github.com/charmbracelet/bubbles/key"

type keyMap struct {
	Up, Down, Top, Bottom, Quick       key.Binding
	Switch, Add, Save, Label, Forget   key.Binding
	Filter, Refresh, Help, Quit, Clear key.Binding

	Usage  key.Binding
	narrow bool // short help shows only the essentials
}

func newKeys() keyMap {
	b := func(help, desc string, keys ...string) key.Binding {
		return key.NewBinding(key.WithKeys(keys...), key.WithHelp(help, desc))
	}
	return keyMap{
		Up:      b("↑/k", "up", "up", "k"),
		Down:    b("↓/j", "down", "down", "j"),
		Top:     b("g", "first", "g", "home"),
		Bottom:  b("G", "last", "G", "end"),
		Quick:   b("1-9", "switch to #", "1", "2", "3", "4", "5", "6", "7", "8", "9"),
		Switch:  b("enter", "switch", "enter"),
		Add:     b("n", "add account", "n"),
		Save:    b("s", "save current", "s"),
		Label:   b("e", "label", "e"),
		Forget:  b("d", "forget", "d"),
		Filter:  b("/", "filter", "/"),
		Usage:   b("u", "check quota", "u"),
		Refresh: b("r", "refresh", "r"),
		Help:    b("?", "more keys", "?"),
		Quit:    b("q", "quit", "q", "ctrl+c"),
		Clear:   b("esc", "clear filter", "esc"),
	}
}

func (k keyMap) ShortHelp() []key.Binding {
	if k.narrow {
		return []key.Binding{k.Switch, k.Add, k.Usage, k.Help, k.Quit}
	}
	return []key.Binding{k.Switch, k.Add, k.Usage, k.Label, k.Forget, k.Filter, k.Help, k.Quit}
}

func (k keyMap) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{k.Up, k.Down, k.Top, k.Bottom, k.Quick},
		{k.Switch, k.Add, k.Usage, k.Save, k.Label, k.Forget},
		{k.Filter, k.Clear, k.Refresh, k.Help, k.Quit},
	}
}
