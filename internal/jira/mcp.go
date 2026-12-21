package jira

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/zalando/go-keyring"
	"golang.org/x/oauth2"

	"foreman/internal/paths"
	"foreman/internal/platform"
)

// Atlassian's remote MCP, signed in with this app's own OAuth client (dynamic registration),
// kept in the macOS Keychain apart from Claude Code's, or in a file where there is no keyring.

const (
	serverURL       = "https://mcp.atlassian.com/v2/mcp"
	callbackPort    = 3127
	keychainService = "foreman"
	keychainAccount = "atlassian-mcp"
)

var redirectURL = fmt.Sprintf("http://localhost:%d/callback", callbackPort)

// The Keychain entry keeps the shape the TypeScript version wrote, so an existing sign-in carries over.
type storedClient struct {
	ClientID                string   `json:"client_id"`
	ClientSecret            string   `json:"client_secret,omitempty"`
	RedirectURIs            []string `json:"redirect_uris,omitempty"`
	TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method,omitempty"`
	ClientName              string   `json:"client_name,omitempty"`
	Issuer                  string   `json:"issuer,omitempty"`
}

type storedTokens struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token,omitempty"`
	TokenType    string `json:"token_type,omitempty"`
	ExpiresIn    int64  `json:"expires_in,omitempty"`
	Scope        string `json:"scope,omitempty"`
	Issuer       string `json:"issuer,omitempty"`
	ExpiresAt    int64  `json:"expires_at,omitempty"`
}

type stored struct {
	Client   *storedClient `json:"client,omitempty"`
	Tokens   *storedTokens `json:"tokens,omitempty"`
	Verifier string        `json:"verifier,omitempty"`
}

// go-keyring refuses a macOS Keychain write over 4096 bytes, base64 included, and Atlassian's
// tokens are about 9 KB. So the entry is split: the main item holds {"parts": n} and the JSON is in
// items "<account>.1" to "<account>.n". A main item that is the JSON itself (older versions) still loads.
const keychainPart = 2000

type keychainManifest struct {
	Parts int `json:"parts"`
}

func partAccount(n int) string { return fmt.Sprintf("%s.%d", keychainAccount, n) }

// signInFile keeps the sign-in where there is no keyring to keep it in, such as a Linux machine
// with no Secret Service. Only its owner can read it.
func signInFile() string { return filepath.Join(filepath.Dir(paths.StateFile), "atlassian.json") }

func loadStored() stored {
	var s stored
	raw, err := keyring.Get(keychainService, keychainAccount)
	if err != nil {
		if b, err := os.ReadFile(signInFile()); err == nil {
			_ = json.Unmarshal(b, &s)
		}
		return s
	}
	var m keychainManifest
	if json.Unmarshal([]byte(raw), &m) == nil && m.Parts > 0 {
		var sb strings.Builder
		for n := 1; n <= m.Parts; n++ {
			part, err := keyring.Get(keychainService, partAccount(n))
			if err != nil {
				return s
			}
			sb.WriteString(part)
		}
		raw = sb.String()
	}
	_ = json.Unmarshal([]byte(raw), &s)
	return s
}

func saveStored(s stored) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := saveToKeyring(b); err != nil {
		if ferr := saveToFile(b); ferr != nil {
			return errors.Join(err, ferr)
		}
		return nil
	}
	// A sign-in saved to the file while the keyring was away would shadow nothing, but it would
	// linger with a stale token.
	_ = os.Remove(signInFile())
	return nil
}

func saveToFile(b []byte) error {
	path := signInFile()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("saving the Atlassian sign-in: %w", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return fmt.Errorf("saving the Atlassian sign-in: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("saving the Atlassian sign-in: %w", err)
	}
	return nil
}

func saveToKeyring(b []byte) error {
	old := storedParts()
	n := 0
	for rest := string(b); rest != ""; {
		part := rest[:min(keychainPart, len(rest))]
		rest = rest[len(part):]
		n++
		if err := keyring.Set(keychainService, partAccount(n), part); err != nil {
			return fmt.Errorf("saving the Atlassian sign-in to the Keychain: %w", err)
		}
	}
	// The manifest last: until it is written, a reader still sees the previous sign-in whole,
	// unless that one was split too and shares the parts just rewritten.
	mb, _ := json.Marshal(keychainManifest{Parts: n})
	if err := keyring.Set(keychainService, keychainAccount, string(mb)); err != nil {
		return fmt.Errorf("saving the Atlassian sign-in to the Keychain: %w", err)
	}
	for k := n + 1; k <= old; k++ {
		_ = keyring.Delete(keychainService, partAccount(k))
	}
	return nil
}

// storedParts is how many parts the current entry has, 0 when it isn't split.
func storedParts() int {
	raw, err := keyring.Get(keychainService, keychainAccount)
	if err != nil {
		return 0
	}
	var m keychainManifest
	_ = json.Unmarshal([]byte(raw), &m)
	return m.Parts
}

func SignOut() {
	for n := storedParts(); n > 0; n-- {
		_ = keyring.Delete(keychainService, partAccount(n))
	}
	_ = keyring.Delete(keychainService, keychainAccount)
	_ = os.Remove(signInFile())
}

// oauthHandler implements auth.OAuthHandler: it serves the stored token, refreshes it when the
// server rejects it, and falls back to the browser sign-in when the refresh fails.
type oauthHandler struct {
	mu  sync.Mutex
	s   stored
	log func(string)
}

func (h *oauthHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.s.Tokens == nil {
		return nil, nil
	}
	return h, nil
}

func (h *oauthHandler) Token() (*oauth2.Token, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	t := h.s.Tokens
	if t == nil {
		return nil, errors.New("not signed in")
	}
	if t.ExpiresAt != 0 && time.Now().Add(time.Minute).Unix() >= t.ExpiresAt && t.RefreshToken != "" {
		// Bounded: it runs under h.mu, and a hung refresh would stall every Jira call behind it.
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := h.refresh(ctx); err != nil {
			return nil, &oauth2.RetrieveError{ErrorCode: "invalid_grant", ErrorDescription: err.Error()}
		}
		t = h.s.Tokens
	}
	return &oauth2.Token{AccessToken: t.AccessToken, TokenType: "Bearer"}, nil
}

func (h *oauthHandler) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	challenges, _ := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	_ = resp.Body.Close()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.s.Tokens != nil && h.s.Tokens.RefreshToken != "" && h.refresh(ctx) == nil {
		return nil
	}
	return h.login(ctx, challenges)
}

func (h *oauthHandler) config(asm *oauthex.AuthServerMeta, scopes []string) *oauth2.Config {
	c := h.s.Client
	cfg := &oauth2.Config{
		ClientID:    c.ClientID,
		RedirectURL: redirectURL,
		Scopes:      scopes,
		Endpoint: oauth2.Endpoint{
			AuthURL:   asm.AuthorizationEndpoint,
			TokenURL:  asm.TokenEndpoint,
			AuthStyle: oauth2.AuthStyleInParams,
		},
	}
	if c.TokenEndpointAuthMethod != "none" {
		cfg.ClientSecret = c.ClientSecret
	}
	return cfg
}

func (h *oauthHandler) saveToken(tok *oauth2.Token, issuer string) {
	t := &storedTokens{
		AccessToken:  tok.AccessToken,
		RefreshToken: tok.RefreshToken,
		TokenType:    tok.TokenType,
		ExpiresIn:    tok.ExpiresIn,
		Issuer:       issuer,
	}
	if t.RefreshToken == "" && h.s.Tokens != nil {
		t.RefreshToken = h.s.Tokens.RefreshToken
	}
	if s, ok := tok.Extra("scope").(string); ok {
		t.Scope = s
	}
	if !tok.Expiry.IsZero() {
		t.ExpiresAt = tok.Expiry.Unix()
	}
	h.s.Tokens = t
	h.s.Verifier = ""
	h.save()
}

// save writes the sign-in to the Keychain. A failure doesn't stop this run, which holds the
// tokens in memory, but the next one would ask to sign in again, so it is reported.
func (h *oauthHandler) save() {
	if err := saveStored(h.s); err != nil {
		h.log(err.Error())
	}
}

// refresh trades the stored refresh token for a new access token. Callers hold h.mu.
func (h *oauthHandler) refresh(ctx context.Context) error {
	t := h.s.Tokens
	if h.s.Client == nil || t.Issuer == "" {
		return errors.New("no client to refresh with")
	}
	asm, err := auth.GetAuthServerMetadata(ctx, t.Issuer, nil)
	if err != nil || asm == nil {
		return fmt.Errorf("authorization server metadata: %v", err)
	}
	expired := &oauth2.Token{RefreshToken: t.RefreshToken, Expiry: time.Unix(1, 0)}
	tok, err := h.config(asm, nil).TokenSource(ctx, expired).Token()
	if err != nil {
		return err
	}
	h.saveToken(tok, t.Issuer)
	return nil
}

// login runs the browser authorization-code flow with PKCE. Callers hold h.mu.
func (h *oauthHandler) login(ctx context.Context, challenges []oauthex.Challenge) error {
	metaURL := ""
	for _, c := range challenges {
		if u := c.Params["resource_metadata"]; u != "" {
			metaURL = u
		}
	}
	if metaURL == "" {
		metaURL = "https://mcp.atlassian.com/.well-known/oauth-protected-resource/v2/mcp"
	}
	prm, err := oauthex.GetProtectedResourceMetadata(ctx, metaURL, serverURL, nil)
	if err != nil {
		return fmt.Errorf("protected resource metadata: %w", err)
	}
	if len(prm.AuthorizationServers) == 0 {
		return errors.New("the MCP server names no authorization server")
	}
	issuer := prm.AuthorizationServers[0]
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, nil)
	if err != nil || asm == nil {
		return fmt.Errorf("authorization server metadata: %v", err)
	}

	if h.s.Client == nil || h.s.Client.Issuer != issuer {
		reg, err := oauthex.RegisterClient(ctx, asm.RegistrationEndpoint, &oauthex.ClientRegistrationMetadata{
			ClientName:              "foreman",
			RedirectURIs:            []string{redirectURL},
			GrantTypes:              []string{"authorization_code", "refresh_token"},
			ResponseTypes:           []string{"code"},
			TokenEndpointAuthMethod: "none",
		}, nil)
		if err != nil {
			return fmt.Errorf("client registration: %w", err)
		}
		h.s.Client = &storedClient{
			ClientID:                reg.ClientID,
			ClientSecret:            reg.ClientSecret,
			RedirectURIs:            []string{redirectURL},
			TokenEndpointAuthMethod: "none",
			ClientName:              "foreman",
			Issuer:                  issuer,
		}
		h.save()
	}

	cfg := h.config(asm, prm.ScopesSupported)
	verifier := oauth2.GenerateVerifier()
	h.s.Verifier = verifier
	h.save()
	state := randomHex(16)
	authURL := cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier), oauth2.SetAuthURLParam("resource", serverURL))

	// The sign-in gets its own five minutes, not what is left of the Jira call that triggered it.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer cancel()
	codes, err := waitForCode(ctx, state)
	if err != nil {
		return err
	}
	h.log("Opening the browser to sign in to Atlassian…\n" + authURL)
	platform.OpenURL(authURL)
	var code string
	select {
	case r := <-codes:
		if r.err != nil {
			return r.err
		}
		code = r.code
	case <-ctx.Done():
		return errors.New("atlassian sign-in timed out")
	}
	tok, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(verifier), oauth2.SetAuthURLParam("resource", serverURL))
	if err != nil {
		return fmt.Errorf("token exchange: %w", err)
	}
	h.saveToken(tok, issuer)
	return nil
}

type codeResult struct {
	code string
	err  error
}

func waitForCode(ctx context.Context, state string) (<-chan codeResult, error) {
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", callbackPort))
	if err != nil {
		return nil, err
	}
	out := make(chan codeResult, 1)
	srv := &http.Server{}
	var once sync.Once
	finish := func(r codeResult) {
		once.Do(func() {
			out <- r
			// Shutdown, which lets the handler that called this write its page first. Close cuts
			// that connection too, and the browser shows an error for a sign-in that worked.
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				if srv.Shutdown(ctx) != nil {
					_ = srv.Close()
				}
			}()
		})
	}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		// Only the authorization server's redirect carries our state; any other request, such as a
		// link opened elsewhere, mustn't end the sign-in.
		if q.Get("state") != state {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		code := q.Get("code")
		msg := cmp.Or(q.Get("error_description"), q.Get("error"), "no code returned")
		w.Header().Set("content-type", "text/html; charset=utf-8")
		page := "foreman is signed in. You can close this tab."
		if code == "" {
			page = "Sign-in failed: " + html.EscapeString(msg)
		}
		_, _ = fmt.Fprintf(w, `<p style="font-family:system-ui">%s</p>`, page)
		if code != "" {
			finish(codeResult{code: code})
		} else {
			finish(codeResult{err: fmt.Errorf("atlassian sign-in failed: %s", msg)})
		}
	})
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			finish(codeResult{err: fmt.Errorf("sign-in callback server: %w", err)})
		}
	}()
	go func() {
		<-ctx.Done()
		_ = srv.Close()
	}()
	return out, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

type Mcp struct {
	Session *mcp.ClientSession
}

// connect opens the MCP session, running the browser sign-in first when there are no valid tokens.
func connect(ctx context.Context, log func(string)) (*Mcp, error) {
	h := &oauthHandler{s: loadStored(), log: log}
	client := mcp.NewClient(&mcp.Implementation{Name: "foreman", Version: "0.1.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{Endpoint: serverURL, OAuthHandler: h}, nil)
	if err != nil {
		return nil, err
	}
	return &Mcp{Session: session}, nil
}

// call runs a tool and decodes its JSON text result, unwrapped from a top-level `data` if present.
// A nil out ignores the result: a write's reply needn't be JSON for the write to have worked.
func (m *Mcp) call(ctx context.Context, tool string, args map[string]any, out any) error {
	res, err := m.Session.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		return err
	}
	var sb strings.Builder
	for _, c := range res.Content {
		if t, ok := c.(*mcp.TextContent); ok {
			sb.WriteString(t.Text)
		}
	}
	text := sb.String()
	if res.IsError {
		if len(text) > 500 {
			text = text[:500]
		}
		return fmt.Errorf("%s: %s", tool, text)
	}
	if out == nil {
		return nil
	}
	var wrapper struct {
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal([]byte(text), &wrapper) == nil && len(wrapper.Data) > 0 && string(wrapper.Data) != "null" {
		return json.Unmarshal(wrapper.Data, out)
	}
	return json.Unmarshal([]byte(text), out)
}

func (m *Mcp) close() error { return m.Session.Close() }
