package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/raphi011/mise/internal/auth"
	"github.com/raphi011/mise/internal/config"
	"github.com/raphi011/mise/internal/store"
	"github.com/raphi011/mise/internal/store/storetest"
)

// A small driver for an installed Chrome, over the DevTools protocol on a
// pipe: no port, no library. Tests run only with MISE_TEST_BROWSER set.

// chromePaths are where Chrome or Chromium may be.
var chromePaths = []string{
	"google-chrome", "google-chrome-stable", "chromium", "chromium-browser",
	"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
	"/Applications/Chromium.app/Contents/MacOS/Chromium",
}

// chrome is one running browser. Each test gets a context of its own in it,
// with separate cookies, storage and service workers.
type chrome struct {
	in      io.Writer
	mu      sync.Mutex // guards in and waiting
	waiting map[int]chan cdpMessage
	id      atomic.Int64
	gone    chan struct{}
}

type cdpMessage struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// startChrome runs Chrome with a temporary profile until the test ends, or
// skips the test.
func startChrome(t *testing.T) *chrome {
	t.Helper()
	path := os.Getenv("MISE_TEST_BROWSER")
	switch path {
	case "":
		t.Skip("browser tests: set MISE_TEST_BROWSER=1 to run them in an installed Chrome, or to its path")
	case "1":
		path = ""
		for _, p := range chromePaths {
			if found, err := exec.LookPath(p); err == nil {
				path = found
				break
			}
		}
		if path == "" {
			t.Skip("browser tests: no Chrome or Chromium found; set MISE_TEST_BROWSER to its path")
		}
	}
	profile, err := os.MkdirTemp("", "mise-chrome-")
	if err != nil {
		t.Fatal(err)
	}
	theirIn, ourOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ourIn, theirOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, path, "--headless=new", "--remote-debugging-pipe", "--user-data-dir="+profile,
		"--no-first-run", "--no-default-browser-check", "--disable-background-networking", "--disable-component-update",
		"--disable-sync", "--use-mock-keychain", "--password-store=basic", "about:blank")
	cmd.ExtraFiles = []*os.File{theirIn, theirOut} // 3 and 4
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatalf("start %s: %v", path, err)
	}
	_, _ = theirIn.Close(), theirOut.Close()
	c := &chrome{in: ourOut, waiting: map[int]chan cdpMessage{}, gone: make(chan struct{})}
	go c.read(ourIn)
	t.Cleanup(func() {
		// Asked to close, Chrome ends its helper processes too.
		_ = c.send("Browser.close", nil, "", nil)
		select {
		case <-c.gone:
		case <-time.After(5 * time.Second):
		}
		cancel()
		_ = cmd.Wait()
		_, _ = ourOut.Close(), ourIn.Close()
		// Helpers may write a last file while the profile goes.
		for range 20 {
			if os.RemoveAll(profile) == nil {
				break
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	return c
}

func (c *chrome) read(r io.Reader) {
	defer close(c.gone)
	br := bufio.NewReader(r)
	for {
		raw, err := br.ReadBytes(0)
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(raw[:len(raw)-1], &m) != nil || m.ID == 0 {
			continue // an event
		}
		c.mu.Lock()
		ch := c.waiting[m.ID]
		delete(c.waiting, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- m
		}
	}
}

// send calls a DevTools method and decodes its result into out.
func (c *chrome) send(method string, params any, session string, out any) error {
	if params == nil {
		params = map[string]any{}
	}
	id, ch := int(c.id.Add(1)), make(chan cdpMessage, 1)
	msg := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		msg["sessionId"] = session
	}
	raw, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.waiting[id] = ch
	_, err = c.in.Write(append(raw, 0))
	c.mu.Unlock()
	if err != nil {
		return err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return fmt.Errorf("%s: %s", method, m.Error.Message)
		}
		if out == nil {
			return nil
		}
		return json.Unmarshal(m.Result, out)
	case <-c.gone:
		return errors.New("chrome ended")
	case <-time.After(30 * time.Second):
		return fmt.Errorf("%s: no answer", method)
	}
}

type gate func(w http.ResponseWriter, r *http.Request, mise http.Handler)

// site is a server with what may stand between it and the browser.
type site struct {
	*httptest.Server
	mise *Server
	db   *store.DB
	gate atomic.Pointer[gate]
	mu   sync.Mutex
	log  []string // requests as "METHOD path?query"
}

func newSite(t *testing.T) *site {
	t.Helper()
	st := &site{db: storetest.SQLite(t)}
	s := newServer(t, config.Config{}, st.db, slog.New(slog.DiscardHandler))
	mise := s.Handler()
	st.mise = s
	st.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st.mu.Lock()
		st.log = append(st.log, r.Method+" "+r.URL.RequestURI())
		st.mu.Unlock()
		if g := st.gate.Load(); g != nil {
			(*g)(w, r, mise)
			return
		}
		mise.ServeHTTP(w, r)
	}))
	t.Cleanup(func() {
		st.CloseClientConnections()
		st.Close()
		s.Wait()
	})
	return st
}

// through sends requests through g, which answers or passes them to mise.
func (st *site) through(g gate) { st.gate.Store(&g) }

// down makes the server unreachable, up brings it back.
func (st *site) down() {
	st.through(func(http.ResponseWriter, *http.Request, http.Handler) { panic(http.ErrAbortHandler) })
	st.CloseClientConnections()
}

func (st *site) up() { st.gate.Store(nil) }

// count returns how many requests so far start with prefix.
func (st *site) count(prefix string) int {
	st.mu.Lock()
	defer st.mu.Unlock()
	n := 0
	for _, l := range st.log {
		if strings.HasPrefix(l, prefix) {
			n++
		}
	}
	return n
}

// device is one browser context: someone's phone or laptop.
type device struct {
	t   *testing.T
	c   *chrome
	st  *site
	ctx string
}

func (c *chrome) device(t *testing.T, st *site) *device {
	t.Helper()
	d := &device{t: t, c: c, st: st}
	var out struct{ BrowserContextID string }
	d.must(c.send("Target.createBrowserContext", nil, "", &out))
	d.ctx = out.BrowserContextID
	t.Cleanup(func() { _ = c.send("Target.disposeBrowserContext", map[string]any{"browserContextId": d.ctx}, "", nil) })
	return d
}

func (d *device) must(err error) {
	d.t.Helper()
	if err != nil {
		d.t.Fatal(err)
	}
}

// signIn gives the device a session of its own.
func (d *device) signIn(username, password string) {
	d.t.Helper()
	b := newBrowser(d.t, d.st.URL)
	b.post("/signin", url.Values{"username": {username}, "password": {password}}).expect(d.t, "sign in", http.StatusSeeOther)
	u, err := url.Parse(d.st.URL)
	d.must(err)
	for _, c := range b.c.Jar.Cookies(u) {
		if c.Name == auth.CookieName {
			d.must(d.c.send("Storage.setCookies", map[string]any{"browserContextId": d.ctx, "cookies": []map[string]any{
				{"name": c.Name, "value": c.Value, "url": d.st.URL, "httpOnly": true, "sameSite": "Lax"},
			}}, "", nil))
			return
		}
	}
	d.t.Fatal("no session cookie")
}

// tab is one page of a device, as wide as a phone.
type tab struct {
	*device
	target, session string
}

func (d *device) tab() *tab {
	d.t.Helper()
	tb := &tab{device: d}
	var target struct{ TargetID string }
	d.must(d.c.send("Target.createTarget", map[string]any{"url": "about:blank", "browserContextId": d.ctx}, "", &target))
	tb.target = target.TargetID
	var session struct{ SessionID string }
	d.must(d.c.send("Target.attachToTarget", map[string]any{"targetId": tb.target, "flatten": true}, "", &session))
	tb.session = session.SessionID
	tb.width(375, 812)
	d.must(d.c.send("Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}, tb.session, nil))
	return tb
}

func (tb *tab) width(w, h int) {
	tb.t.Helper()
	tb.must(tb.c.send("Emulation.setDeviceMetricsOverride",
		map[string]any{"width": w, "height": h, "deviceScaleFactor": 1, "mobile": w < 768}, tb.session, nil))
}

func (tb *tab) close() {
	tb.t.Helper()
	tb.must(tb.c.send("Target.closeTarget", map[string]any{"targetId": tb.target}, "", nil))
}

// eval runs the body of an async function in the page.
func (tb *tab) eval(js string, out any) error {
	var res struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	err := tb.c.send("Runtime.evaluate", map[string]any{
		"expression": "(async () => {" + js + "\n})()", "awaitPromise": true, "returnByValue": true, "userGesture": true,
	}, tb.session, &res)
	if err != nil {
		return err
	}
	if e := res.ExceptionDetails; e != nil {
		return fmt.Errorf("%s %s", e.Text, e.Exception.Description)
	}
	if out == nil || res.Result.Value == nil {
		return nil
	}
	return json.Unmarshal(res.Result.Value, out)
}

func (tb *tab) do(js string) {
	tb.t.Helper()
	if err := tb.eval(js, nil); err != nil {
		tb.t.Fatalf("%s\n%v", js, err)
	}
}

func (tb *tab) str(expr string) string {
	tb.t.Helper()
	var s string
	if err := tb.eval("return String("+expr+")", &s); err != nil {
		tb.t.Fatalf("%s\n%v", expr, err)
	}
	return s
}

// is reports whether a JavaScript expression holds within wait.
func (tb *tab) is(expr string, wait time.Duration) bool {
	for end := time.Now().Add(wait); ; time.Sleep(50 * time.Millisecond) {
		var ok bool
		if err := tb.eval("return Boolean("+expr+")", &ok); err == nil && ok {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

// want fails unless expr holds soon.
func (tb *tab) want(what, expr string) {
	tb.t.Helper()
	if !tb.is(expr, 30*time.Second) {
		tb.t.Fatalf("%s: not so: %s\nat %s: %s", what, expr, tb.str("location.href"), tb.str("document.body.innerText.slice(0, 600)"))
	}
}

// open loads a page and waits until its scripts run.
func (tb *tab) open(path string) {
	tb.t.Helper()
	tb.do("window.old = true")
	tb.must(tb.c.send("Page.navigate", map[string]any{"url": tb.st.URL + path}, tb.session, nil))
	tb.want("open "+path, "!window.old && document.readyState === 'complete' && (window.mise?.queueing() || !document.documentElement.dataset.viewer)")
}

// key presses a key such as "Enter".
func (tb *tab) key(name, text string) {
	tb.t.Helper()
	for _, typ := range []string{"keyDown", "keyUp"} {
		p := map[string]any{"type": typ, "key": name, "code": name, "windowsVirtualKeyCode": 13}
		if typ == "keyDown" {
			p["text"] = text
		}
		tb.must(tb.c.send("Input.dispatchKeyEvent", p, tb.session, nil))
	}
}
