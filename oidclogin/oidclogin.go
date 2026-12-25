// Package oidclogin signs people in with any OpenID Connect provider, using the
// authorization code flow with PKCE. The application keeps its own sessions.
package oidclogin

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/Forge-Founders/kit-go/seal"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

const (
	requestTimeout = 10 * time.Second
	loginTimeout   = 10 * time.Minute
	clockLeeway    = time.Minute
)

var (
	// ErrInvalidLogin means the login expired, was already used, or was started
	// in another browser. Offer to start again.
	ErrInvalidLogin = errors.New("the login is expired or was not started here")
	// ErrStrongerLoginRequired means the provider ignored Request.MFA or
	// Request.MaxAge. Explain it to the person instead of starting again.
	ErrStrongerLoginRequired = errors.New("the login does not meet the required second factor or age")
	// ErrSessionEnded means the refresh token is no longer valid. End the local
	// session. Other errors from Refresh can be temporary.
	ErrSessionEnded = errors.New("the provider ended the session")
)

// ProviderError is a refusal reported in the callback, such as access_denied
// when the person cancels.
type ProviderError struct {
	Code string
}

func (e *ProviderError) Error() string { return "the provider refused the login: " + e.Code }

// Config describes the client registered in the provider.
type Config struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	RedirectURL  string   // exactly as registered
	Scopes       []string // default openid, email and profile
	Algorithm    string   // ID token signature, default RS256; others are refused
	CookieKey    []byte   // 32 bytes, see seal.ParseKey
}

// Client is safe for concurrent use.
type Client struct {
	oauth    oauth2.Config
	verifier *oidc.IDTokenVerifier
	http     *http.Client
	box      *seal.Box
	revoke   string
	cookie   string
	secure   bool
}

// Request customizes one login.
type Request struct {
	ReturnTo string        // path in this application; anything else becomes "/"
	MFA      bool          // require a second factor (acr_values=mfa, checked in amr)
	MaxAge   time.Duration // require a login at most this old; 0 for any
	Params   url.Values    // other parameters, such as prompt or login_hint; never copy them from the visitor's request
}

// Identity is the verified person.
type Identity struct {
	Subject       string // stable; use it with the issuer as the user key, never the email
	Email         string
	EmailVerified bool
	Name          string
	AMR           []string  // how the person signed in
	AuthTime      time.Time // zero when the provider does not say
}

// Login is a completed login.
type Login struct {
	Identity Identity
	Token    *oauth2.Token
	ReturnTo string // safe to redirect to
}

type transaction struct {
	State    string
	Nonce    string
	Verifier string
	ReturnTo string
	MFA      bool
	MaxAge   time.Duration
	Expires  time.Time
}

// New reads the provider's discovery document.
func New(ctx context.Context, config Config) (*Client, error) {
	if config.ClientID == "" || config.ClientSecret == "" {
		return nil, errors.New("oidclogin: the client ID and secret are required")
	}
	redirect, err := checkURL(config.RedirectURL)
	if err != nil {
		return nil, fmt.Errorf("oidclogin: redirect URL: %w", err)
	}
	if _, err := checkURL(config.Issuer); err != nil {
		return nil, fmt.Errorf("oidclogin: issuer: %w", err)
	}
	box, err := seal.New(config.CookieKey, "oidclogin")
	if err != nil {
		return nil, fmt.Errorf("oidclogin: cookie key: %w", err)
	}
	client := &http.Client{
		Timeout:       requestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, client), config.Issuer)
	if err != nil {
		return nil, fmt.Errorf("oidclogin: discovery: %w", err)
	}
	var metadata struct {
		Keys   string `json:"jwks_uri"`
		Revoke string `json:"revocation_endpoint"`
	}
	if err := provider.Claims(&metadata); err != nil {
		return nil, fmt.Errorf("oidclogin: discovery: %w", err)
	}
	endpoint := provider.Endpoint()
	endpoints := []string{endpoint.AuthURL, endpoint.TokenURL, metadata.Keys}
	if metadata.Revoke != "" {
		endpoints = append(endpoints, metadata.Revoke)
	}
	for _, raw := range endpoints {
		if _, err := checkURL(raw); err != nil {
			return nil, fmt.Errorf("oidclogin: provider endpoint: %w", err)
		}
	}
	// Guessing the style would send the single-use code twice.
	endpoint.AuthStyle = oauth2.AuthStyleInHeader
	scopes := config.Scopes
	if len(scopes) == 0 {
		scopes = []string{oidc.ScopeOpenID, "email", "profile"}
	}
	algorithm := config.Algorithm
	if algorithm == "" {
		algorithm = oidc.RS256
	}
	c := &Client{
		oauth: oauth2.Config{
			ClientID: config.ClientID, ClientSecret: config.ClientSecret,
			RedirectURL: config.RedirectURL, Endpoint: endpoint, Scopes: scopes,
		},
		verifier: provider.Verifier(&oidc.Config{ClientID: config.ClientID, SupportedSigningAlgs: []string{algorithm}}),
		http:     client,
		box:      box,
		revoke:   metadata.Revoke,
		cookie:   "oidc_login",
		secure:   redirect.Scheme == "https",
	}
	if c.secure {
		// The prefix stops other subdomains from planting the cookie.
		c.cookie = "__Host-" + c.cookie
	}
	return c, nil
}

// Start redirects the browser to the provider. A new login in the same browser
// replaces the previous unfinished one.
func (c *Client) Start(w http.ResponseWriter, r *http.Request, request Request) error {
	for _, reserved := range []string{
		"state", "client_id", "redirect_uri", "response_type", "scope", "nonce",
		"code_challenge", "code_challenge_method", "response_mode", "request", "request_uri",
	} {
		if request.Params.Has(reserved) {
			return fmt.Errorf("oidclogin: %s cannot be set in Params", reserved)
		}
	}
	login := transaction{
		State: oauth2.GenerateVerifier(), Nonce: oauth2.GenerateVerifier(), Verifier: oauth2.GenerateVerifier(),
		ReturnTo: localPath(request.ReturnTo), MFA: request.MFA, MaxAge: request.MaxAge,
		Expires: time.Now().Add(loginTimeout),
	}
	raw, err := json.Marshal(login)
	if err != nil {
		return err
	}
	var options []oauth2.AuthCodeOption
	for _, name := range slices.Sorted(maps.Keys(request.Params)) {
		options = append(options, oauth2.SetAuthURLParam(name, request.Params.Get(name)))
	}
	if request.MFA {
		options = append(options, oauth2.SetAuthURLParam("acr_values", "mfa"))
	}
	if request.MaxAge > 0 {
		options = append(options, oauth2.SetAuthURLParam("max_age", fmt.Sprint(int64(request.MaxAge.Seconds()))))
	}
	options = append(options, oidc.Nonce(login.Nonce), oauth2.S256ChallengeOption(login.Verifier))
	c.setCookie(w, c.box.SealString(raw, "login"), int(loginTimeout.Seconds()))
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, c.oauth.AuthCodeURL(login.State, options...), http.StatusFound)
	return nil
}

// Finish handles the callback at Config.RedirectURL. It removes the login
// cookie and returns the verified person. It writes no body, so the caller
// creates the session and redirects to Login.ReturnTo.
func (c *Client) Finish(w http.ResponseWriter, r *http.Request) (Login, error) {
	w.Header().Set("Cache-Control", "no-store")
	cookie, err := r.Cookie(c.cookie)
	if err != nil {
		return Login{}, ErrInvalidLogin
	}
	c.setCookie(w, "", -1)
	var started transaction
	raw, err := c.box.OpenString(cookie.Value, "login")
	if err != nil || json.Unmarshal(raw, &started) != nil {
		return Login{}, ErrInvalidLogin
	}
	query := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(started.State)) != 1 || time.Now().After(started.Expires) {
		return Login{}, ErrInvalidLogin
	}
	if code := query.Get("error"); code != "" {
		return Login{}, &ProviderError{Code: code}
	}
	ctx := oidc.ClientContext(r.Context(), c.http)
	token, err := c.oauth.Exchange(ctx, query.Get("code"), oauth2.VerifierOption(started.Verifier))
	if err != nil {
		return Login{}, fmt.Errorf("oidclogin: code exchange: %w", err)
	}
	identity, err := c.identity(ctx, token, started.Nonce)
	if err != nil {
		return Login{}, err
	}
	if started.MFA && !slices.Contains(identity.AMR, "mfa") {
		return Login{}, ErrStrongerLoginRequired
	}
	if started.MaxAge > 0 && time.Since(identity.AuthTime) > started.MaxAge+clockLeeway {
		return Login{}, ErrStrongerLoginRequired
	}
	return Login{Identity: identity, Token: token, ReturnTo: started.ReturnTo}, nil
}

// Refresh exchanges a refresh token. Providers that rotate tokens end the
// session when an old one is used again, so allow one Refresh per session at a
// time, across all instances, and store the new token before using it.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (*oauth2.Token, error) {
	source := c.oauth.TokenSource(oidc.ClientContext(ctx, c.http), &oauth2.Token{RefreshToken: refreshToken})
	token, err := source.Token()
	var refused *oauth2.RetrieveError
	if errors.As(err, &refused) && refused.ErrorCode == "invalid_grant" {
		return nil, ErrSessionEnded
	}
	if err != nil {
		return nil, fmt.Errorf("oidclogin: refresh: %w", err)
	}
	return token, nil
}

// Revoke ends the provider's refresh token. On logout, end the local session
// first, because this call can fail.
func (c *Client) Revoke(ctx context.Context, refreshToken string) error {
	if c.revoke == "" {
		return errors.New("oidclogin: the provider has no revocation endpoint")
	}
	form := url.Values{"token": {refreshToken}, "token_type_hint": {"refresh_token"}}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.revoke, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.SetBasicAuth(url.QueryEscape(c.oauth.ClientID), url.QueryEscape(c.oauth.ClientSecret))
	response, err := c.http.Do(request)
	if err != nil {
		return fmt.Errorf("oidclogin: revoke: %w", err)
	}
	defer func() { _ = response.Body.Close() }()
	_, _ = io.CopyN(io.Discard, response.Body, 4096)
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("oidclogin: revoke: status %d", response.StatusCode)
	}
	return nil
}

func (c *Client) identity(ctx context.Context, token *oauth2.Token, nonce string) (Identity, error) {
	raw, _ := token.Extra("id_token").(string)
	verified, err := c.verifier.Verify(ctx, raw)
	if err != nil {
		return Identity{}, fmt.Errorf("oidclogin: ID token: %w", err)
	}
	if subtle.ConstantTimeCompare([]byte(verified.Nonce), []byte(nonce)) != 1 || verified.Subject == "" {
		return Identity{}, errors.New("oidclogin: ID token: wrong nonce or no subject")
	}
	var claims struct {
		Email         string   `json:"email"`
		EmailVerified any      `json:"email_verified"` // some providers send a string
		Name          string   `json:"name"`
		AMR           []string `json:"amr"`
		AuthTime      int64    `json:"auth_time"`
	}
	if err := verified.Claims(&claims); err != nil {
		return Identity{}, fmt.Errorf("oidclogin: ID token: %w", err)
	}
	identity := Identity{
		Subject: verified.Subject, Email: claims.Email, Name: claims.Name, AMR: claims.AMR,
		EmailVerified: claims.EmailVerified == true || claims.EmailVerified == "true",
	}
	if claims.AuthTime > 0 {
		identity.AuthTime = time.Unix(claims.AuthTime, 0)
	}
	return identity, nil
}

func (c *Client) setCookie(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name: c.cookie, Value: value, Path: "/", MaxAge: maxAge,
		HttpOnly: true, Secure: c.secure, SameSite: http.SameSiteLaxMode,
	})
}

func checkURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" {
		return nil, errors.New("not a valid URL")
	}
	host := u.Hostname()
	local := host == "localhost" || host == "127.0.0.1" || host == "::1"
	if u.Scheme != "https" && (u.Scheme != "http" || !local) {
		return nil, errors.New("HTTPS is required outside the local machine")
	}
	return u, nil
}

// localPath keeps redirects inside the application. Browsers read "//" and "/\"
// as another site, and drop tabs and line breaks before reading.
func localPath(path string) string {
	if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") ||
		strings.ContainsFunc(path, func(r rune) bool { return r < ' ' || r == '\\' || r == 0x7f }) {
		return "/"
	}
	return path
}
