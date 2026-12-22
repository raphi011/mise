package ai

import (
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"github.com/raphi011/mise/internal/recipes"
)

// cardLine is one ingredient of a recipe card in a page's HTML.
type cardLine struct {
	// Name is the ingredient's name, or empty when the card does not mark it.
	Name  string
	Group string
}

// groupIngredients sets the groups of ings, read from the page's
// structured data, which lists them flat. The groups come from a recipe
// card in the HTML, and only from one that lists the same ingredients in
// the same order; otherwise ings stay ungrouped.
func groupIngredients(doc *html.Node, ings []SourceIngredient) {
	for _, card := range ingredientCards(doc) {
		if !sameIngredients(card, ings) {
			continue
		}
		for i := range ings {
			ings[i].Group = card[i].Group
		}
		return
	}
}

// ingredientCards reads the ingredient lists of the recipe cards mise
// knows: WP Recipe Maker's, and mise's own public pages (see
// readOnlyRecipe in internal/ui).
func ingredientCards(doc *html.Node) [][]cardLine {
	var cards [][]cardLine
	for c := range elements(doc, hasClass("wprm-recipe-ingredients-container")) {
		var card []cardLine
		for g := range elements(c, hasClass("wprm-recipe-ingredient-group")) {
			group := ""
			for h := range elements(g, hasClass("wprm-recipe-ingredient-group-name")) {
				group = groupName(nodeText(h))
				break
			}
			for li := range elements(g, hasClass("wprm-recipe-ingredient")) {
				line := cardLine{Group: group}
				for n := range elements(li, hasClass("wprm-recipe-ingredient-name")) {
					line.Name = nodeText(n)
					break
				}
				card = append(card, line)
			}
		}
		cards = append(cards, card)
	}
	var own []cardLine
	for ul := range elements(doc, func(n *html.Node) bool { return hasAttr(n, "data-ingredient-group") }) {
		for range elements(ul, func(n *html.Node) bool { return n.DataAtom == atom.Li }) {
			own = append(own, cardLine{Group: groupName(attr(ul, "data-ingredient-group"))})
		}
	}
	return append(cards, own)
}

// sameIngredients reports whether a card lists ings: as many lines, each
// line containing the words of the card's name for it.
func sameIngredients(card []cardLine, ings []SourceIngredient) bool {
	if len(card) != len(ings) {
		return false
	}
	for i, line := range card {
		have := map[string]bool{}
		for _, w := range words(ings[i].Text) {
			have[w] = true
		}
		for _, w := range words(line.Name) {
			if !have[w] {
				return false
			}
		}
	}
	return true
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
}

// groupName cleans a source's group heading ("For the sauce:").
func groupName(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncate(strings.TrimRight(s, ": "), recipes.MaxGroupLen)
}

// elements yields the elements below n that match, in document order.
// Elements inside a match are not searched.
func elements(n *html.Node, match func(*html.Node) bool) func(yield func(*html.Node) bool) {
	return func(yield func(*html.Node) bool) {
		var walk func(n *html.Node) bool
		walk = func(n *html.Node) bool {
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if c.Type == html.ElementNode && match(c) {
					if !yield(c) {
						return false
					}
				} else if !walk(c) {
					return false
				}
			}
			return true
		}
		walk(n)
	}
}

func hasClass(class string) func(*html.Node) bool {
	return func(n *html.Node) bool {
		for c := range strings.FieldsSeq(attr(n, "class")) {
			if c == class {
				return true
			}
		}
		return false
	}
}

// nodeText is the text inside n, with white space collapsed.
func nodeText(n *html.Node) string {
	var b strings.Builder
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.Join(strings.Fields(b.String()), " ")
}
