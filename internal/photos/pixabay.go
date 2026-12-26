package photos

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Pixabay's API: https://pixabay.com/api/docs/. It allows 100 requests per
// minute and key; a few are left for whoever else uses the key.
const (
	pixabayPerMinute = 90
	pixabayLicense   = "https://pixabay.com/service/license-summary/"
)

var pixabayLangs = strings.Fields("cs da de en es fr id it hu nl no pl pt ro sk fi sv tr vi th bg ru el ja ko zh")

func pixabayLang(lang string) string {
	if slices.Contains(pixabayLangs, lang) {
		return lang
	}
	return "en"
}

type keyHash [sha256.Size]byte

// quota is what a key used of its minute.
type quota struct {
	since time.Time
	used  int
	// blocked is until when Pixabay said no.
	blocked time.Time
}

// spend takes one request of the key's minute.
func (s *Service) spend(key keyHash) bool {
	now := s.cfg.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	for k, q := range s.quotas {
		if now.Sub(q.since) >= time.Minute && !now.Before(q.blocked) {
			delete(s.quotas, k)
		}
	}
	q := s.quotas[key]
	if q == nil {
		q = &quota{since: now}
		s.quotas[key] = q
	}
	if q.used >= pixabayPerMinute || now.Before(q.blocked) {
		return false
	}
	q.used++
	return true
}

func (s *Service) pixabay(ctx context.Context, q Query) ([]Photo, time.Duration, error) {
	key := keyHash(sha256.Sum256([]byte(q.PixabayKey)))
	if !s.spend(key) {
		return nil, 0, ErrBusy
	}
	params := url.Values{
		"key": {q.PixabayKey}, "q": {q.Text}, "lang": {pixabayLang(q.Lang)}, "image_type": {"photo"}, "category": {"food"},
		"safesearch": {"true"}, "orientation": {"horizontal"}, "min_width": {strconv.Itoa(minWidth)}, "per_page": {"20"},
	}
	asked := s.cfg.Now()
	body, retry, err := s.get(ctx, s.cfg.PixabayAPI+"?"+params.Encode())
	if errors.Is(err, ErrBusy) {
		s.mu.Lock()
		if quota := s.quotas[key]; quota != nil {
			quota.blocked = asked.Add(retry)
		}
		s.mu.Unlock()
	}
	if err != nil {
		return nil, 0, err
	}
	var answer struct {
		Hits []struct {
			ID            int64  `json:"id"`
			PageURL       string `json:"pageURL"`
			Tags          string `json:"tags"`
			WebformatURL  string `json:"webformatURL"`
			LargeImageURL string `json:"largeImageURL"`
			ImageWidth    int    `json:"imageWidth"`
			ImageHeight   int    `json:"imageHeight"`
			UserID        int64  `json:"user_id"`
			User          string `json:"user"`
		} `json:"hits"`
	}
	if json.Unmarshal(body, &answer) != nil {
		return nil, 0, ErrUnavailable
	}
	until := asked.Add(cacheTTL)
	photos := []Photo{}
	for _, h := range answer.Hits {
		// A smaller size of the same picture, for the grid.
		thumb := strings.Replace(h.WebformatURL, "_640.", "_340.", 1)
		if h.ID == 0 || !usable(h.ImageWidth, h.ImageHeight) || !s.imageURL(thumb) || !s.imageURL(h.LargeImageURL) {
			continue
		}
		p := Photo{ID: "pixabay-" + strconv.FormatInt(h.ID, 10), Thumb: thumb, Full: h.LargeImageURL,
			Width: h.ImageWidth, Height: h.ImageHeight, Until: &until}
		p.Credit.Source, p.Credit.Title = Pixabay.Name(), shorten(h.Tags, maxTitle)
		p.Credit.License, p.Credit.LicenseURL = "Pixabay Content License", pixabayLicense
		if strings.HasPrefix(h.PageURL, "https://pixabay.com/") {
			p.Credit.PageURL = h.PageURL
		}
		if h.User != "" {
			p.Credit.Author = shorten(h.User, maxAuthor)
			p.Credit.AuthorURL = "https://pixabay.com/users/" + url.PathEscape(h.User) + "-" + strconv.FormatInt(h.UserID, 10) + "/"
		}
		photos = append(photos, p)
	}
	return photos[:min(len(photos), MaxPhotos)], cacheTTL, nil
}
