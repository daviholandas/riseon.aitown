package tgview

import "html"

// Pre adds text the owner copies, with its lines kept.
func (d *Doc) Pre(text string) *Doc {
	if text == "" {
		return d
	}
	block := "<pre>" + html.EscapeString(text) + "</pre>"
	return d.add(block, block, 1)
}
