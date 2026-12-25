package oidclogin

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func b64(raw []byte) string { return base64.RawURLEncoding.EncodeToString(raw) }

// provider is a small OpenID provider. Tests change claims before the callback.
type provider struct {
	*httptest.Server
	key       *rsa.PrivateKey
	algorithm string
	claims    map[string]any
	challenge string
	refresh   func(http.ResponseWriter)
	revoked   string
	codes     int
}

func newProvider(t *testing.T) *provider {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &provider{key: key, algorithm: "RS256"}
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, value any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(value)
	}
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{
			"issuer": p.URL, "authorization_endpoint": p.URL + "/authorize", "token_endpoint": p.URL + "/token",
			"jwks_uri": p.URL + "/keys", "revocation_endpoint": p.URL + "/revoke",
			"id_token_signing_alg_values_supported": []string{"RS256", "ML-DSA-44"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"keys": []map[string]string{
			// A key type that many parsers do not know comes first.
			{"kty": "AKP", "alg": "ML-DSA-44", "kid": "pq", "use": "sig", "pub": b64(make([]byte, 1312))},
			{"kty": "FUTURE", "kid": "x"},
			{"kty": "RSA", "alg": "RS256", "kid": "rsa", "use": "sig", "n": b64(key.N.Bytes()), "e": b64(big.NewInt(int64(key.E)).Bytes())},
		}})
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		id, secret, _ := r.BasicAuth()
		if id != "client" || secret != "s%2Fcret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.FormValue("grant_type") == "refresh_token" {
			p.refresh(w)
			return
		}
		p.codes++
		sum := sha256.Sum256([]byte(r.FormValue("code_verifier")))
		if b64(sum[:]) != p.challenge || r.FormValue("code") != "good" {
			w.WriteHeader(http.StatusBadRequest)
			reply(w, map[string]string{"error": "invalid_grant"})
			return
		}
		reply(w, map[string]any{"access_token": "access", "refresh_token": "refresh-1", "token_type": "Bearer", "expires_in": 3600, "id_token": p.sign()})
	})
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) { p.revoked = r.FormValue("token") })
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

func (p *provider) sign() string {
	header, _ := json.Marshal(map[string]string{"alg": p.algorithm, "kid": "rsa"})
	body, _ := json.Marshal(p.claims)
	signed := b64(header) + "." + b64(body)
	sum := sha256.Sum256([]byte(signed))
	signature, _ := rsa.SignPKCS1v15(rand.Reader, p.key, crypto.SHA256, sum[:])
	return signed + "." + b64(signature)
}

func newClient(t *testing.T, p *provider, change func(*Config)) *Client {
	t.Helper()
	config := Config{
		Issuer: p.URL, ClientID: "client", ClientSecret: "s/cret", RedirectURL: "http://localhost:8080/auth/callback",
		CookieKey: bytes.Repeat([]byte{7}, 32),
	}
	if change != nil {
		change(&config)
	}
	client, err := New(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// start returns the parameters sent to the provider and the login cookie.
func (p *provider) start(t *testing.T, c *Client, request Request) (url.Values, *http.Cookie) {
	t.Helper()
	w := httptest.NewRecorder()
	if err := c.Start(w, httptest.NewRequest(http.MethodGet, "/auth/start", nil), request); err != nil {
		t.Fatal(err)
	}
	location, err := url.Parse(w.Header().Get("Location"))
	if err != nil || w.Code != http.StatusFound {
		t.Fatalf("status %d, location %v, %v", w.Code, location, err)
	}
	query := location.Query()
	p.challenge = query.Get("code_challenge")
	p.claims = map[string]any{
		"iss": p.URL, "aud": "client", "sub": "user-1", "nonce": query.Get("nonce"), "exp": time.Now().Add(time.Hour).Unix(),
		"iat": time.Now().Unix(), "email": "ana@example.com", "email_verified": true, "name": "Ana",
	}
	return query, w.Result().Cookies()[0]
}

func finish(c *Client, cookie *http.Cookie, query url.Values) (Login, error, *httptest.ResponseRecorder) {
	r := httptest.NewRequest(http.MethodGet, "/auth/callback?"+query.Encode(), nil)
	if cookie != nil {
		r.AddCookie(cookie)
	}
	w := httptest.NewRecorder()
	login, err := c.Finish(w, r)
	return login, err, w
}

func TestLogin(t *testing.T) {
	p := newProvider(t)
	c := newClient(t, p, nil)
	sent, cookie := p.start(t, c, Request{ReturnTo: "/orders?page=2", Params: url.Values{"login_hint": {"ana@example.com"}}})
	if sent.Get("code_challenge_method") != "S256" || sent.Get("state") == "" || sent.Get("nonce") == "" ||
		sent.Get("scope") != "openid email profile" || sent.Get("login_hint") != "ana@example.com" || sent.Has("acr_values") || sent.Has("max_age") {
		t.Fatalf("parameters = %v", sent)
	}
	if !cookie.HttpOnly || cookie.SameSite != http.SameSiteLaxMode || strings.Contains(cookie.Value, sent.Get("state")) {
		t.Fatalf("cookie = %v", cookie)
	}
	login, err, w := finish(c, cookie, url.Values{"code": {"good"}, "state": sent["state"]})
	if err != nil {
		t.Fatal(err)
	}
	if got := login.Identity; got.Subject != "user-1" || got.Email != "ana@example.com" || !got.EmailVerified || got.Name != "Ana" || !got.AuthTime.IsZero() {
		t.Fatalf("identity = %+v", got)
	}
	if login.ReturnTo != "/orders?page=2" || login.Token.RefreshToken != "refresh-1" || p.codes != 1 {
		t.Fatalf("login = %+v, exchanges = %d", login, p.codes)
	}
	if removed := w.Result().Cookies()[0]; removed.Name != cookie.Name || removed.MaxAge >= 0 {
		t.Fatalf("the login cookie was kept: %v", removed)
	}
}

func TestRefusedLogins(t *testing.T) {
	now := time.Now()
	for name, test := range map[string]struct {
		request Request
		claims  map[string]any
		change  func(query url.Values)
		cookie  func(*http.Cookie) *http.Cookie
		alg     string
		want    error // nil for any error
	}{
		"other state":      {change: func(q url.Values) { q.Set("state", "x") }, want: ErrInvalidLogin},
		"no state":         {change: func(q url.Values) { q.Del("state") }, want: ErrInvalidLogin},
		"no cookie":        {cookie: func(*http.Cookie) *http.Cookie { return nil }, want: ErrInvalidLogin},
		"forged cookie":    {cookie: func(c *http.Cookie) *http.Cookie { c.Value = "e30"; return c }, want: ErrInvalidLogin},
		"wrong code":       {change: func(q url.Values) { q.Set("code", "bad") }},
		"wrong nonce":      {claims: map[string]any{"nonce": "x"}},
		"wrong audience":   {claims: map[string]any{"aud": "other"}},
		"wrong issuer":     {claims: map[string]any{"iss": "https://example.com"}},
		"expired token":    {claims: map[string]any{"exp": now.Add(-time.Hour).Unix()}},
		"no subject":       {claims: map[string]any{"sub": ""}},
		"other algorithm":  {alg: "RS512"},
		"no signature alg": {alg: "none"},
		"password only":    {request: Request{MFA: true}, claims: map[string]any{"amr": []string{"pwd"}}, want: ErrStrongerLoginRequired},
		"old login":        {request: Request{MaxAge: time.Hour}, claims: map[string]any{"auth_time": now.Add(-2 * time.Hour).Unix()}, want: ErrStrongerLoginRequired},
		"unknown age":      {request: Request{MaxAge: time.Hour}, want: ErrStrongerLoginRequired},
	} {
		t.Run(name, func(t *testing.T) {
			p := newProvider(t)
			c := newClient(t, p, nil)
			sent, cookie := p.start(t, c, test.request)
			for key, value := range test.claims {
				p.claims[key] = value
			}
			if test.alg != "" {
				p.algorithm = test.alg
			}
			query := url.Values{"code": {"good"}, "state": sent["state"]}
			if test.change != nil {
				test.change(query)
			}
			if test.cookie != nil {
				cookie = test.cookie(cookie)
			}
			login, err, _ := finish(c, cookie, query)
			if err == nil || test.want != nil && !errors.Is(err, test.want) || login.Token != nil {
				t.Fatalf("login = %+v, error = %v", login, err)
			}
		})
	}
}

func TestStrongerLogin(t *testing.T) {
	p := newProvider(t)
	c := newClient(t, p, nil)
	sent, cookie := p.start(t, c, Request{MFA: true, MaxAge: 12 * time.Hour})
	if sent.Get("acr_values") != "mfa" || sent.Get("max_age") != "43200" {
		t.Fatalf("parameters = %v", sent)
	}
	p.claims["amr"], p.claims["auth_time"], p.claims["email_verified"] = []string{"pwd", "mfa"}, time.Now().Unix(), "true"
	login, err, _ := finish(c, cookie, url.Values{"code": {"good"}, "state": sent["state"]})
	if err != nil || !login.Identity.EmailVerified || login.Identity.AuthTime.IsZero() {
		t.Fatalf("login = %+v, %v", login, err)
	}
}

func TestCancelIsReported(t *testing.T) {
	p := newProvider(t)
	c := newClient(t, p, nil)
	sent, cookie := p.start(t, c, Request{})
	_, err, _ := finish(c, cookie, url.Values{"error": {"access_denied"}, "state": sent["state"]})
	var refused *ProviderError
	if !errors.As(err, &refused) || refused.Code != "access_denied" || p.codes != 0 {
		t.Fatalf("error = %v", err)
	}
}

func TestParamsCannotReplaceProtections(t *testing.T) {
	c := newClient(t, newProvider(t), nil)
	for _, name := range []string{"state", "nonce", "redirect_uri", "code_challenge", "code_challenge_method"} {
		w := httptest.NewRecorder()
		err := c.Start(w, httptest.NewRequest(http.MethodGet, "/", nil), Request{Params: url.Values{name: {"x"}}})
		if err == nil || w.Header().Get("Location") != "" {
			t.Errorf("%s was accepted", name)
		}
	}
}

func TestReturnToStaysInTheApplication(t *testing.T) {
	for path, want := range map[string]string{
		"/a?b=c#d": "/a?b=c#d", "": "/", "orders": "/", "//evil.example": "/", "https://evil.example": "/",
		"/\\evil.example": "/", "/\t/evil.example": "/", "/\n/evil.example": "/", "javascript:alert(1)": "/",
	} {
		if got := localPath(path); got != want {
			t.Errorf("localPath(%q) = %q", path, got)
		}
	}
}

func TestSecureCookie(t *testing.T) {
	p := newProvider(t)
	c := newClient(t, p, func(config *Config) { config.RedirectURL = "https://app.example.com/auth/callback" })
	_, cookie := p.start(t, c, Request{})
	if cookie.Name != "__Host-oidc_login" || !cookie.Secure || cookie.Path != "/" || cookie.Domain != "" {
		t.Fatalf("cookie = %v", cookie)
	}
}

func TestRefreshAndRevoke(t *testing.T) {
	p := newProvider(t)
	c := newClient(t, p, nil)
	answer := func(status int, body string) func(http.ResponseWriter) {
		return func(w http.ResponseWriter) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}
	}
	p.refresh = answer(200, `{"access_token":"a2","refresh_token":"refresh-2","token_type":"Bearer","expires_in":3600}`)
	if token, err := c.Refresh(context.Background(), "refresh-1"); err != nil || token.RefreshToken != "refresh-2" {
		t.Fatalf("Refresh = %+v, %v", token, err)
	}
	p.refresh = answer(400, `{"error":"invalid_grant"}`)
	if _, err := c.Refresh(context.Background(), "refresh-1"); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("Refresh = %v", err)
	}
	p.refresh = answer(503, ``)
	if _, err := c.Refresh(context.Background(), "refresh-1"); err == nil || errors.Is(err, ErrSessionEnded) {
		t.Fatalf("a temporary failure ended the session: %v", err)
	}
	if err := c.Revoke(context.Background(), "refresh-2"); err != nil || p.revoked != "refresh-2" {
		t.Fatalf("Revoke = %v, revoked %q", err, p.revoked)
	}
	p.Close()
	if err := c.Revoke(context.Background(), "refresh-2"); err == nil {
		t.Fatal("the failure was hidden")
	}
}

func TestInvalidConfig(t *testing.T) {
	p := newProvider(t)
	for name, change := range map[string]func(*Config){
		"no secret":        func(c *Config) { c.ClientSecret = "" },
		"plain redirect":   func(c *Config) { c.RedirectURL = "http://app.example.com/callback" },
		"plain issuer":     func(c *Config) { c.Issuer = "http://id.example.com" },
		"short cookie key": func(c *Config) { c.CookieKey = []byte("short") },
		"other issuer":     func(c *Config) { c.Issuer = p.URL + "/other" },
	} {
		config := Config{Issuer: p.URL, ClientID: "client", ClientSecret: "s", RedirectURL: "http://localhost/callback", CookieKey: make([]byte, 32)}
		change(&config)
		if _, err := New(context.Background(), config); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
