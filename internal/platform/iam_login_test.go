package platform

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"rulehub/internal/haieriam"
)

func TestIAMLoginThroughPublicProxy(t *testing.T) {
	dsn := os.Getenv("RULEHUB_TEST_DATABASE_URL")
	if dsn == "" || fixtureLoginEnabled {
		t.Skip("requires PostgreSQL and a production IAM build")
	}
	config, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test database configuration")
	}
	config.MaxConns = 1 // Keep the login and session tables private to this test.
	db, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(t.Context(), `
		CREATE TEMP TABLE rulehub_iam_login_states (state_hash text PRIMARY KEY, browser_hash text, return_path text, expires_at timestamptz);
		CREATE TEMP TABLE rulehub_tenants (tenant_id text PRIMARY KEY, state jsonb);
		CREATE TEMP TABLE rulehub_local_identities (user_id text PRIMARY KEY, issuer text, subject text, display_name text, disabled boolean DEFAULT false,
			platform_admin boolean, temporary_tenant_id text, default_tenant_id text);
		CREATE TEMP TABLE rulehub_sessions (digest text PRIMARY KEY, user_id text, active_tenant_id text, csrf text, expires_at timestamptz, login_issuer text);`)
	if err != nil {
		t.Fatal(err)
	}

	iam := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/oauth/authorize":
			query := r.URL.Query()
			reply := url.Values{"state": {query.Get("state")}, "code": {"sample-code"}}
			http.Redirect(w, r, query.Get("redirect_uri")+"?"+reply.Encode(), http.StatusFound)
		case "/api/oauth/token/code":
			var input map[string]string
			if json.NewDecoder(r.Body).Decode(&input) != nil || input["code"] != "sample-code" {
				http.Error(w, "unexpected code", http.StatusBadRequest)
				return
			}
			io.WriteString(w, `{"resultCode":0,"data":{"access_token":"sample-token","expires_in":300}}`)
		case "/api/oauth/account/info":
			if r.Header.Get("Access-Token") != "sample-token" {
				http.Error(w, "unexpected token", http.StatusUnauthorized)
				return
			}
			io.WriteString(w, `{"resultCode":0,"data":{"userName":"proxy-user"}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer iam.Close()

	for _, tc := range []struct{ name, prefix, returnTo string }{
		{"root", "", ""},
		{"prefix", "/rulehub", ""},
		{"deep_link", "/rulehub", "/rulehub/workspaces/example/topics?tab=overview"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &Server{store: store{db}}
			proxy := httptest.NewTLSServer(http.StripPrefix(tc.prefix, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.TLS = nil // The trusted proxy terminates TLS and preserves Host.
				api.ServeHTTP(w, r)
			})))
			defer proxy.Close()
			base := proxy.URL + tc.prefix
			api.haierIAM, err = haieriam.New(haieriam.Config{
				Host: iam.URL, ClientID: "sample-client", ClientSecret: "sample-secret",
				RedirectURI: base + HaierCallbackPath, AccountPath: "userName",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := api.ConfigureIngress(base, "127.0.0.1/32"); err != nil {
				t.Fatal(err)
			}

			login := adminPath + "/auth/login"
			if tc.returnTo != "" {
				login += "?" + url.Values{"returnTo": {tc.returnTo}}.Encode()
			}
			wantReturn := tc.returnTo
			if wantReturn == "" {
				wantReturn = tc.prefix + "/"
			}
			jar, _ := cookiejar.New(nil)
			browser := proxy.Client()
			browser.Jar = jar
			var binding *http.Cookie
			browser.CheckRedirect = func(req *http.Request, via []*http.Request) error {
				if via[len(via)-1].URL.Path == tc.prefix+adminPath+"/auth/login" {
					for _, cookie := range req.Response.Cookies() {
						if strings.HasPrefix(cookie.Name, iamLoginCookie+"_") {
							binding = cookie
						}
					}
				}
				if via[len(via)-1].URL.Path == tc.prefix+HaierCallbackPath {
					return http.ErrUseLastResponse // Inspect the redirect back to the original page.
				}
				if len(via) > 3 {
					t.Fatal("unexpected redirect loop")
				}
				return nil
			}
			res, err := browser.Get(base + login)
			if err != nil {
				t.Fatal(err)
			}
			defer res.Body.Close()
			if res.StatusCode != http.StatusSeeOther || res.Header.Get("Location") != wantReturn {
				body, _ := io.ReadAll(res.Body)
				t.Fatalf("callback returned %d, Location %q, body %s; want 303 to %q", res.StatusCode, res.Header.Get("Location"), body, wantReturn)
			}
			if binding == nil || binding.Path != tc.prefix+HaierCallbackPath || !binding.HttpOnly || !binding.Secure || binding.SameSite != http.SameSiteLaxMode {
				t.Fatal("expected a protected login cookie scoped to the public callback path")
			}
			for _, cookie := range jar.Cookies(res.Request.URL) {
				if strings.HasPrefix(cookie.Name, iamLoginCookie) {
					t.Fatal("callback did not clear its browser-binding cookie")
				}
			}
			session, err := browser.Get(base + adminPath + "/session")
			if err != nil {
				t.Fatal(err)
			}
			defer session.Body.Close()
			var view struct {
				Data struct{ User struct{ Account string } }
			}
			if session.StatusCode != http.StatusOK || json.NewDecoder(session.Body).Decode(&view) != nil || view.Data.User.Account != "proxy-user" {
				t.Fatalf("session did not resolve the authenticated IAM user (status %d)", session.StatusCode)
			}
			alias := httptest.NewRequest(http.MethodGet, "http://localhost"+login, nil)
			alias.RemoteAddr = "127.0.0.1:1234"
			rec := httptest.NewRecorder()
			api.ServeHTTP(rec, alias)
			location, err := rec.Result().Location()
			if err != nil || rec.Code != http.StatusSeeOther || location.Scheme+"://"+location.Host+location.Path != base+adminPath+"/auth/login" ||
				location.Query().Get("returnTo") != wantReturn {
				t.Fatalf("canonical login did not preserve deployment prefix and destination: %d %v", rec.Code, location)
			}
		})
	}
}
