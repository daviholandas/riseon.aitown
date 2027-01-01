// Package tgview builds the Telegram messages of the factory.
//
// A message is written once, as a list of blocks, and comes out in two forms: Rich is the HTML of a Telegram rich
// message (headings, tables and collapsible blocks) and Plain is the HTML every client and older Bot API accepts.
// The sender tries Rich and falls back to Plain, so an alert never depends on the new format.
package tgview

import (
	"html"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// MaxPlain is the limit of sendMessage. It is counted on the source, which is never shorter than the text.
	MaxPlain = 4096
	// MaxRich stays below the 32768 characters of a rich message.
	MaxRich = 30000
	// maxBlocks stays below the 500 blocks of a rich message. Table rows and list items count as blocks.
	maxBlocks = 400
)

// HTML is inline text that is already escaped. Only the functions of this package make one from a string.
type HTML string

// Text escapes plain text.
func Text(s string) HTML { return HTML(html.EscapeString(s)) }

// Bold, Italic and Code format plain text.
func Bold(s string) HTML   { return tag("b", s) }
func Italic(s string) HTML { return tag("i", s) }
func Code(s string) HTML   { return tag("code", s) }

func tag(name, s string) HTML {
	if s == "" {
		return ""
	}
	return HTML("<" + name + ">" + html.EscapeString(s) + "</" + name + ">")
}

// Link is plain text when the address is not a safe HTTPS one.
func Link(label, address string) HTML {
	safe := SafeURL(address)
	if safe == "" || label == "" {
		return Text(label)
	}
	return HTML(`<a href="` + html.EscapeString(safe) + `">` + html.EscapeString(label) + `</a>`)
}

// Ago shows a time relative to now and At shows day and hour. The client keeps both current and uses its own time
// zone. The text inside is only for clients that do not know the tag.
func Ago(t time.Time) HTML { return timeTag(t, "r") }
func At(t time.Time) HTML  { return timeTag(t, "dt") }

func timeTag(t time.Time, format string) HTML {
	if t.IsZero() {
		return ""
	}
	return HTML(`<tg-time unix="` + strconv.FormatInt(t.Unix(), 10) + `" format="` + format + `">` + t.UTC().Format("02/01 15:04") + ` UTC</tg-time>`)
}

// Join puts a separator between the parts that are not empty.
func Join(sep string, parts ...HTML) HTML {
	var kept []string
	for _, p := range parts {
		if p != "" {
			kept = append(kept, string(p))
		}
	}
	return HTML(strings.Join(kept, html.EscapeString(sep)))
}

// SafeURL returns an HTTPS address without user information, or "".
func SafeURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 || strings.ContainsAny(raw, "\r\n\t ") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil {
		return ""
	}
	return u.String()
}

// Bar draws done of total with width marks. Progress that started shows at least one mark and progress that did not
// end never looks complete.
func Bar(done, total int64, width int) string {
	if width < 1 {
		return ""
	}
	n := 0
	if total > 0 && done > 0 {
		n = int(float64(min(done, total)) / float64(total) * float64(width))
		if n == 0 {
			n = 1
		}
		if n >= width && done < total {
			n = width - 1
		}
	}
	n = min(n, width)
	return strings.Repeat("▰", n) + strings.Repeat("▱", width-n)
}

// Doc is one message. Its methods add a block and return the same Doc.
type Doc struct{ blocks []block }

type block struct {
	rich, plain string
	count       int
}

// New starts a message. The title is also what the phone shows in the notification, so it says what happened.
func New(icon, title string) *Doc {
	d := &Doc{}
	return d.heading("h3", icon, title)
}

// Section adds a smaller heading.
func (d *Doc) Section(icon, title string) *Doc { return d.heading("h5", icon, title) }

func (d *Doc) heading(level, icon, title string) *Doc {
	text := html.EscapeString(strings.TrimSpace(icon + " " + title))
	plain := "<b>" + text + "</b>"
	if len(d.blocks) > 0 {
		plain = "\n" + plain
	}
	return d.add("<"+level+">"+text+"</"+level+">", plain, 1)
}

// Line adds a paragraph.
func (d *Doc) Line(text HTML) *Doc {
	if text == "" {
		return d
	}
	return d.add("<p>"+breaks(text)+"</p>", string(text), 1)
}

// Quote highlights what the owner has to do or what an agent said.
func (d *Doc) Quote(text HTML) *Doc {
	if text == "" {
		return d
	}
	return d.add("<blockquote>"+breaks(text)+"</blockquote>", "<blockquote>"+string(text)+"</blockquote>", 1)
}

// Details hides long text behind a title.
func (d *Doc) Details(title string, text HTML) *Doc {
	if text == "" {
		return d
	}
	summary := html.EscapeString(title)
	return d.add("<details><summary>"+summary+"</summary><p>"+breaks(text)+"</p></details>",
		"<blockquote expandable><b>"+summary+"</b>\n"+string(text)+"</blockquote>", 2)
}

// List adds one line for each item.
func (d *Doc) List(items ...HTML) *Doc {
	var rich, plain strings.Builder
	n := 0
	for _, item := range items {
		if item == "" {
			continue
		}
		rich.WriteString("<li>" + breaks(item) + "</li>")
		if n > 0 {
			plain.WriteByte('\n')
		}
		plain.WriteString("• " + string(item))
		n++
	}
	if n == 0 {
		return d
	}
	return d.add("<ul>"+rich.String()+"</ul>", plain.String(), n+1)
}

// Field is a line of Fields.
type Field struct {
	Name  string
	Value HTML
}

// Fields adds a table of names and values. Empty values are left out.
func (d *Doc) Fields(fields ...Field) *Doc {
	var rich, plain strings.Builder
	n := 0
	for _, f := range fields {
		if f.Value == "" {
			continue
		}
		name := html.EscapeString(f.Name)
		rich.WriteString("<tr><td>" + name + "</td><td>" + cell(f.Value) + "</td></tr>")
		if n > 0 {
			plain.WriteByte('\n')
		}
		plain.WriteString(name + ": " + string(f.Value))
		n++
	}
	if n == 0 {
		return d
	}
	return d.add("<table compact>"+rich.String()+"</table>", plain.String(), n+1)
}

// Table adds a table with a header. Columns after the first are aligned to the right when numbers is true. The plain
// form has one line for each row, with the header only as the names of the values.
func (d *Doc) Table(header []string, rows [][]HTML, numbers bool) *Doc {
	if len(rows) == 0 || len(header) == 0 || len(header) > 20 {
		return d
	}
	align := func(i int) string {
		if numbers && i > 0 {
			return ` align="right"`
		}
		return ""
	}
	var rich, plain strings.Builder
	rich.WriteString("<table striped compact><tr>")
	for i, name := range header {
		rich.WriteString("<th" + align(i) + ">" + html.EscapeString(name) + "</th>")
	}
	rich.WriteString("</tr>")
	for r, row := range rows {
		rich.WriteString("<tr>")
		if r > 0 {
			plain.WriteByte('\n')
		}
		for i := range header {
			var value HTML
			if i < len(row) {
				value = row[i]
			}
			rich.WriteString("<td" + align(i) + ">" + cell(value) + "</td>")
			if value == "" {
				continue
			}
			switch {
			case i == 0:
				plain.WriteString(string(value))
			case numbers:
				plain.WriteString(" · " + html.EscapeString(strings.ToLower(header[i])) + " " + string(value))
			default:
				plain.WriteString(" · " + string(value))
			}
		}
		rich.WriteString("</tr>")
	}
	rich.WriteString("</table>")
	return d.add(rich.String(), plain.String(), len(rows)+2)
}

// Footer adds a small last line.
func (d *Doc) Footer(text HTML) *Doc {
	if text == "" {
		return d
	}
	return d.add("<footer>"+breaks(text)+"</footer>", "<i>"+string(text)+"</i>", 1)
}

func (d *Doc) add(rich, plain string, count int) *Doc {
	d.blocks = append(d.blocks, block{rich: rich, plain: plain, count: count})
	return d
}

func breaks(text HTML) string { return strings.ReplaceAll(string(text), "\n", "<br>") }

// A cell only takes inline text.
func cell(text HTML) string { return strings.ReplaceAll(string(text), "\n", " ") }

const cutRich = "<footer>O resto está no painel web.</footer>"
const cutPlain = "<i>O resto está no painel web.</i>"

// Rich is the HTML for the html field of InputRichMessage.
func (d *Doc) Rich() string {
	return d.render(func(b block) string { return b.rich }, "", cutRich, MaxRich, maxBlocks)
}

// Plain is the HTML for sendMessage with parse_mode HTML.
func (d *Doc) Plain() string {
	return d.render(func(b block) string { return b.plain }, "\n", cutPlain, MaxPlain, maxBlocks)
}

// render leaves whole blocks out instead of cutting one: half a tag makes Telegram refuse the message. A block that
// does not fit does not hide the ones after it, because the action comes after the explanation.
func (d *Doc) render(form func(block) string, sep, cut string, limit, most int) string {
	size := func(s string) int { return utf8.RuneCountInString(s) }
	fits := func(reserve int) (string, bool) {
		var out strings.Builder
		used, count, all := 0, 0, true
		for _, b := range d.blocks {
			part := form(b)
			if out.Len() > 0 {
				part = sep + part
			}
			if used+size(part) > limit-reserve || count+b.count > most-1 {
				all = false
				continue
			}
			out.WriteString(part)
			used += size(part)
			count += b.count
		}
		return out.String(), all
	}
	if out, all := fits(0); all {
		return out
	}
	out, _ := fits(size(sep + cut))
	if out == "" {
		return cut
	}
	return out + sep + cut
}
