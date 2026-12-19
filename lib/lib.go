package lib

import (
	"context"
	"io"
	"net/http"

	luadoc "github.com/luevano/gopher-luadoc"
	"github.com/luevano/libmangal"
	"github.com/luevano/libmangal/netutil"
	"github.com/luevano/luaprovider/lib/crypto"
	"github.com/luevano/luaprovider/lib/encoding"
	"github.com/luevano/luaprovider/lib/headless"
	"github.com/luevano/luaprovider/lib/html"
	httpLib "github.com/luevano/luaprovider/lib/http"
	"github.com/luevano/luaprovider/lib/js"
	"github.com/luevano/luaprovider/lib/levenshtein"
	"github.com/luevano/luaprovider/lib/log"
	optionsLib "github.com/luevano/luaprovider/lib/options"
	"github.com/luevano/luaprovider/lib/regexp"
	settingsLib "github.com/luevano/luaprovider/lib/settings"
	"github.com/luevano/luaprovider/lib/strings"
	timeLib "github.com/luevano/luaprovider/lib/time"
	"github.com/luevano/luaprovider/lib/urls"
	"github.com/luevano/luaprovider/lib/util"
	"github.com/philippgille/gokv"
	"github.com/philippgille/gokv/syncmap"
	lua "github.com/yuin/gopher-lua"
)

type Options struct {
	// HTTPClient: Sends the http requests, through RateLimiter's limits.
	HTTPClient *http.Client
	// RateLimiter: The limits of the http requests, set by the scripts (http.rate_limit), a new
	// one if nil. Share it with whatever else makes the provider's requests (e.g. page images).
	RateLimiter *httpLib.Limiter
	CacheStore  gokv.Store
	// UserAgent: Default User-Agent header of http requests.
	UserAgent string
	// Log: Logs a message of the provider, used by the log library.
	Log func(format string, a ...any)
	// Status: Logs a message and shows it as the provider's status (see libmangal's progress).
	Status func(ctx context.Context, message string)
	// Track: Resources (e.g. headless browsers) to close with the provider.
	Track func(io.Closer)
	// Filter: The user's filters, read by scripts from the options library.
	Filter optionsLib.Filter
	// Settings: The provider's declared settings, read by scripts from the settings library
	// with SettingValues' values (a value for every declared key).
	Settings      []libmangal.ProviderSetting
	SettingValues map[string]string
	// FlareSolverr makes the transport of the http library's request:flaresolverr() (one
	// FlareSolverr session, closed through Track if it's an io.Closer), called on the first
	// such request; nil if FlareSolverr isn't configured.
	FlareSolverr func() http.RoundTripper
	// Debug logs what doesn't go through HTTPClient (cache hits, FlareSolverr requests,
	// headless page loads), nothing if nil.
	Debug func(format string, a ...any)
	// Headless: Optional, makes the headless library's browser (e.g. a context in a browser
	// shared with other providers), see headless.Options.NewContext. Nil: its own browser.
	Headless func() headless.Context
	// AfterCall: Optional, registers a func to run when each call of the provider ends (the
	// headless browser is released then), see headless.Options.AfterCall.
	AfterCall func(func())
}

func DefaultOptions() *Options {
	return &Options{
		HTTPClient: netutil.NewClient(),
		CacheStore: syncmap.NewStore(syncmap.DefaultOptions),
		UserAgent:  netutil.BrowserUserAgent,
		Log:        func(string, ...any) {},
		Status:     func(context.Context, string) {},
		Track:      func(io.Closer) {},
		Filter:     optionsLib.DefaultFilter(),
	}
}

const libName = "sdk"

// Lib is the sdk library, with the defaults for the options that aren't set.
func Lib(L *lua.LState, options *Options) *luadoc.Lib {
	options = withDefaults(options)
	return &luadoc.Lib{
		Name:        libName,
		Description: `Contains various utilities for making HTTP requests, working with JSON, HTML, and more.`,
		Libs: []*luadoc.Lib{
			regexp.Lib(L),
			strings.Lib(),
			crypto.Lib(L),
			js.Lib(),
			html.Lib(),
			levenshtein.Lib(),
			util.Lib(),
			timeLib.Lib(),
			urls.Lib(),
			encoding.Lib(L),
			headless.NewLib(headless.Options{
				Track:      options.Track,
				Log:        options.Log,
				Status:     options.Status,
				Debug:      options.Debug,
				NewContext: options.Headless,
				AfterCall:  options.AfterCall,
			}),
			httpLib.Lib(httpLib.Options{
				HTTPClient:   options.RateLimiter.Client(options.HTTPClient),
				CacheStore:   options.CacheStore,
				UserAgent:    options.UserAgent,
				Limiter:      options.RateLimiter,
				FlareSolverr: options.FlareSolverr,
				Track:        options.Track,
				Debug:        options.Debug,
			}),
			log.Lib(options.Log, options.Status),
			optionsLib.Lib(options.Filter),
			settingsLib.Lib(options.Settings, options.SettingValues),
		},
	}
}

func withDefaults(options *Options) *Options {
	defaults := DefaultOptions()
	if options == nil {
		return defaults
	}
	o := *options
	if o.HTTPClient == nil {
		o.HTTPClient = defaults.HTTPClient
	}
	if o.CacheStore == nil {
		o.CacheStore = defaults.CacheStore
	}
	if o.UserAgent == "" {
		o.UserAgent = defaults.UserAgent
	}
	if o.Log == nil {
		o.Log = defaults.Log
	}
	if o.Status == nil {
		o.Status = defaults.Status
	}
	if o.Track == nil {
		o.Track = defaults.Track
	}
	if o.RateLimiter == nil {
		o.RateLimiter = httpLib.NewLimiter(o.Status)
	}
	return &o
}

func Preload(L *lua.LState, options *Options) {
	lib := Lib(L, options)
	L.PreloadModule(lib.Name, lib.Loader())
}
