// Package photostest is a fake Wikimedia Commons and Pixabay for tests.
package photostest

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/ai"
	"github.com/raphi011/mise/internal/photos"
)

// Key is the key the fake Pixabay accepts.
const Key = "1234567-secretsecretsecret"

// Sites are the fake servers: both APIs and their pictures on one host.
type Sites struct {
	*httptest.Server
	mu       sync.Mutex
	requests []*http.Request
	// Wikimedia answers its API and Pixabay Pixabay's; tests replace them.
	wikimedia, pixabay func(q url.Values) (status int, body any)
	picture            func(path string)
	other              *httptest.Server
	otherConns         int
}

// Redirect is an answer that leads to another address.
type Redirect string

// New starts the sites. Commons has six photos of anything but "nothing",
// and Pixabay four.
func New(t testing.TB) *Sites {
	t.Helper()
	s := &Sites{}
	s.wikimedia = func(q url.Values) (int, any) {
		if strings.HasPrefix(q.Get("gsrsearch"), "nothing") {
			return 200, map[string]any{"batchcomplete": true}
		}
		var pages []any
		for i := range 6 {
			pages = append(pages, s.File(i+1, nil))
		}
		return 200, Pages(pages...)
	}
	s.pixabay = func(q url.Values) (int, any) {
		if q.Get("key") != Key {
			return 400, "[ERROR 400] Invalid or missing API key"
		}
		if q.Get("q") == "nothing" {
			return 200, map[string]any{"hits": []any{}}
		}
		var hits []any
		for i := range 4 {
			hits = append(hits, s.Hit(i+1))
		}
		return 200, map[string]any{"hits": hits}
	}
	s.other = httptest.NewUnstartedServer(http.NotFoundHandler())
	s.other.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.otherConns++
		}
	}
	s.other.StartTLS()
	t.Cleanup(s.other.Close)
	s.Server = httptest.NewTLSServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.Close)
	return s
}

// OnWikimedia and OnPixabay replace a site's answers. A status of 0 is 200.
func (s *Sites) OnWikimedia(f func(q url.Values) (int, any)) { s.set(&s.wikimedia, f) }

// OnPixabay is OnWikimedia for Pixabay.
func (s *Sites) OnPixabay(f func(q url.Values) (int, any)) { s.set(&s.pixabay, f) }

// OnPicture runs f before a picture is sent.
func (s *Sites) OnPicture(f func(path string)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.picture = f
}

// Elsewhere is an address on another host the fetcher could reach, and
// ElsewhereConns how many connections that host got.
func (s *Sites) Elsewhere() string {
	return strings.Replace(s.other.URL, "127.0.0.1", "localhost", 1) + "/"
}

// ElsewhereConns is described at Elsewhere.
func (s *Sites) ElsewhereConns() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.otherConns
}

func (s *Sites) set(at *func(url.Values) (int, any), f func(url.Values) (int, any)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*at = f
}

// Requests returns the requests so far whose path starts with prefix.
func (s *Sites) Requests(prefix string) []*http.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(s.requests), func(r *http.Request) bool { return !strings.HasPrefix(r.URL.Path, prefix) })
}

// Service searches the fake sites.
func (s *Sites) Service(now func() time.Time) *photos.Service {
	pool := x509.NewCertPool()
	pool.AddCert(s.Certificate())
	port := netip.MustParseAddrPort(s.Listener.Addr().String()).Port()
	other := netip.MustParseAddrPort(s.other.Listener.Addr().String()).Port()
	f := ai.NewFetcher().AllowForTest(func(ap netip.AddrPort) bool {
		return ap.Addr().IsLoopback() && (ap.Port() == port || ap.Port() == other)
	}, 5*time.Second).TrustForTest(pool)
	return photos.New(photos.Config{Fetcher: f, Now: now, Pause: time.Millisecond,
		WikimediaAPI: s.URL + "/w/api.php", PixabayAPI: s.URL + "/api/", ImageHosts: []string{"127.0.0.1"}})
}

func (s *Sites) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r)
	wikimedia, pixabay, onPicture := s.wikimedia, s.pixabay, s.picture
	s.mu.Unlock()
	var status int
	var body any
	switch {
	case r.URL.Path == "/w/api.php":
		status, body = wikimedia(r.URL.Query())
	case r.URL.Path == "/api/":
		status, body = pixabay(r.URL.Query())
	case strings.HasPrefix(r.URL.Path, "/pics/"):
		if onPicture != nil {
			onPicture(r.URL.Path)
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(picture(r.URL.Path))
		return
	default:
		http.NotFound(w, r)
		return
	}
	if to, ok := body.(Redirect); ok {
		http.Redirect(w, r, string(to), http.StatusFound)
		return
	}
	if text, ok := body.(string); ok {
		w.WriteHeader(max(status, 200))
		_, _ = w.Write([]byte(text))
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "120")
	}
	w.WriteHeader(max(status, 200))
	_ = json.NewEncoder(w).Encode(body)
}

// picture is a small JPEG, with colours of its own per path.
func picture(path string) []byte {
	sum := 0
	for _, r := range path {
		sum = sum*31 + int(r)
	}
	img := image.NewRGBA(image.Rect(0, 0, 160, 120))
	for y := range 120 {
		for x := range 160 {
			c := color.RGBA{uint8(150 + sum%100), uint8(80 + sum/7%120), uint8(40 + sum/3%80), 255}
			if dx, dy := x-80, y-60; dx*dx+dy*dy < 45*45 {
				c = color.RGBA{uint8(200 + sum%50), uint8(120 + sum/5%100), uint8(60 + sum/11%60), 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	_ = jpeg.Encode(&b, img, nil)
	return b.Bytes()
}

// Pages is an answer of Commons with files.
func Pages(files ...any) map[string]any {
	return map[string]any{"batchcomplete": true, "query": map[string]any{"pages": files}}
}

// Busy is Commons' answer while its search has too much to do.
func Busy() map[string]any {
	return map[string]any{"error": map[string]any{"code": "cirrussearch-too-busy-error", "info": "Search is currently too busy. Please try again later."}}
}

// File is a CC BY-SA photo on Commons. change may alter its imageinfo, whose
// metadata is in "extmetadata".
func (s *Sites) File(id int, change func(info, meta map[string]any)) map[string]any {
	meta := map[string]any{}
	for k, v := range map[string]string{"License": "cc-by-sa-4.0", "LicenseShortName": "CC BY-SA 4.0", "LicenseUrl": "https://creativecommons.org/licenses/by-sa/4.0",
		"Artist": fmt.Sprintf(`<a href="//commons.wikimedia.org/wiki/User:Cook%d" title="x">Cook &amp; Co %d</a>`, id, id), "Restrictions": "", "Categories": "Lasagne|Self-published work"} {
		meta[k] = map[string]any{"value": v}
	}
	info := map[string]any{"width": 4000, "height": 3000, "mime": "image/jpeg", "extmetadata": meta,
		"url": fmt.Sprintf("%s/pics/full/Lasagne_%d.jpg?utm_source=x", s.URL, id), "thumburl": fmt.Sprintf("%s/pics/thumb/Lasagne_%d.jpg/500px-Lasagne_%d.jpg?utm_source=x", s.URL, id, id),
		"descriptionurl": fmt.Sprintf("https://commons.wikimedia.org/wiki/File:Lasagne_%d.jpg", id)}
	if change != nil {
		change(info, meta)
	}
	return map[string]any{"pageid": id, "title": fmt.Sprintf("File:Lasagne %d.jpg", id), "index": id, "imageinfo": []any{info}}
}

// Hit is a photo on Pixabay.
func (s *Sites) Hit(id int) map[string]any {
	return map[string]any{"id": id, "pageURL": fmt.Sprintf("https://pixabay.com/photos/lasagna-%d/", id), "tags": "lasagna, pasta", "type": "photo",
		"webformatURL": fmt.Sprintf("%s/pics/get/p%d_640.jpg", s.URL, id), "largeImageURL": fmt.Sprintf("%s/pics/get/p%d_1280.jpg", s.URL, id),
		"imageWidth": 5000, "imageHeight": 3300, "user_id": 77, "user": "Pix Cook"}
}
