package headless

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/luevano/luaprovider/util"
	lua "github.com/yuin/gopher-lua"
)

// own: The library with the provider's own browser, and what ends a call.
func own(t *testing.T, L *lua.LState) (endCall func(), tracked *[]io.Closer) {
	t.Helper()
	tracked = &[]io.Closer{}
	L.SetGlobal("headless", NewLib(Options{
		Track:     func(c io.Closer) { *tracked = append(*tracked, c) },
		Log:       t.Logf,
		AfterCall: func(fn func()) { endCall = fn },
	}).Value(L))
	L.SetContext(context.Background())
	t.Cleanup(func() {
		for _, c := range *tracked {
			_ = c.Close()
		}
	})
	return endCall, tracked
}

// ownOf: The provider's own browser behind the script's.
func ownOf(L *lua.LState, name string) *ownBrowser {
	return L.GetGlobal(name).(*lua.LUserData).Value.(*browser).ctx.(*ownBrowser)
}

func TestBrowserCloseCleansUp(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}

	L := lua.NewState()
	defer L.Close()
	_, tracked := own(t, L)
	if err := L.DoString(`browser = headless.browser() again = headless.browser()`); err != nil {
		t.Fatal(err)
	}
	b := L.GetGlobal("browser").(*lua.LUserData).Value.(*browser)
	if again := L.GetGlobal("again").(*lua.LUserData).Value.(*browser); again != b {
		t.Error("a second headless.browser() should return the live browser")
	}
	first := ownOf(L, "browser")
	dir := first.launcher.Get(flags.UserDataDir)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("user data dir: %v", err)
	}
	if len(*tracked) != 1 || (*tracked)[0] != io.Closer(b) {
		t.Fatalf("the browser should be tracked, got %v", *tracked)
	}

	if err := L.DoString(`browser:close()`); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("user data dir %s left behind: %v", dir, err)
	}
	// closed again with the provider
	if err := (*tracked)[0].Close(); err != nil {
		t.Errorf("second close: %v", err)
	}

	if err := L.DoString(`after = headless.browser()`); err != nil {
		t.Fatal(err)
	}
	if ownOf(L, "after") == first || len(*tracked) != 1 {
		t.Error("after close, headless.browser() should start a new browser")
	}
}

// the own browser is closed once unused for idleTimeout, never while a call holds it, and
// started again by the next call
func TestOwnIdleClose(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}
	defer func(timeout time.Duration) { idleTimeout = timeout }(idleTimeout)
	idleTimeout = 300 * time.Millisecond

	L := lua.NewState()
	defer L.Close()
	endCall, _ := own(t, L)
	if err := L.DoString(`browser = headless.browser()`); err != nil {
		t.Fatal(err)
	}
	o := ownOf(L, "browser")
	o.mu.Lock()
	dir := o.launcher.Get(flags.UserDataDir)
	o.mu.Unlock()
	time.Sleep(2 * idleTimeout)
	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("closed while a call holds it: %v", err)
	}

	endCall()
	time.Sleep(2 * idleTimeout)
	o.mu.Lock()
	closed := o.browser == nil
	o.mu.Unlock()
	if !closed {
		t.Fatal("the idle browser wasn't closed")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("user data dir %s left behind: %v", dir, err)
	}

	if err := L.DoString(`headless.browser()`); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.browser == nil {
		t.Error("the next call should start it again")
	}
}

func TestPages(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Path == "/slow" {
			<-r.Context().Done()
			return
		}
		if r.URL.Path == "/other" {
			fmt.Fprint(w, `<p id="other">other page</p>`)
			return
		}
		fmt.Fprint(w, `<input id="in"><button id="b" onclick="document.getElementById('out').textContent = document.getElementById('in').value">go</button><p id="out"></p>`)
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	var tracked []io.Closer
	defer func() {
		for _, c := range tracked {
			c.Close()
		}
	}()
	var loads []string
	debug := func(format string, a ...any) { loads = append(loads, fmt.Sprintf(format, a...)) }
	L.SetGlobal("headless", Lib(func(c io.Closer) { tracked = append(tracked, c) }, t.Logf, func(context.Context, string) {}, debug).Value(L))
	L.SetContext(context.Background())
	err := L.DoString(fmt.Sprintf(`
browser = headless.browser()
local page = browser:page(%[1]q)
page:element("#in"):input("typed")
page:element("#b"):click()
assert(page:element("#out"):html() == '<p id="out">typed</p>', "click: " .. page:element("#out"):html())
assert(page:element("#missing") == nil, "missing element")
page:navigate(%[1]q .. "/other")
assert(page:html():find("other page"), "navigate")
page:close()
`, server.URL))
	if err != nil {
		t.Fatal(err)
	}
	if len(loads) != 2 || !strings.HasPrefix(loads[0], "GET "+server.URL+" headless ") || !strings.HasPrefix(loads[1], "GET "+server.URL+"/other headless ") {
		t.Errorf("wanted the page and navigate loads logged, got %q", loads)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	time.AfterFunc(200*time.Millisecond, cancel)
	L.SetContext(ctx)
	err = util.GoError(L.DoString(fmt.Sprintf(`browser:page(%q)`, server.URL+"/slow")))
	if !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled page: wanted context.Canceled in the chain, got %v", err)
	}
}

func TestCrashedBrowserIsReplaced(t *testing.T) {
	if testing.Short() || launcher.NewBrowser().Validate() != nil {
		t.Skip("needs rod's chromium already downloaded")
	}

	L := lua.NewState()
	defer L.Close()
	endCall, _ := own(t, L)
	if err := L.DoString(`browser = headless.browser()`); err != nil {
		t.Fatal(err)
	}
	o := ownOf(L, "browser")
	o.mu.Lock()
	crashed := o.browser
	o.launcher.Kill()
	o.mu.Unlock()
	endCall()

	if err := L.DoString(`headless.browser()`); err != nil {
		t.Fatal(err)
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.browser == nil || o.browser == crashed {
		t.Error("a crashed browser should be replaced by a new one")
	}
}
