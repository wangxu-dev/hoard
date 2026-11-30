package douyin

import (
	"fmt"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

// Engine manages the hidden Douyin WebView and its session state.
// Lock hierarchy: opMu -> mygo main thread -> mu.
// opMu serializes window lifecycle transitions and is never taken by main-thread callbacks.
// mu is a leaf lock protecting douyin, sess, domReady, and readyAt; it must never be held across mygo calls.
type Engine struct {
	opMu     sync.Mutex
	mu       sync.Mutex
	douyin   *mygo.Window
	sess     *mygo.Session
	domReady bool
	// readyAt is when the current document last passed the full readiness gate.
	readyAt time.Time
	// readPage is an optional test hook overriding Status()'s main-thread page queries.
	readPage func(*mygo.Window) (url string, loading bool)
}

func (a *Engine) UseSession(name string, show bool) error {
	if name == "" {
		return fmt.Errorf("SESSION_REQUIRED")
	}
	a.opMu.Lock()
	defer a.opMu.Unlock()

	a.mu.Lock()
	old := a.douyin
	a.douyin = nil
	a.domReady = false
	a.readyAt = time.Time{}
	a.sess = nil
	a.mu.Unlock()

	if old != nil {
		old.Close()
	}
	sess := mygo.NewSession(name)

	a.mu.Lock()
	a.sess = sess
	a.mu.Unlock()

	return a.ensureWindow(show)
}

func (a *Engine) Close() {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	a.mu.Lock()
	win := a.douyin
	a.douyin = nil
	a.domReady = false
	a.readyAt = time.Time{}
	a.mu.Unlock()

	if win != nil {
		win.Close()
	}
}

func (a *Engine) ClearSession(name string) error {
	return mygo.NewSession(name).ClearData(mygo.SiteDataAll)
}

func (a *Engine) ensureWindow(show bool) error {
	a.mu.Lock()
	win, sess := a.douyin, a.sess
	a.mu.Unlock()

	if win != nil {
		if show {
			win.Show()
			win.Focus()
		}
		return nil
	}
	if sess == nil {
		return fmt.Errorf("SESSION_REQUIRED")
	}

	win = mygo.NewWindow(mygo.WindowOptions{
		Title:     "抖音登录",
		Width:     1100,
		Height:    800,
		MinWidth:  640,
		MinHeight: 480,
		Hidden:    !show,
		URL:       "about:blank",
		Page: mygo.PageOptions{
			Untrusted:       true,
			PreloadScript:   `document.addEventListener('play', e => { if (e.target instanceof HTMLMediaElement) { e.target.muted = true; e.target.pause(); } }, true);`,
			Session:         sess,
			SwipeNavigation: true,
		},
	})
	win.Page().OnWillNavigate(func(event *mygo.NavigateEvent) {
		if !douyinNavigationAllowed(event.URL) {
			log.Printf("[hoard:douyin] navigation refused page=%s", loginPageClass(event.URL))
			event.PreventDefault()
		}
	})
	win.Page().OnRenderProcessGone(func(_ string) { log.Print("[hoard:douyin] web content process exited") })
	win.Page().OnDidFailLoad(func(err *mygo.LoadError) { log.Printf("[hoard:douyin] page load failed code=%d", err.Code) })
	win.Page().SetAudioMuted(true)
	win.Page().OnDOMReady(func() {
		parsed, err := url.Parse(win.Page().URL())
		if err != nil || parsed.Scheme != "https" || (parsed.Hostname() != "douyin.com" && !strings.HasSuffix(parsed.Hostname(), ".douyin.com")) {
			return
		}
		a.mu.Lock()
		if a.douyin == win {
			a.domReady = true
			a.readyAt = time.Time{}
		}
		a.mu.Unlock()
	})
	win.OnClosed(func() {
		a.mu.Lock()
		if a.douyin == win {
			a.douyin = nil
			a.domReady = false
			a.readyAt = time.Time{}
		}
		a.mu.Unlock()
	})

	a.mu.Lock()
	a.douyin = win
	a.domReady = false
	a.readyAt = time.Time{}
	a.mu.Unlock()

	if err := win.Page().LoadURL("https://www.douyin.com/user/self"); err != nil {
		log.Print("[hoard:douyin] initial navigation request failed")
	}
	return nil
}

func douyinNavigationAllowed(raw string) bool {
	if raw == "about:blank" {
		return true
	}
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.User == nil && u.Port() == "" && (u.Hostname() == "douyin.com" || strings.HasSuffix(u.Hostname(), ".douyin.com"))
}

// loginPageClass records only a fixed category, never account paths or query values.
func loginPageClass(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "invalid"
	}
	if u.Scheme == "about" {
		return "blank"
	}
	if u.Scheme != "https" || (u.Hostname() != "douyin.com" && !strings.HasSuffix(u.Hostname(), ".douyin.com")) {
		return "external"
	}
	switch u.Path {
	case "/":
		return "home"
	case "/user/self":
		return "self"
	}
	return "douyin_other"
}

func (a *Engine) OpenDouyin() (Status, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	if err := a.ensureWindow(true); err != nil {
		return Status{}, err
	}
	return a.Status(), nil
}

func (a *Engine) EnsureSession() (Status, error) {
	a.opMu.Lock()
	defer a.opMu.Unlock()

	if err := a.ensureWindow(false); err != nil {
		return Status{}, err
	}
	return a.Status(), nil
}

func (a *Engine) CookiePresent() bool {
	a.mu.Lock()
	sess := a.sess
	a.mu.Unlock()
	if sess == nil {
		return false
	}
	cookies, err := sess.Cookies.List(mygo.CookieFilter{URL: "https://www.douyin.com/"})
	if err != nil {
		return false
	}
	for _, cookie := range cookies {
		switch strings.ToLower(cookie.Name) {
		case "sessionid", "sessionid_ss", "sid_tt", "uid_tt":
			return true
		}
	}
	return false
}

func (a *Engine) ShowDouyin() error {
	a.mu.Lock()
	win := a.douyin
	a.mu.Unlock()
	if win == nil {
		return fmt.Errorf("未打开抖音")
	}
	win.Show()
	win.Focus()
	return nil
}

func (a *Engine) HideDouyin() {
	a.mu.Lock()
	win := a.douyin
	a.mu.Unlock()
	if win != nil {
		win.Hide()
	}
}

func (a *Engine) Status() Status {
	a.mu.Lock()
	win, ready, readPage := a.douyin, a.domReady, a.readPage
	a.mu.Unlock()
	if win == nil {
		return Status{}
	}
	var currentURL string
	var loading bool
	if readPage != nil {
		currentURL, loading = readPage(win)
	} else {
		page := win.Page()
		currentURL, loading = page.URL(), page.IsLoading()
	}
	return Status{Open: true, Ready: ready, URL: currentURL, Loading: loading}
}

func (a *Engine) page() (*mygo.Page, error) {
	a.mu.Lock()
	win, ready := a.douyin, a.domReady
	a.mu.Unlock()
	if win == nil || !ready {
		return nil, fmt.Errorf("PAGE_NOT_READY")
	}
	return win.Page(), nil
}
