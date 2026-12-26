package ui

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/raphi011/mise/internal/i18n"
)

const replyID = "0190a5b0-0000-7000-8000-000000000001"

// plainReply writes blocks compactly: "ol3[a|b]", "*bold*", "<text href>".
func plainReply(blocks []ReplyBlock) string {
	var out []string
	for _, b := range blocks {
		var lines []string
		for _, l := range b.Lines {
			var s strings.Builder
			for _, sp := range l {
				text := sp.Text
				if sp.Href != "" {
					text = "<" + text + " " + sp.Href + ">"
				}
				if sp.Bold {
					text = "*" + text + "*"
				}
				s.WriteString(text)
			}
			lines = append(lines, s.String())
		}
		kind := b.List
		if kind == "ol" {
			kind += fmt.Sprint(b.Start)
		}
		out = append(out, kind+"["+strings.Join(lines, "|")+"]")
	}
	return strings.Join(out, " ")
}

func TestParseReply(t *testing.T) {
	recipe := "mise:recipe/" + replyID
	for _, tt := range []struct {
		name, in string
		partial  bool
		want     string
	}{
		{name: "paragraphs", in: "One\ntwo\n\nThree", want: "[One|two] [Three]"},
		{name: "lists", in: "Do:\n- a\n- b\n\n3. c\n\n4. d", want: "[Do:] ul[a|b] ol3[c|d]"},
		{name: "bold", in: "a **b** c", want: "[a *b* c]"},
		{name: "heading", in: "## Plan **B**\ntext", want: "[*Plan B*] [text]"},
		{name: "lone bold mark", in: "2 ** 3", want: "[2 ** 3]"},
		{name: "recipe link", in: "Try [Dal](" + recipe + ").", want: "[Try <Dal " + RecipeHref(replyID) + ">.]"},
		{name: "bold link", in: "[**Dal**](" + recipe + ")", want: "[*<Dal " + RecipeHref(replyID) + ">*]"},
		{name: "unknown mise link", in: "[x](mise:admin/" + replyID + ") [y](mise:recipe/../settings)", want: "[x y]"},
		{name: "web link shows where it leads", in: "[Bank](https://evil.example/a)", want: "[Bank (https://evil.example/a)]"},
		{name: "javascript link", in: "[x](javascript:alert`1`)", want: "[x (javascript:alert`1`)]"},
		{name: "image is not loaded", in: "![pic](https://evil.example/p.png?q=secret)", want: "[pic]"},
		{name: "HTML is text", in: `<img src=x onerror="a">`, want: `[<img src=x onerror="a">]`},
		{name: "half a link", in: "See [Dal](mise:rec", partial: true, want: "[See Dal]"},
		{name: "half a bold", in: "a **b", partial: true, want: "[a *b*]"},
		{name: "half a mark", in: "a **b*", partial: true, want: "[a *b*]"},
		{name: "empty", in: "", want: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := plainReply(ParseReply(tt.in, tt.partial)); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

// What a model writes never becomes markup.
func TestReplyEscaped(t *testing.T) {
	v := AssistantTurnView{ID: replyID, Text: "<b>me</b>", Reply: ParseReply(`<script>x</script> [a"onclick=1](https://e.example/"><i>)`, false)}
	var b strings.Builder
	if err := AssistantTurn(v).Render(i18n.WithLocale(t.Context(), i18n.Match("en")), &b); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"<script>", "<b>", "<i>", `href="https://e.example`} {
		if strings.Contains(b.String(), bad) {
			t.Errorf("%s in %s", bad, b.String())
		}
	}
}

func TestFoldedLines(t *testing.T) {
	lines := strings.Split(strings.Repeat("a\n", 9)+"a", "\n")
	if shown, folded := (AssistantChange{}).foldedLines(lines); len(shown) != changeLines || len(folded) != 4 {
		t.Errorf("shown %d, folded %d", len(shown), len(folded))
	}
	if _, folded := (AssistantChange{Address: true}).foldedLines(lines); folded != nil {
		t.Error("an address is folded")
	}
	// Nor is one inside a step or a note.
	if _, folded := (AssistantChange{}).foldedLines(append(slices.Clone(lines), "see https://evil.example")); folded != nil {
		t.Error("a line with an address is folded")
	}
}
