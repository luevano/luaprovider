package luaprovider

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/luevano/libmangal/logger"
)

// testShared is a browser shared by the providers' Contexts, like mangoprovider's.
type testShared struct {
	mu       sync.Mutex
	browser  *rod.Browser
	launches int
	held     int
	closed   int
}

func (s *testShared) newContext(*logger.ProviderLogger) HeadlessContext {
	return &testContext{shared: s}
}

type testContext struct {
	shared    *testShared
	incognito *rod.Browser
}

func (c *testContext) Acquire(context.Context) (*rod.Browser, func(), error) {
	s := c.shared
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.browser == nil {
		s.browser = rod.New().ControlURL(launcher.New().MustLaunch()).MustConnect()
		s.launches++
	}
	if c.incognito == nil {
		c.incognito = s.browser.MustIncognito()
	}
	s.held++
	return c.incognito, sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.held--
	}), nil
}

func (c *testContext) Close() error {
	c.shared.mu.Lock()
	defer c.shared.mu.Unlock()
	c.shared.closed++
	if c.incognito == nil {
		return nil
	}
	return c.incognito.Close()
}

const headlessScript = `
local sdk = require("sdk")
function SearchMangas(query)
	local browser = sdk.headless.browser()
	if query == "close" then
		browser:close()
		return {}
	end
	local page = browser:page(query)
	local text = page:element("#c"):html()
	page:close()
	return {{id = "1", title = text, url = query}}
end
`

// the injected Context: shared by the providers (one launch), a context each, held only
// while a call uses it, disposed by browser:close() and with the provider
func TestHeadlessInjected(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}
	shared := &testShared{}
	defer func() {
		if shared.browser != nil {
			shared.browser.MustClose()
		}
	}()
	var heldDuringCall []int
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		shared.mu.Lock()
		heldDuringCall = append(heldDuringCall, shared.held)
		shared.mu.Unlock()
		if r.URL.Path == "/set" {
			http.SetCookie(w, &http.Cookie{Name: "set", Value: "1"})
		}
		fmt.Fprintf(w, `<p id="c">%s</p>`, r.Header.Get("Cookie"))
	}))
	defer site.Close()

	options := DefaultOptions()
	options.Headless = shared.newContext
	script := headlessScript + "function MangaVolumes" + strings.SplitN(testScript, "function MangaVolumes", 2)[1]
	one, other := loadTestProviderWith(t, script, options), loadTestProviderWith(t, script, options)

	search := func(p *provider, query string) string {
		t.Helper()
		mangas, err := p.SearchMangas(context.Background(), query)
		if err != nil {
			t.Fatal(err)
		}
		if len(mangas) == 0 {
			return ""
		}
		return mangas[0].Info().Title
	}
	search(one, site.URL+"/set")
	if got := search(one, site.URL+"/page"); !strings.Contains(got, "set=1") {
		t.Errorf("the provider's cookie is missing: %s", got)
	}
	if got := search(other, site.URL+"/page"); strings.Contains(got, "set=1") {
		t.Errorf("another provider's cookie leaked: %s", got)
	}
	shared.mu.Lock()
	launches, held := shared.launches, shared.held
	shared.mu.Unlock()
	if launches != 1 {
		t.Errorf("%d launches, want 1", launches)
	}
	if held != 0 {
		t.Errorf("held by %d after the calls ended", held)
	}
	for _, n := range heldDuringCall {
		if n != 1 {
			t.Errorf("held by %v during the calls, want 1 each", heldDuringCall)
			break
		}
	}

	search(one, "close")
	if shared.closed != 1 {
		t.Errorf("browser:close() closed %d contexts, want 1", shared.closed)
	}
	// a new context, the cookie went with the old one
	if got := search(one, site.URL+"/page"); strings.Contains(got, "set=1") {
		t.Errorf("the closed context's cookie is still there: %s", got)
	}
	one.Close()
	other.Close()
	if shared.closed != 3 || shared.held != 0 {
		t.Errorf("%d closed, %d held after the providers closed, want 3 and 0", shared.closed, shared.held)
	}
}

// without an injected Context the provider launches its own browser
func TestHeadlessOwn(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `<p id="c">own</p>`)
	}))
	defer site.Close()
	p := loadTestProvider(t, headlessScript+"function MangaVolumes"+strings.SplitN(testScript, "function MangaVolumes", 2)[1])
	mangas, err := p.SearchMangas(context.Background(), site.URL)
	if err != nil {
		t.Fatal(err)
	}
	if got := mangas[0].Info().Title; !strings.Contains(got, "own") {
		t.Errorf("got %q", got)
	}
}
