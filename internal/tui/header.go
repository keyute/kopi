package tui

// The art is the mascot, a bag of iced kopi, drawn in parts so each takes its
// own role.
var (
	stringArt = []string{
		"        ▗▛▜▖",
		"        ▝▙▟▘",
		"        ▀██▀▀▀▀▄▄",
	}
	bagArt   = "       ▗▞▀▀▚▖"
	iceLeft  = "     ▗▞▘"
	iceArt   = "▄▖▗▖"
	iceRight = "▝▚▖"
	kopiArt  = []string{
		"   ▗▟██████████▙▖",
		"   ███▚▞████▚▞███",
		"   ▝▜████▙▟████▛▘",
	}
)

// header is the transcript's opening lines: the art, a blank, then the name
// and version two in, cut to width.
func header(version string, width int, th theme) []line {
	var out []string
	for _, s := range stringArt {
		out = append(out, fg(th.accent).Render(s))
	}
	out = append(out,
		fg(th.dim).Render(bagArt),
		fg(th.dim).Render(iceLeft)+fg(th.link).Render(iceArt)+fg(th.dim).Render(iceRight),
	)
	for _, s := range kopiArt {
		out = append(out, fg(th.heading).Render(s))
	}
	out = append(out,
		"",
		cut("  "+fg(th.accent).Bold(true).Render("kopi")+" "+fg(th.dim).Render(version), width),
	)
	return plain(out)
}
