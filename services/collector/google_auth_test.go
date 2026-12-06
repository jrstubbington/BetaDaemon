package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

// All credentials in this file are invented test sentinels. These tests use
// in-memory SQLite and local HTTP servers, never the configured token cache.
func setupGoogleAuthTest(t *testing.T) {
	t.Helper()
	oldDB, oldConfig := db, oauthConfig
	db = newGlookoTestDB(t)
	oauthConfig = &oauth2.Config{
		ClientID: "test-client", ClientSecret: "test-secret",
		RedirectURL: "http://localhost:8081/oauth/google/callback",
		Scopes:      append([]string(nil), googleHealthOAuthScopes...),
		Endpoint: oauth2.Endpoint{
			AuthURL: "https://example.invalid/authorize", TokenURL: "https://example.invalid/token",
		},
	}
	sleepScopeMissingLog = sync.Once{}
	sleepScopeUnknownLog = sync.Once{}
	t.Cleanup(func() {
		db, oauthConfig = oldDB, oldConfig
		sleepScopeMissingLog = sync.Once{}
		sleepScopeUnknownLog = sync.Once{}
	})
}

func captureGoogleTestLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func googleTestToken(scopes string) *oauth2.Token {
	return (&oauth2.Token{
		AccessToken: "test-access-token", RefreshToken: "test-refresh-token",
		TokenType: "Bearer", Expiry: time.Now().Add(time.Hour),
	}).WithExtra(map[string]interface{}{"scope": scopes})
}

func TestGoogleConnectRequestsSleepAndPreservesExistingScopes(t *testing.T) {
	setupGoogleAuthTest(t)
	// Exercise the real credentials/config loader, not just a duplicate test
	// scope list. These are invented credentials in an isolated directory.
	t.Chdir(t.TempDir())
	credentials := `{"installed":{"client_id":"test-client","client_secret":"test-secret","auth_uri":"https://example.invalid/authorize","token_uri":"https://example.invalid/token","redirect_uris":["http://localhost:8081/oauth/google/callback"]}}`
	if err := os.WriteFile("credentials.json", []byte(credentials), 0600); err != nil {
		t.Fatal("could not create isolated test credentials")
	}
	oauthConfig = loadOAuthConfig()
	if oauthConfig == nil {
		t.Fatal("could not load isolated OAuth configuration")
	}
	w := httptest.NewRecorder()
	handleGoogleConnect(w, httptest.NewRequest(http.MethodGet, "/oauth/google/connect", nil))
	if w.Code != http.StatusTemporaryRedirect {
		t.Fatalf("status = %d, want redirect", w.Code)
	}
	u, err := url.Parse(w.Header().Get("Location"))
	if err != nil {
		t.Fatal("invalid authorization URL")
	}
	q := u.Query()
	want := []string{
		"https://www.googleapis.com/auth/googlehealth.activity_and_fitness.readonly",
		"https://www.googleapis.com/auth/googlehealth.health_metrics_and_measurements.readonly",
		"https://www.googleapis.com/auth/googlehealth.sleep.readonly",
	}
	got := strings.Fields(q.Get("scope"))
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Errorf("authorization scopes = %v, want %v", got, want)
	}
	for key, value := range map[string]string{"access_type": "offline", "prompt": "consent", "include_granted_scopes": "true", "response_type": "code"} {
		if q.Get(key) != value {
			t.Errorf("%s = %q, want %q", key, q.Get(key), value)
		}
	}
}

func TestGoogleScopeCacheIsAdditiveAndLegacyGrantIsUnknown(t *testing.T) {
	setupGoogleAuthTest(t)
	// Simulate an existing cache, and an unrelated provider that must survive.
	for _, provider := range []string{oauthProvider, "unrelated-provider"} {
		_, err := db.Exec(`INSERT INTO oauth_tokens(provider,access_token,refresh_token,token_type,expiry)
			VALUES(?, 'legacy-access', 'legacy-refresh', 'Bearer', ?)`, provider, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		if err != nil {
			t.Fatal(err)
		}
	}
	token, err := loadTokenFromDB()
	if err != nil {
		t.Fatal(err)
	}
	if _, known := googleTokenScopes(token); known || googleTokenHasScope(token, scopeSleepReadonly) {
		t.Fatal("legacy metadata must be unknown, not inferred from requested scopes")
	}
	if err := saveTokenToDB(googleTestToken(strings.Join(googleHealthOAuthScopes, " "))); err != nil {
		t.Fatal(err)
	}
	token, err = loadTokenFromDB()
	if err != nil || !googleTokenHasScope(token, scopeSleepReadonly) {
		t.Fatal("granted sleep scope did not survive cache round trip")
	}
	var rows int
	if err := db.QueryRow(`SELECT count(*) FROM oauth_tokens`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("token row count = %d, want 2; error = %v", rows, err)
	}
	var otherAccess string
	if err := db.QueryRow(`SELECT access_token FROM oauth_tokens WHERE provider='unrelated-provider'`).Scan(&otherAccess); err != nil || otherAccess != "legacy-access" {
		t.Fatal("scope migration/save changed the unrelated provider")
	}
	var columns int
	if err := db.QueryRow(`SELECT count(*) FROM pragma_table_info('oauth_tokens')`).Scan(&columns); err != nil || columns != 5 {
		t.Fatal("existing token table schema was changed")
	}
}

func TestGoogleRefreshPreservesScopesAndRefreshTokenAndSavesTransportRefresh(t *testing.T) {
	setupGoogleAuthTest(t)
	initial := googleTestToken(strings.Join(googleHealthOAuthScopes, " "))
	initial.Expiry = time.Now().Add(-time.Hour)
	if err := saveTokenToDB(initial); err != nil {
		t.Fatal(err)
	}
	refreshes := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.ParseForm() != nil || r.Form.Get("grant_type") != "refresh_token" {
			t.Error("expected a refresh-token POST")
		}
		refreshes++
		w.Header().Set("Content-Type", "application/json")
		// First token expires inside OAuth's safety margin, forcing another
		// refresh when the returned HTTP transport is actually used.
		expires := 3600
		if refreshes == 1 {
			expires = 1
		}
		fmt.Fprintf(w, `{"access_token":"test-refreshed-%d","token_type":"Bearer","expires_in":%d}`, refreshes, expires)
	}))
	defer srv.Close()
	oauthConfig.Endpoint.TokenURL = srv.URL
	client, err := GetGoogleHTTPClient()
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer api.Close()
	resp, err := client.Get(api.URL)
	if err != nil {
		t.Fatal("authenticated transport request failed")
	}
	resp.Body.Close()
	stored, err := loadTokenFromDB()
	if err != nil {
		t.Fatal(err)
	}
	if refreshes != 2 || stored.AccessToken != "test-refreshed-2" {
		t.Fatal("refresh performed by HTTP transport was not persisted")
	}
	if stored.RefreshToken != initial.RefreshToken || !googleTokenHasScope(stored, scopeSleepReadonly) {
		t.Fatal("refresh omitted metadata and lost original refresh token or granted scopes")
	}
}

func TestGoogleMissingSleepScopeLogsOnceAndKeepsActivityClient(t *testing.T) {
	setupGoogleAuthTest(t)
	buf := captureGoogleTestLogs(t)
	if err := saveTokenToDB(googleTestToken(scopeActivityFitness + " " + scopeHealthMetrics)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		client, err := NewGoogleHealthClient(db)
		if err != nil || client == nil || client.client == nil {
			t.Fatal("missing sleep grant must not disable the activity client")
		}
		if client.sleepScopeGranted || client.sleepCollectionEnabled() {
			t.Fatal("requested scopes must not be treated as granted scopes")
		}
	}
	want := "[GoogleHealth] Sleep scope not granted; reconnect at /oauth/google/connect to authorize sleep.readonly"
	if strings.Count(buf.String(), want) != 1 {
		t.Fatalf("missing-scope warning count = %d, want 1", strings.Count(buf.String(), want))
	}
	for _, secret := range []string{"test-access-token", "test-refresh-token", "test-secret"} {
		if strings.Contains(buf.String(), secret) {
			t.Fatal("credential sentinel leaked into logs")
		}
	}
	// Re-consent replaces the old grant; no restart is needed to unlock a
	// subsequent poll's client and its still-pending sleep bootstrap.
	if err := saveTokenToDB(googleTestToken(strings.Join(googleHealthOAuthScopes, " "))); err != nil {
		t.Fatal(err)
	}
	client, err := NewGoogleHealthClient(db)
	if err != nil || !client.sleepScopeGranted {
		t.Fatal("re-consent did not unlock the next client")
	}
}

func TestGoogleTokenScopeInspectionUsesPostAndRedactsErrors(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		wantError  bool
	}{
		{"granted", `{"scope":"` + scopeSleepReadonly + `"}`, 200, false},
		{"denied", `{"error":"test-secret-token"}`, 400, true},
		{"malformed", `{"scope":`, 200, true},
		{"unknown", `{}`, 200, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.RawQuery != "" {
					t.Error("token must only be sent in a POST body, never in URL")
				}
				if r.ParseForm() != nil || r.PostForm.Get("access_token") != "test-secret-token" {
					t.Error("missing token-info form body")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			scopes, err := inspectGoogleTokenScopes(srv.Client(), srv.URL, "test-secret-token")
			if (err != nil) != tc.wantError {
				t.Fatalf("scope inspection error present = %t, want %t", err != nil, tc.wantError)
			}
			if err != nil && strings.Contains(err.Error(), "test-secret-token") {
				t.Fatal("scope inspection error exposed response/token material")
			}
			if !tc.wantError && scopes != scopeSleepReadonly {
				t.Fatal("scope inspection did not return the actual grant")
			}
		})
	}
}

func TestGoogleScopeMatchingIsExactAndRefreshCannotUpgradeGrant(t *testing.T) {
	previous := googleTestToken(scopeActivityFitness)
	refreshed := &oauth2.Token{AccessToken: "test-new-access"}
	resolved := resolveGoogleTokenScopes(refreshed, previous)
	if googleTokenHasScope(resolved, scopeSleepReadonly) || !googleTokenHasScope(resolved, scopeActivityFitness) {
		t.Fatal("refresh must preserve the actual grant without adding newly requested scopes")
	}
	if googleTokenHasScope(googleTestToken(scopeSleepReadonly+".extra"), scopeSleepReadonly) {
		t.Fatal("scope matching must be exact, not substring matching")
	}
	if googleTokenHasScope(nil, scopeSleepReadonly) {
		t.Fatal("unknown grants must not permit sleep requests")
	}
	// An explicit (possibly reduced) scope response overrides the prior grant.
	resolved = resolveGoogleTokenScopes(googleTestToken(scopeActivityFitness), googleTestToken(scopeSleepReadonly))
	if googleTokenHasScope(resolved, scopeSleepReadonly) {
		t.Fatal("explicit refreshed grant was ignored")
	}
}

func TestGoogleCallbackSavesActualScopesNotRequestedScopes(t *testing.T) {
	setupGoogleAuthTest(t)
	buf := captureGoogleTestLogs(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ParseForm() != nil || r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("code") != "test-code" {
			t.Error("callback did not exchange the authorization code")
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"access_token":"test-access-token","refresh_token":"test-refresh-token","token_type":"Bearer","expires_in":3600,"scope":%q}`, scopeActivityFitness)
	}))
	defer srv.Close()
	oauthConfig.Endpoint.TokenURL = srv.URL
	w := httptest.NewRecorder()
	handleGoogleCallback(w, httptest.NewRequest(http.MethodGet, "/oauth/google/callback?code=test-code", nil).WithContext(context.Background()))
	if w.Code != http.StatusOK {
		t.Fatalf("callback status = %d", w.Code)
	}
	token, err := loadTokenFromDB()
	if err != nil || googleTokenHasScope(token, scopeSleepReadonly) {
		t.Fatal("callback elevated a partial consent to the requested sleep grant")
	}
	if !strings.Contains(buf.String(), "Sleep scope not granted") {
		t.Fatal("partial consent was not diagnosed")
	}
}
