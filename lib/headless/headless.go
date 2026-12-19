package headless

import (
	"context"
	"io"

	luadoc "github.com/luevano/gopher-luadoc"
)

const libName = "headless"

// Options of the headless library.
type Options struct {
	// Track: The browser is passed to it, to be closed with the provider.
	Track func(io.Closer)
	// Log, Status: The browser's launch and close messages.
	Log    func(string, ...any)
	Status func(context.Context, string)
	// Debug logs the page loads, nothing if nil.
	Debug func(string, ...any)
	// NewContext: Optional, makes the browser (e.g. a context in a browser shared with other
	// providers), called on its first use and after browser:close(). Nil: the provider's own
	// browser, closed once unused for 3 minutes.
	NewContext func() Context
	// AfterCall: Optional, registers a func to run when each call of the provider ends: the
	// browser is acquired by the call that uses it and released then. Nil: it's held until
	// closed.
	AfterCall func(func())
}

// Lib: Browsers are passed to track, to be closed with the provider. Page loads are logged
// with debug if not nil.
func Lib(track func(io.Closer), log func(string, ...any), status func(context.Context, string), debug func(string, ...any)) *luadoc.Lib {
	return NewLib(Options{Track: track, Log: log, Status: status, Debug: debug})
}

// NewLib is the headless library.
func NewLib(options Options) *luadoc.Lib {
	debug := options.Debug
	if options.Track == nil {
		options.Track = func(io.Closer) {}
	}
	if options.Log == nil {
		options.Log = func(string, ...any) {}
	}
	if options.Status == nil {
		options.Status = func(context.Context, string) {}
	}
	b := &browser{newContext: options.NewContext, track: options.Track}
	if b.newContext == nil {
		b.newContext = func() Context { return &ownBrowser{log: options.Log, status: options.Status} }
	}
	if options.AfterCall != nil {
		options.AfterCall(b.endCall)
	}
	classBrowser := &luadoc.Class{
		Name:        browserTypeName,
		Description: "",
		Methods: []*luadoc.Method{
			{
				Name:        "close",
				Description: "Close the browser, else it's closed with the provider (or once unused for a few minutes, the next use starts it again). The next headless.browser() starts a new one",
				Value:       browserClose,
			},
			{
				Name:        "page",
				Description: "Visit the page",
				Value:       browserPage(debug),
				Params: []*luadoc.Param{
					{
						Name:        "url",
						Description: "url of the page to visit",
						Type:        luadoc.String,
					},
				},
				Returns: []*luadoc.Param{
					{
						Name:        "page",
						Description: "",
						Type:        pageTypeName,
					},
				},
			},
		},
	}

	classPage := &luadoc.Class{
		Name:        pageTypeName,
		Description: "",
		Methods: []*luadoc.Method{
			{
				Name:        "close",
				Description: "Close the page",
				Value:       pageClose,
			},
			{
				Name:        "html",
				Description: "",
				Value:       pageHTML,
				Returns: []*luadoc.Param{
					{
						Name:        "html",
						Description: "",
						Type:        luadoc.String,
					},
				},
			},
			{
				Name:        "navigate",
				Description: "",
				Value:       pageNavigate(debug),
				Params: []*luadoc.Param{
					{
						Name:        "url",
						Description: "URL to navigate",
						Type:        luadoc.String,
					},
				},
			},
			{
				Name:        "element",
				Description: "Get HTML element by CSS selector",
				Value:       pageElement,
				Params: []*luadoc.Param{
					{
						Name:        "selector",
						Description: "CSS selector for the element",
						Type:        luadoc.String,
					},
				},
				Returns: []*luadoc.Param{
					{
						Name:        "element",
						Description: "HTML element",
						Type:        elementTypeName,
					},
				},
			},
		},
	}

	classElement := &luadoc.Class{
		Name:        elementTypeName,
		Description: "",
		Methods: []*luadoc.Method{
			{
				Name:        "html",
				Description: "",
				Value:       elementHTML,
				Returns: []*luadoc.Param{
					{
						Name:        "html",
						Description: "",
						Type:        luadoc.String,
					},
				},
			},
			{
				Name:        "click",
				Description: "",
				Value:       elementClick,
			},
			{
				Name:        "input",
				Description: "",
				Value:       elementInput,
				Params: []*luadoc.Param{
					{
						Name:        "text",
						Description: "",
						Type:        luadoc.String,
					},
				},
			},
		},
	}

	return &luadoc.Lib{
		Name:        libName,
		Description: "Headless browser",
		Funcs: []*luadoc.Func{
			{
				Name:        "browser",
				Description: "The provider's headless browser, started on the first call and shared until it's closed. Its cookies and storage are its own",
				Value:       newBrowser(b),
				Returns: []*luadoc.Param{
					{
						Name:        "browser",
						Description: "headless browser instance",
						Type:        browserTypeName,
					},
				},
			},
		},
		Classes: []*luadoc.Class{
			classBrowser,
			classPage,
			classElement,
		},
	}
}
