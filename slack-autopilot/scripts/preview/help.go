package main

// helpGroups are the help screen's two columns in the current language. At 80x24 they fill all 19 body rows.
func helpGroups() (left, right []shortcutGroup) {
	left = []shortcutGroup{
		{
			title: T("help.navigation"),
			entries: []shortcutEntry{
				{key: "↑ / k / p", desc: T("help.previous")},
				{key: "↓ / j / n", desc: T("help.next")},
				{key: "1–9", desc: T("help.jump")},
				{key: "tab / ←→", desc: T("help.switchTab")},
				{key: "pgup / ^u", desc: T("help.pageUp")},
				{key: "pgdn / ^d", desc: T("help.pageDown")},
				{key: "J / K", desc: T("help.scrollLine")},
				{key: "g / G", desc: T("help.topBottom")},
				{key: "q / ^c", desc: T("help.quit")},
			},
		},
		{
			title: T("help.remindersGroup"),
			entries: []shortcutEntry{
				{key: "N", desc: T("help.remindersToggle")},
				{key: "i", desc: T("help.cycleInterval")},
				{key: "a", desc: T("help.autoPerson")},
				{key: "A", desc: T("help.autoChannel")},
			},
		},
	}
	right = []shortcutGroup{
		{
			title: T("help.actions"),
			entries: []shortcutEntry{
				{key: "s", desc: T("help.send")},
				{key: "x", desc: T("help.skip")},
				{key: "e", desc: T("help.edit")},
				{key: "V", desc: T("help.viewFull")},
				{key: "o", desc: T("help.openSource")},
			},
		},
		{
			title: T("help.view"),
			entries: []shortcutEntry{
				{key: "/", desc: T("help.search")},
				{key: "m", desc: T("help.grouping")},
				{key: "z", desc: T("help.layout")},
				{key: "v", desc: T("help.fullBody")},
				{key: "T", desc: T("help.theme")},
				{key: "L", desc: T("help.language")},
				{key: "r", desc: T("help.refresh")},
				{key: "?", desc: T("help.toggle")},
			},
		},
	}
	return left, right
}
