package jira

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"foreman/internal/testkit"
)

// Quitting during the browser sign-in mustn't wait for it: the connect holds the lock throughout.
func TestJiraCloseDoesNotWaitForConnect(t *testing.T) {
	j := &Jira{}
	j.mu.Lock() // a connect in flight
	defer j.mu.Unlock()
	done := make(chan struct{})
	go func() {
		j.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("close waited for the connect")
	}
}

// TestCallbackServer: requests without the sign-in's state are refused and don't end it; an error
// from the authorization server is escaped in the page and ends it.
func TestCallbackServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	codes, err := waitForCode(ctx, "s3cret")
	if err != nil {
		t.Skipf("callback port busy: %v", err)
	}
	get := func(query string) (int, string) {
		resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/callback?%s", callbackPort, query))
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	if status, _ := get("error=" + url.QueryEscape("<script>x</script>")); status != http.StatusBadRequest {
		t.Errorf("no state: status %d, want 400", status)
	}
	select {
	case r := <-codes:
		t.Fatalf("a request without the state ended the sign-in: %+v", r)
	default:
	}

	_, body := get("state=s3cret&error=" + url.QueryEscape("<script>x</script>"))
	if strings.Contains(body, "<script>") || !strings.Contains(body, "&lt;script&gt;") {
		t.Errorf("error not escaped: %s", body)
	}
	if r := <-codes; r.err == nil || !strings.Contains(r.err.Error(), "<script>x</script>") {
		t.Errorf("result = %+v, want the error", r)
	}
}

// Atlassian's tokens are about 9 KB, over what one Keychain write takes, so the sign-in is split.
func TestStoredSplitsAcrossKeychainItems(t *testing.T) {
	testkit.TempState(t)
	keyring.MockInit()
	big := stored{Tokens: &storedTokens{AccessToken: strings.Repeat("a", 4300), RefreshToken: strings.Repeat("r", 3600)}}
	if err := saveStored(big); err != nil {
		t.Fatal(err)
	}
	if n := storedParts(); n < 4 {
		t.Fatalf("parts = %d", n)
	}
	for n := 1; n <= storedParts(); n++ {
		if part, _ := keyring.Get(keychainService, partAccount(n)); len(part) > keychainPart {
			t.Errorf("part %d is %d bytes", n, len(part))
		}
	}
	if got := loadStored(); got.Tokens == nil || got.Tokens.AccessToken != big.Tokens.AccessToken || got.Tokens.RefreshToken != big.Tokens.RefreshToken {
		t.Fatal("the split sign-in didn't load back")
	}
	// A smaller sign-in drops the parts it no longer needs.
	if err := saveStored(stored{Tokens: &storedTokens{AccessToken: "x"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := keyring.Get(keychainService, partAccount(2)); err == nil {
		t.Error("part 2 left behind")
	}
	if got := loadStored(); got.Tokens == nil || got.Tokens.AccessToken != "x" {
		t.Errorf("loaded %+v", got.Tokens)
	}
	// An entry from before the split, the JSON itself, still loads.
	SignOut()
	_ = keyring.Set(keychainService, keychainAccount, `{"tokens":{"access_token":"old"}}`)
	if got := loadStored(); got.Tokens == nil || got.Tokens.AccessToken != "old" {
		t.Errorf("legacy entry loaded %+v", got.Tokens)
	}
}

// Without a keyring, as on a Linux machine with no Secret Service, the sign-in goes to a file only
// its owner can read, and a keyring that comes back takes it over.
func TestStoredFallsBackToAFile(t *testing.T) {
	testkit.TempState(t)
	keyring.MockInitWithError(errors.New("no secret service"))
	t.Cleanup(keyring.MockInit)
	if err := saveStored(stored{Tokens: &storedTokens{AccessToken: "file"}}); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(signInFile())
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("sign-in file mode = %v", st.Mode().Perm())
	}
	if got := loadStored(); got.Tokens == nil || got.Tokens.AccessToken != "file" {
		t.Fatalf("loaded %+v", got.Tokens)
	}
	keyring.MockInit()
	if err := saveStored(stored{Tokens: &storedTokens{AccessToken: "keyring"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(signInFile()); !os.IsNotExist(err) {
		t.Errorf("the file outlived a save to the keyring: %v", err)
	}
	if got := loadStored(); got.Tokens == nil || got.Tokens.AccessToken != "keyring" {
		t.Fatalf("loaded %+v", got.Tokens)
	}
	keyring.MockInitWithError(errors.New("no secret service"))
	saveStored(stored{Tokens: &storedTokens{AccessToken: "file"}})
	SignOut()
	if _, err := os.Stat(signInFile()); !os.IsNotExist(err) {
		t.Errorf("sign out left the file: %v", err)
	}
}
