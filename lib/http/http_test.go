package http_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/luevano/libmangal"
	"github.com/luevano/luaprovider/lib"
	luahttp "github.com/luevano/luaprovider/lib/http"
	"github.com/luevano/luaprovider/util"
	lua "github.com/yuin/gopher-lua"
)

func TestSendCacheAndBody(t *testing.T) {
	var hits atomic.Int32
	var userAgent atomic.Value
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		userAgent.Store(r.Header.Get("User-Agent"))
		fmt.Fprint(w, "hello")
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	options := lib.DefaultOptions()
	options.UserAgent = "test-agent"
	lib.Preload(L, options)
	L.SetContext(context.Background())

	script := fmt.Sprintf(`
local sdk = require("sdk")
local function get(method)
	local response = sdk.http.request(method, %q):send()
	-- the body can be read twice
	assert(response:body() == "hello" and response:body() == "hello", "body")
end
get("GET")
get("GET")
get("POST")
get("POST")
`, server.URL)
	if err := L.DoString(script); err != nil {
		t.Fatal(err)
	}

	// the second GET comes from the cache, POSTs aren't cached
	if got := hits.Load(); got != 3 {
		t.Errorf("wanted 3 requests to the server, got %d", got)
	}
	if got := userAgent.Load(); got != "test-agent" {
		t.Errorf("wanted the default user agent, got %v", got)
	}
}

// under libmangal.Fresh a cached GET is asked again and its answer replaces the cached one
func TestSendFresh(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, hits.Add(1))
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	lib.Preload(L, lib.DefaultOptions())
	get := fmt.Sprintf(`body = require("sdk").http.request("GET", %q):send():body()`, server.URL)
	for _, step := range []struct {
		ctx  context.Context
		want string
	}{
		{context.Background(), "1"},
		{libmangal.Fresh(context.Background()), "2"},
		{context.Background(), "2"},
	} {
		L.SetContext(step.ctx)
		if err := L.DoString(get); err != nil {
			t.Fatal(err)
		}
		if got := L.GetGlobal("body").String(); got != step.want {
			t.Errorf("got %s, want %s", got, step.want)
		}
	}
}

func TestBodyReadErrorKeepsItsChain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		fmt.Fprint(w, "short")
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	lib.Preload(L, lib.DefaultOptions())
	L.SetContext(context.Background())

	err := L.DoString(fmt.Sprintf(`require("sdk").http.request("GET", %q):send()`, server.URL))
	if err := util.GoError(err); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("wanted io.ErrUnexpectedEOF in the chain, got %v", err)
	}
}

func TestRequestReusedInALaterCall(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Write(body)
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	lib.Preload(L, lib.DefaultOptions())
	ctx, cancel := context.WithCancel(context.Background())
	L.SetContext(ctx)
	if err := L.DoString(fmt.Sprintf(`request = require("sdk").http.request("POST", %q, "data")`, server.URL)); err != nil {
		t.Fatal(err)
	}
	cancel()

	L.SetContext(context.Background())
	script := `
assert(request:send():body() == "data", "first send")
assert(request:send():body() == "data", "the body is sent again")
`
	if err := L.DoString(script); err != nil {
		t.Fatal(err)
	}
}

func TestBodyOverTheCap(t *testing.T) {
	defer luahttp.SetMaxBodySize(4)()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, r.URL.Query().Get("body"))
	}))
	defer server.Close()

	L := lua.NewState()
	defer L.Close()
	lib.Preload(L, lib.DefaultOptions())
	L.SetContext(context.Background())
	script := fmt.Sprintf(`
local http = require("sdk").http
assert(http.request("GET", %[1]q .. "?body=1234"):send():body() == "1234", "at the cap")
local ok, err = pcall(function() http.request("GET", %[1]q .. "?body=12345"):send() end)
assert(not ok and tostring(err):find("body over 4 bytes"), tostring(err))
`, server.URL)
	if err := L.DoString(script); err != nil {
		t.Fatal(err)
	}
}

func TestErrorMatchesSentinels(t *testing.T) {
	for _, c := range []struct {
		status         int
		notFound, down bool
	}{{404, true, false}, {403, false, false}, {500, false, true}, {503, false, true}} {
		err := error(&luahttp.Error{Method: "GET", URL: "u", StatusCode: c.status})
		if errors.Is(err, libmangal.ErrNotFound) != c.notFound || errors.Is(err, libmangal.ErrSiteDown) != c.down {
			t.Errorf("%d: not found %v, site down %v", c.status, errors.Is(err, libmangal.ErrNotFound), errors.Is(err, libmangal.ErrSiteDown))
		}
	}
	request := httptest.NewRequest(http.MethodGet, "https://site.test", nil)
	for _, c := range []struct {
		status     int
		mitigated  string
		challenged bool
	}{{403, "challenge", true}, {503, "challenge", true}, {403, "", false}, {404, "challenge", false}} {
		response := &http.Response{StatusCode: c.status, Header: http.Header{"Cf-Mitigated": {c.mitigated}}}
		if err := luahttp.NewError(request, response); errors.Is(err, libmangal.ErrChallenged) != c.challenged {
			t.Errorf("%d cf-mitigated %q: challenged %v", c.status, c.mitigated, !c.challenged)
		}
	}
}
