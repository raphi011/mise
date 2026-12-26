// Package photos finds photos a recipe may use: on Wikimedia Commons, and
// on Pixabay for households that have a key for it. Only pictures whose
// licence allows reuse are returned, each with the credit it needs.
//
// The sites' rules shape the package: answers are cached for a day, requests
// are paced, pictures are only linked to while a member chooses, and mise
// names itself without saying whose server it is. A Pixabay key goes to
// Pixabay only and is in no error, log or result.
package photos

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/buildinfo"
	"github.com/raphi011/mise/internal/recipes"
)

// Limits.
const (
	// MaxQuery is the longest query sent, in characters: Pixabay's limit.
	MaxQuery = 100
	// MaxPhotos is how many photos a search returns.
	MaxPhotos = 8

	// cacheTTL is how long Pixabay wants answers to be cached, and also how
	// long its picture addresses work.
	cacheTTL = 24 * time.Hour
	// makeshiftTTL is for what was found without the source's search.
	makeshiftTTL = time.Hour
	cacheSize    = 500
	// minWidth and minHeight keep out what looks poor on a recipe's page.
	minWidth  = 1000
	minHeight = 600
	maxTitle  = 100
	maxAuthor = 100
	// searchTimeout bounds one source.
	searchTimeout = 20 * time.Second
)

// Source is a site that is searched.
type Source string

// Sources.
const (
	Wikimedia Source = "wikimedia"
	Pixabay   Source = "pixabay"
)

// Name is what the site calls itself.
func (s Source) Name() string {
	if s == Pixabay {
		return "Pixabay"
	}
	return "Wikimedia Commons"
}

// Errors. None of them holds an address, which could have a key in it.
var (
	// ErrBusy: a source asked to be left alone for a while.
	ErrBusy = errors.New("photos: the source is busy")
	// ErrKey: Pixabay did not accept the key.
	ErrKey = errors.New("photos: the key was not accepted")
	// ErrUnavailable: a source could not be reached or read.
	ErrUnavailable = errors.New("photos: the source is not available")
	// ErrHost: a picture's address is not on a source's picture host.
	ErrHost = errors.New("photos: not a picture of a source")
)

// Photo is a picture that was found.
type Photo struct {
	// ID is unique among all sources.
	ID     string              `json:"id"`
	Credit recipes.PhotoCredit `json:"credit"`
	// Thumb and Full are addresses for Image.
	Thumb  string `json:"thumb"`
	Full   string `json:"full"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	// Until is when the addresses stop working; nil is never.
	Until *time.Time `json:"until,omitempty"`
}

// Expired reports whether the photo can't be fetched any more.
func (p Photo) Expired(now time.Time) bool { return p.Until != nil && !now.Before(*p.Until) }

// Query is a search.
type Query struct {
	Text string
	// Lang is the language of Text, as a two-letter code.
	Lang string
	// PixabayKey also searches Pixabay.
	PixabayKey string
}

// Result is what a search found.
type Result struct {
	Photos []Photo
	// Searched are the sources that answered, Failed why others did not.
	Searched []Source
	Failed   map[Source]error
}

// Config configures a Service.
type Config struct {
	Fetcher *ai.Fetcher
	// Now defaults to time.Now.
	Now func() time.Time
	// WikimediaAPI, PixabayAPI and ImageHosts are the sites' own unless
	// tests set them.
	WikimediaAPI string
	PixabayAPI   string
	ImageHosts   []string
	// Pause scales the waits between requests; tests make it tiny.
	Pause time.Duration
}

// Service searches the sources.
type Service struct {
	cfg   Config
	agent string

	mu    sync.Mutex
	cache map[cacheKey]cached
	// quotas are the requests each Pixabay key made lately.
	quotas map[keyHash]*quota
	// searchBusy is until when Wikimedia's search is not asked again, and
	// wikiBusy until when nothing of it is.
	searchBusy time.Time
	wikiBusy   time.Time
	// wikiNext is when the next request to Wikimedia may start.
	wikiNext time.Time

	// wikiAPI and wikiMedia hold a place for each request that Wikimedia
	// allows at once.
	wikiAPI   chan struct{}
	wikiMedia chan struct{}
}

type cacheKey struct {
	source      Source
	query, lang string
}

type cached struct {
	photos []Photo
	until  time.Time
}

// New returns a Service.
func New(cfg Config) *Service {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.WikimediaAPI == "" {
		cfg.WikimediaAPI = "https://commons.wikimedia.org/w/api.php"
	}
	if cfg.PixabayAPI == "" {
		cfg.PixabayAPI = "https://pixabay.com/api/"
	}
	if cfg.ImageHosts == nil {
		cfg.ImageHosts = []string{"upload.wikimedia.org", "thumb.wikimedia.org", "pixabay.com", "cdn.pixabay.com"}
	}
	if cfg.Pause == 0 {
		cfg.Pause = 250 * time.Millisecond
	}
	return &Service{cfg: cfg, cache: map[cacheKey]cached{}, quotas: map[keyHash]*quota{},
		// Wikimedia asks for a name, a version and a way to find out more.
		// It says what the software is, not who runs it.
		agent:   "mise/" + buildinfo.Version() + " (https://github.com/raphi011/mise)",
		wikiAPI: make(chan struct{}, 1), wikiMedia: make(chan struct{}, 2)}
}

// Clean is the query as the sources get it: words only, so nothing in it
// works as a search operator.
func Clean(q string) string {
	words := strings.FieldsFunc(q, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsMark(r) && !unicode.IsDigit(r) && r != '-' && r != '\'' && r != '’'
	})
	for i, w := range words {
		words[i] = strings.Trim(w, "-'’")
	}
	words = slices.DeleteFunc(words, func(w string) bool { return w == "" })
	r := []rune(strings.Join(words, " "))
	return strings.TrimSpace(string(r[:min(len(r), MaxQuery)]))
}

// Search asks the sources at once. A source that fails is in the result's
// Failed; the only error is that of ctx.
func (s *Service) Search(ctx context.Context, q Query) (Result, error) {
	q.Text = Clean(q.Text)
	res := Result{Failed: map[Source]error{}}
	if q.Text == "" {
		return res, nil
	}
	sources := []Source{Wikimedia}
	if q.PixabayKey != "" {
		// First, since its pictures are made to be used.
		sources = []Source{Pixabay, Wikimedia}
	}
	found := make([][]Photo, len(sources))
	errs := make([]error, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Go(func() {
			sctx, cancel := context.WithTimeout(ctx, searchTimeout)
			defer cancel()
			found[i], errs[i] = s.source(sctx, src, q)
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	for i, src := range sources {
		if errs[i] != nil {
			res.Failed[src] = errs[i]
			continue
		}
		res.Searched = append(res.Searched, src)
	}
	// In turns, so each source shows its best ones.
	for i := 0; len(res.Photos) < MaxPhotos; i++ {
		more := false
		for _, photos := range found {
			if i < len(photos) && len(res.Photos) < MaxPhotos {
				res.Photos, more = append(res.Photos, photos[i]), true
			}
		}
		if !more {
			break
		}
	}
	return res, nil
}

// source searches one source, or returns what it found lately. The search
// functions say how long their answer is kept.
func (s *Service) source(ctx context.Context, src Source, q Query) ([]Photo, error) {
	key := cacheKey{source: src, query: strings.ToLower(q.Text)}
	search := s.wikimedia
	if src == Pixabay {
		key.lang = pixabayLang(q.Lang)
		search = s.pixabay
	}
	now := s.cfg.Now()
	s.mu.Lock()
	hit, ok := s.cache[key]
	s.mu.Unlock()
	if ok && now.Before(hit.until) {
		return hit.photos, nil
	}
	photos, keep, err := search(ctx, q)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cache) >= cacheSize {
		var next cacheKey
		at := now.Add(cacheTTL)
		for k, c := range s.cache {
			if !c.until.After(at) {
				next, at = k, c.until
			}
		}
		delete(s.cache, next)
	}
	s.cache[key] = cached{photos: photos, until: now.Add(keep)}
	return photos, nil
}

// Image fetches a picture by its Photo.Thumb or Photo.Full. It fails with
// ErrHost for any other host.
func (s *Service) Image(ctx context.Context, address string) (ai.Fetched, error) {
	u, err := ai.ParseURL(address)
	if err != nil || !s.imageHost(u.Hostname()) {
		return ai.Fetched{}, ErrHost
	}
	if strings.HasSuffix(u.Hostname(), ".wikimedia.org") {
		select {
		case s.wikiMedia <- struct{}{}:
			defer func() { <-s.wikiMedia }()
		case <-ctx.Done():
			return ai.Fetched{}, ctx.Err()
		}
	}
	res, err := s.cfg.Fetcher.FetchHTTPSOn(ai.WithUserAgent(ctx, s.agent), address, s.cfg.ImageHosts, ai.KindImage)
	if errors.Is(err, ai.ErrOtherHost) {
		return res, ErrHost
	}
	return res, err
}

func (s *Service) imageHost(host string) bool {
	return slices.ContainsFunc(s.cfg.ImageHosts, func(h string) bool { return strings.EqualFold(h, host) })
}

// imageURL reports whether an address a source gave is one Image fetches.
func (s *Service) imageURL(address string) bool {
	u, err := ai.ParseURL(address)
	return err == nil && u.Scheme == "https" && s.imageHost(u.Hostname())
}

// get fetches a source's answer. It reports failures without the address.
func (s *Service) get(ctx context.Context, address string) (body []byte, retryAfter time.Duration, err error) {
	u, err := ai.ParseURL(address)
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	res, err := s.cfg.Fetcher.FetchHTTPSOn(ai.WithUserAgent(ctx, s.agent), address, []string{u.Hostname()}, ai.KindJSON)
	if se := (*ai.StatusError)(nil); errors.As(err, &se) {
		switch se.Code {
		case 429, 503:
			return nil, max(se.RetryAfter, time.Minute), ErrBusy
		case 400, 401, 403:
			return nil, 0, ErrKey
		}
	}
	if err != nil {
		return nil, 0, ErrUnavailable
	}
	return res.Body, 0, nil
}

func wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ErrUnavailable
	}
}

// shorten cuts s to n characters.
func shorten(s string, n int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return strings.TrimSpace(string(r[:n-1])) + "…"
	}
	return s
}

// usable reports whether a picture's size suits the recipe page.
func usable(width, height int) bool {
	return width >= minWidth && height >= minHeight && width <= 5*height/2 && 3*height <= 5*width
}

// landscapeFirst moves upright pictures behind the others.
func landscapeFirst(photos []Photo) {
	slices.SortStableFunc(photos, func(a, b Photo) int {
		up := func(p Photo) int {
			if p.Height > p.Width {
				return 1
			}
			return 0
		}
		return up(a) - up(b)
	})
}
