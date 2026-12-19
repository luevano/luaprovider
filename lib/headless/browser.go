package headless

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/launcher"
	"github.com/go-rod/rod/lib/launcher/flags"
	"github.com/go-rod/rod/lib/proto"
	"github.com/luevano/luaprovider/util"
	lua "github.com/yuin/gopher-lua"
)

const browserTypeName = libName + "_browser"

// Context is a provider's headless browser, e.g. a context of its own in a browser shared
// with other providers.
type Context interface {
	// Acquire returns the browser, launched if needed; it's used until release is called
	// (more than once is fine), e.g. not closed for being idle. ctx cancels the launch, not
	// the launched browser.
	Acquire(ctx context.Context) (browser *rod.Browser, release func(), err error)
	// Close disposes it, Acquire fails after it.
	Close() error
}

// browser is the script's headless browser: a Context, acquired by the call that uses it and
// released when the call ends.
type browser struct {
	newContext func() Context
	track      func(io.Closer)
	tracked    bool

	// nil until used, and once closed
	ctx Context
	// acquired by the running call
	current *rod.Browser
	release func()
}

// get: The browser for the running call, acquired on its first use (a new Context after
// Close).
func (b *browser) get(ctx context.Context) (*rod.Browser, error) {
	if b.current != nil {
		return b.current, nil
	}
	if b.ctx == nil {
		b.ctx = b.newContext()
		if !b.tracked {
			b.track(b)
			b.tracked = true
		}
	}
	current, release, err := b.ctx.Acquire(ctx)
	if err != nil {
		return nil, err
	}
	b.current, b.release = current, release
	return current, nil
}

// endCall releases the browser acquired by the call that ended.
func (b *browser) endCall() {
	if b.release != nil {
		b.release()
	}
	b.current, b.release = nil, nil
}

// Close disposes the Context, the next use makes a new one.
func (b *browser) Close() error {
	b.endCall()
	if b.ctx == nil {
		return nil
	}
	err := b.ctx.Close()
	b.ctx = nil
	return err
}

// idleTimeout: How long the provider's own browser stays open unused.
var idleTimeout = 3 * time.Minute

// ownBrowser is the provider's own browser when the app doesn't give a shared one (see
// mangoprovider's scraper/headless/rod, which closes its own browser the same way):
// launched on the first Acquire, closed once unused for idleTimeout.
type ownBrowser struct {
	log    func(string, ...any)
	status func(context.Context, string)

	mu       sync.Mutex
	browser  *rod.Browser
	launcher *launcher.Launcher
	inUse    int
	lastUse  time.Time
	idle     *time.Timer
}

func (o *ownBrowser) Acquire(ctx context.Context) (*rod.Browser, func(), error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	// a crashed chromium is replaced, not handed out again
	if o.browser != nil {
		if _, err := o.browser.Context(ctx).Timeout(5 * time.Second).Version(); err != nil {
			_ = o.close()
		}
	}
	if o.browser == nil {
		l, u, err := launch(ctx, o.log, o.status)
		if err != nil {
			return nil, nil, err
		}
		// the browser outlives the call, its connection doesn't take the call's ctx
		b := rod.New().ControlURL(u)
		if err := b.Connect(); err != nil {
			l.Kill()
			cleanup(l)
			return nil, nil, err
		}
		o.browser, o.launcher = b, l
	}
	o.inUse++
	return o.browser, sync.OnceFunc(o.release), nil
}

func (o *ownBrowser) release() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.inUse--
	o.lastUse = time.Now()
	if o.inUse > 0 || o.browser == nil {
		return
	}
	if o.idle != nil {
		o.idle.Stop()
	}
	o.idle = time.AfterFunc(idleTimeout, o.closeIdle)
}

func (o *ownBrowser) closeIdle() {
	o.mu.Lock()
	defer o.mu.Unlock()
	// used since the timer was set (a later timer is set)
	if o.inUse > 0 || time.Since(o.lastUse) < idleTimeout {
		return
	}
	o.log("closing the headless browser, unused for %s", idleTimeout)
	_ = o.close()
}

// Close closes the browser, kills it if it doesn't exit and removes its user data dir.
func (o *ownBrowser) Close() error {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.close()
}

// close: Close with o.mu held.
func (o *ownBrowser) close() error {
	if o.idle != nil {
		o.idle.Stop()
	}
	if o.browser == nil {
		return nil
	}
	err := o.browser.Close()
	if err != nil {
		o.launcher.Kill()
	}
	cleanup(o.launcher)
	o.browser, o.launcher = nil, nil
	return err
}

// cleanup waits for the browser to exit (killed if it takes too long) and removes its user
// data dir.
func cleanup(l *launcher.Launcher) {
	exited := make(chan struct{})
	go func() {
		l.Cleanup()
		close(exited)
	}()
	select {
	case <-exited:
		return
	case <-time.After(10 * time.Second):
	}
	l.Kill()
	select {
	case <-exited:
	// rod's exit signal can be missing (e.g. leakless failed), the dir is all that's left
	case <-time.After(5 * time.Second):
		_ = os.RemoveAll(l.Get(flags.UserDataDir))
	}
}

func newBrowser(b *browser) lua.LGFunction {
	return func(state *lua.LState) int {
		if _, err := b.get(state.Context()); err != nil {
			util.Raise(state, fmt.Errorf("headless browser: %w", err))
			return 0
		}
		util.Push(state, b, browserTypeName)
		return 1
	}
}

// launch starts a browser like rod does, with its download logged instead of printed on
// stdout, which must stay clean (e.g. --json). It and cleanup are duplicated in
// mangoprovider's scraper/headless/rod (no shared module but libmangal, which shouldn't
// pull rod): keep both in sync.
func launch(ctx context.Context, log func(string, ...any), status func(context.Context, string)) (*launcher.Launcher, string, error) {
	// leakless (kills chromium if mangal dies) only on linux: antiviruses flag its
	// binary on windows, same as mangoprovider did
	l := launcher.New().Leakless(runtime.GOOS == "linux").Context(ctx)
	if l.Get(flags.Bin) == "" {
		b := launcher.NewBrowser()
		b.Context = ctx
		b.Logger = logger(log)
		if b.Validate() != nil {
			status(ctx, "downloading chromium for the headless browser")
		}
		bin, err := b.Get()
		if err != nil {
			return nil, "", fmt.Errorf("download browser: %w", err)
		}
		l = l.Bin(bin)
	}
	status(ctx, "starting the headless browser")
	u, err := l.Launch()
	if err != nil {
		// a browser that started but didn't answer is killed by Launch
		if l.PID() != 0 {
			cleanup(l)
		}
		return nil, "", err
	}
	return l, u, nil
}

type logger func(string, ...any)

func (l logger) Println(vs ...any) {
	l("%s", strings.TrimSpace(fmt.Sprintln(vs...)))
}

func browserPage(debug func(string, ...any)) lua.LGFunction {
	return func(state *lua.LState) int {
		b := util.Check[*browser](state, 1)
		URL := state.CheckString(2)
		if err := checkURL(URL); err != nil {
			util.Raise(state, fmt.Errorf("headless page %s: %w", URL, err))
			return 0
		}

		start := time.Now()
		browser, err := b.get(state.Context())
		var page *rod.Page
		if err == nil {
			// the browser can outlive a call, each operation uses the context of the current one
			page, err = browser.Context(state.Context()).Page(proto.TargetCreateTarget{URL: URL})
		}
		if err == nil {
			if err = page.WaitLoad(); err != nil {
				page.Close()
			}
		}
		logLoad(debug, URL, start, err)
		if err != nil {
			util.Raise(state, fmt.Errorf("headless page %s: %w", URL, err))
			return 0
		}

		util.Push(state, page, pageTypeName)
		return 1
	}
}

func browserClose(state *lua.LState) int {
	b := util.Check[*browser](state, 1)
	if err := b.Close(); err != nil {
		util.Raise(state, fmt.Errorf("headless browser close: %w", err))
	}
	return 0
}
