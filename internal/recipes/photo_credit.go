package recipes

import (
	"encoding/json"
	"net/url"
	"strings"
)

// PhotoCredit says where a recipe's photo comes from. Photos found by the
// assistant's search have one, since their licences ask for it; it is
// stored with the photo and goes when the photo does.
type PhotoCredit struct {
	// Source is the name of the site, such as "Wikimedia Commons".
	Source string `json:"source"`
	// Title is the photo's name there, and PageURL its page.
	Title     string `json:"title,omitempty"`
	PageURL   string `json:"page_url,omitempty"`
	Author    string `json:"author,omitempty"`
	AuthorURL string `json:"author_url,omitempty"`
	// License is the licence's short name, such as "CC BY-SA 4.0".
	License    string `json:"license,omitempty"`
	LicenseURL string `json:"license_url,omitempty"`
}

// clean drops addresses that are not https, since pages link to them, and
// what Postgres can't store.
func (c PhotoCredit) clean() PhotoCredit {
	for _, u := range []*string{&c.PageURL, &c.AuthorURL, &c.LicenseURL} {
		if p, err := url.Parse(*u); err != nil || p.Scheme != "https" || p.Host == "" {
			*u = ""
		}
	}
	for _, s := range []*string{&c.Source, &c.Title, &c.PageURL, &c.Author, &c.AuthorURL, &c.License, &c.LicenseURL} {
		*s = strings.ReplaceAll(strings.ToValidUTF8(*s, "\uFFFD"), "\x00", "")
	}
	return c
}

// encodeCredit is the photo_credit column for c.
func encodeCredit(c *PhotoCredit) (*string, error) {
	if c == nil {
		return nil, nil
	}
	b, err := json.Marshal(c.clean())
	s := string(b)
	return &s, err
}

// decodeCredit reads the photo_credit column. A credit that can't be read
// is left out rather than keeping the recipe from opening.
func decodeCredit(s *string) *PhotoCredit {
	if s == nil {
		return nil
	}
	var c PhotoCredit
	if json.Unmarshal([]byte(*s), &c) != nil || c.Source == "" {
		return nil
	}
	return &c
}
