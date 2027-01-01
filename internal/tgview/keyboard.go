package tgview

import (
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Styles of a button. Empty is the normal one.
const (
	Primary = "primary"
	Success = "success"
	Danger  = "danger"
)

// Limits of a keyboard.
const (
	maxRows   = 12
	maxPerRow = 4
	maxLabel  = 48
	// maxCallback is the limit of callback_data, in bytes.
	maxCallback = 64
	viewPrefix  = "aitown:v:"
	pickPrefix  = "aitown:t:"
)

var (
	viewRE  = regexp.MustCompile(`^[a-z][a-z0-9-]{0,15}(:[a-z0-9-]{1,16}){0,3}$`)
	tokenRE = regexp.MustCompile(`^[A-Z2-7]{26}$`)
)

// Button does exactly one thing. URL opens a page. View shows a screen of the panel: it only reads, so it never
// expires. Token is a one-time choice the dispatcher keeps for a few minutes, the only way to change something.
type Button struct {
	Label string `json:"label"`
	Style string `json:"style,omitempty"`
	URL   string `json:"url,omitempty"`
	View  string `json:"view,omitempty"`
	Token string `json:"token,omitempty"`
}

// Rows is a keyboard.
type Rows [][]Button

// Add puts a row at the end, without the buttons that have nowhere to go.
func (r Rows) Add(buttons ...Button) Rows {
	var row []Button
	for _, b := range buttons {
		if b.valid() == nil {
			row = append(row, b)
		}
	}
	if len(row) == 0 {
		return r
	}
	return append(r, row)
}

func (b Button) valid() error {
	if strings.TrimSpace(b.Label) == "" || !utf8.ValidString(b.Label) || utf8.RuneCountInString(b.Label) > maxLabel {
		return errors.New("invalid button label")
	}
	switch b.Style {
	case "", Primary, Success, Danger:
	default:
		return errors.New("invalid button style")
	}
	targets := 0
	for _, t := range []struct {
		value string
		ok    bool
	}{
		{b.URL, SafeURL(b.URL) == b.URL},
		{b.View, viewRE.MatchString(b.View) && len(viewPrefix+b.View) <= maxCallback},
		{b.Token, tokenRE.MatchString(b.Token)},
	} {
		if t.value == "" {
			continue
		}
		if !t.ok {
			return errors.New("invalid button target")
		}
		targets++
	}
	if targets != 1 {
		return errors.New("a button needs exactly one target")
	}
	return nil
}

// Validate checks a keyboard that came from another process.
func (r Rows) Validate() error {
	if len(r) > maxRows {
		return errors.New("too many rows")
	}
	for _, row := range r {
		if len(row) == 0 || len(row) > maxPerRow {
			return errors.New("invalid row")
		}
		for _, b := range row {
			if err := b.valid(); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadOnly tells if no button can change something.
func (r Rows) ReadOnly() bool {
	for _, row := range r {
		for _, b := range row {
			if b.Token != "" {
				return false
			}
		}
	}
	return true
}

// Markup is the reply_markup of the Bot API, or nil for an empty keyboard.
func (r Rows) Markup() map[string]any {
	if len(r) == 0 {
		return nil
	}
	rows := make([][]map[string]string, 0, len(r))
	for _, row := range r {
		out := make([]map[string]string, 0, len(row))
		for _, b := range row {
			key := map[string]string{"text": b.Label}
			if b.Style != "" {
				key["style"] = b.Style
			}
			switch {
			case b.URL != "":
				key["url"] = b.URL
			case b.View != "":
				key["callback_data"] = viewPrefix + b.View
			default:
				key["callback_data"] = pickPrefix + b.Token
			}
			out = append(out, key)
		}
		rows = append(rows, out)
	}
	return map[string]any{"inline_keyboard": rows}
}
