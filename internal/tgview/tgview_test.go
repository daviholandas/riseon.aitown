package tgview

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// wellFormed fails on a tag that is open, crossed or not in the list. Telegram refuses the whole message for one.
func wellFormed(t *testing.T, s string, allowed ...string) {
	t.Helper()
	s = strings.NewReplacer("<br>", "<br/>", " striped compact>", ` striped="" compact="">`, " compact>", ` compact="">`,
		" expandable>", ` expandable="">`).Replace(s)
	dec := xml.NewDecoder(strings.NewReader("<r>" + s + "</r>"))
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("not well formed: %v\n%s", err, s)
		}
		if el, ok := tok.(xml.StartElement); ok && el.Name.Local != "r" && !strings.Contains(" "+strings.Join(allowed, " ")+" ", " "+el.Name.Local+" ") {
			t.Fatalf("tag %q is not allowed in %s", el.Name.Local, s)
		}
	}
}

var inline = []string{"b", "i", "code", "a", "tg-time", "blockquote"}
var rich = append([]string{"h3", "h5", "p", "br", "table", "tr", "th", "td", "ul", "li", "details", "summary", "footer"}, inline...)

func sample(text string) *Doc {
	return New("🔀", "PR #12 "+text).
		Line(Join(" · ", Bold(text), "", Link("Abrir", "https://example.com/?a=1&b=2"))).
		Fields(Field{"Projeto", Text(text)}, Field{"Vazio", ""}, Field{"Desde", Ago(time.Unix(1700000000, 0))}).
		Table([]string{"Etapa", "Itens"}, [][]HTML{{Text(text), "3"}, {"Pronto"}}, true).
		Section("🧩", "Partes").List(Text(text), "").
		Details("Mais", Text(text+"\nsegunda linha")).
		Quote(Text("Faça o merge.")).
		Footer(At(time.Unix(1700000000, 0)))
}

func TestBothFormsAreWellFormed(t *testing.T) {
	for _, text := range []string{"simples", `<b>x</b> & "y" </td></table>`, "a < b > c"} {
		d := sample(text)
		wellFormed(t, d.Rich(), rich...)
		wellFormed(t, d.Plain(), inline...)
		if strings.Contains(d.Rich(), "Vazio") || strings.Contains(d.Plain(), "Vazio") {
			t.Fatal("an empty field was shown")
		}
		if !strings.Contains(d.Plain(), "Pronto") || !strings.Contains(d.Plain(), "itens 3") {
			t.Fatalf("the plain table lost a row: %s", d.Plain())
		}
	}
}

func TestLongMessageKeepsWholeBlocksAndTheAction(t *testing.T) {
	d := New("🚨", "Problema")
	for range 40 {
		d.Line(Bold(strings.Repeat("é&", 600)))
	}
	d.Quote("Abra o painel.")
	for name, form := range map[string]struct {
		text  string
		limit int
		tags  []string
	}{"rich": {d.Rich(), MaxRich, rich}, "plain": {d.Plain(), MaxPlain, inline}} {
		if n := utf8.RuneCountInString(form.text); n > form.limit {
			t.Fatalf("%s has %d characters", name, n)
		}
		wellFormed(t, form.text, form.tags...)
		for _, want := range []string{"Problema", "Abra o painel.", "O resto está no painel web."} {
			if !strings.Contains(form.text, want) {
				t.Fatalf("%s lost %q", name, want)
			}
		}
	}
	table := New("📋", "Quadro")
	var rows [][]HTML
	for range 600 {
		rows = append(rows, []HTML{"x"})
	}
	if out := table.Table([]string{"a"}, rows, false).Rich(); strings.Contains(out, "<table") {
		t.Fatal("a table above the block limit was kept")
	}
}

func TestBar(t *testing.T) {
	for _, c := range []struct {
		done, total int64
		want        string
	}{{0, 8, "▱▱▱▱"}, {1, 1000, "▰▱▱▱"}, {4, 8, "▰▰▱▱"}, {999, 1000, "▰▰▰▱"}, {8, 8, "▰▰▰▰"}, {20, 8, "▰▰▰▰"}, {3, 0, "▱▱▱▱"}, {-1, 8, "▱▱▱▱"}} {
		if got := Bar(c.done, c.total, 4); got != c.want {
			t.Errorf("Bar(%d, %d) = %s, want %s", c.done, c.total, got, c.want)
		}
	}
}

func TestKeyboard(t *testing.T) {
	token := strings.Repeat("A", 26)
	rows := Rows{}.
		Add(Button{Label: "PR", URL: "https://github.com/o/r/pull/1", Style: Primary}, Button{Label: "Sem lugar"}).
		Add(Button{Label: "Inseguro", URL: "http://example.com"}).
		Add(Button{Label: "Tarefa", View: "item:0123456789"})
	if len(rows) != 2 || len(rows[0]) != 1 || rows.Validate() != nil || !rows.ReadOnly() {
		t.Fatalf("unexpected rows: %+v", rows)
	}
	if rows = rows.Add(Button{Label: "Mover", Token: token}); rows.ReadOnly() || rows.Validate() != nil {
		t.Fatal("a token must make the keyboard writable")
	}
	keys := rows.Markup()["inline_keyboard"].([][]map[string]string)
	if keys[1][0]["callback_data"] != "aitown:v:item:0123456789" || keys[2][0]["callback_data"] != "aitown:t:"+token || keys[0][0]["style"] != Primary {
		t.Fatalf("unexpected markup: %v", keys)
	}
	for name, bad := range map[string]Button{
		"two targets":  {Label: "x", View: "home", URL: "https://example.com"},
		"view grammar": {Label: "x", View: "home\n"},
		"upper view":   {Label: "x", View: "Home"},
		"long label":   {Label: strings.Repeat("x", 49), View: "home"},
		"style":        {Label: "x", View: "home", Style: "link"},
		"user info":    {Label: "x", URL: "https://a@b.example"},
		"script":       {Label: "x", URL: "javascript:alert(1)"},
		"short token":  {Label: "x", Token: "ABC"},
	} {
		if (Rows{{bad}}).Validate() == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if (Rows{{{Label: "x", View: "a234567890123456:" + strings.Repeat("b", 16) + ":" + strings.Repeat("c", 16) + ":" + strings.Repeat("d", 16)}}}).Validate() == nil {
		t.Error("a view longer than the 64 bytes of callback data was accepted")
	}
}
