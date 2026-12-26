package ai

import (
	"net/url"
	"strings"
	"testing"
)

func TestImageCredit(t *testing.T) {
	const mise = `{"@type":"ImageObject","url":"/p.jpg","name":"Dal","acquireLicensePage":"https://x.test/p","provider":{"@type":"Organization","name":"Commons"},
		"creator":{"@type":"Person","name":"Cook","url":"https://x.test/cook"},"license":{"@type":"CreativeWork","name":"CC BY 4.0","url":"https://x.test/by"}}`
	base, _ := url.Parse("https://mise.test/s/x")
	for image, want := range map[string]bool{
		mise:             true,
		`[` + mise + `]`: true,
		// The credit is that of the photo taken, the first.
		`["https://x.test/other.jpg",` + mise + `]`:                                    false,
		`"https://x.test/other.jpg"`:                                                   false,
		`{"url":"/p.jpg","license":"https://x.test/by","creator":"Cook","provider":7}`: false,
		`{"provider":{"name":"Commons"},"license":{"name":"CC BY"}}`:                   false, // no photo
	} {
		r := recipeFromJSONLD([]byte(`{"@type":"Recipe","name":"Dal","recipeIngredient":["Lentils"],"image":`+image+`}`), base)
		if r == nil {
			t.Fatalf("no recipe with %s", image)
		}
		if got := r.ImageCredit != nil; got != want {
			t.Errorf("%s: credit %+v", image, r.ImageCredit)
		}
		if want && (r.ImageCredit.Author != "Cook" || r.ImageCredit.License != "CC BY 4.0" || r.ImageCredit.PageURL != "https://x.test/p") {
			t.Errorf("credit %+v", r.ImageCredit)
		}
	}

	// A model that names the photo of a page it read keeps the credit.
	r := recipeFromJSONLD([]byte(`{"@type":"Recipe","name":"Dal","recipeIngredient":["Lentils"],"image":`+mise+`}`), base)
	var l links
	l.addURL(r.ImageURL, base)
	l.credit(r.ImageURL, r.ImageCredit)
	if c := l.credits[l.find("/p.jpg")]; c == nil && l.credits[l.find("https://mise.test/p.jpg")] == nil {
		t.Error("credit lost")
	}
	if len(strings.TrimSpace(r.ImageURL)) == 0 {
		t.Error("no photo")
	}
}
