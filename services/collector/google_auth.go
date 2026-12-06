package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	// Steps and activity data require the activity_and_fitness scope
	scopeActivityFitness = "https://www.googleapis.com/auth/googlehealth.activity_and_fitness.readonly"
	// Heart rate data requires the health_metrics scope
	scopeHealthMetrics = "https://www.googleapis.com/auth/googlehealth.health_metrics_and_measurements.readonly"
	// Sleep is a separate permission; refreshing an HR/steps grant cannot add it.
	scopeSleepReadonly = "https://www.googleapis.com/auth/googlehealth.sleep.readonly"
	oauthProvider      = "google_health"
)

var oauthConfig *oauth2.Config

var googleHealthOAuthScopes = []string{scopeActivityFitness, scopeHealthMetrics, scopeSleepReadonly}

var sleepScopeMissingLog sync.Once
var sleepScopeUnknownLog sync.Once

// loadOAuthConfig reads the credentials.json file and initializes the OAuth2 config.
// Returns nil if credentials.json is not found (graceful degradation).
func loadOAuthConfig() *oauth2.Config {
	// Try multiple paths for credentials.json
	paths := []string{
		"../../credentials.json",
		"credentials.json",
	}

	var credBytes []byte
	var err error
	for _, p := range paths {
		credBytes, err = os.ReadFile(p)
		if err == nil {
			break
		}
	}
	if err != nil {
		log.Printf("[GoogleHealth] No credentials.json found — Google Health integration disabled")
		return nil
	}

	config, err := google.ConfigFromJSON(credBytes, googleHealthOAuthScopes...)
	if err != nil {
		log.Printf("[GoogleHealth] Failed to parse credentials.json: %v", err)
		return nil
	}

	return config
}

// RegisterGoogleAuthRoutes adds OAuth2 endpoints to the HTTP mux.
func RegisterGoogleAuthRoutes(mux *http.ServeMux) {
	oauthConfig = loadOAuthConfig()
	if oauthConfig == nil {
		return
	}

	mux.HandleFunc("/oauth/google/connect", handleGoogleConnect)
	mux.HandleFunc("/oauth/google/callback", handleGoogleCallback)
	mux.HandleFunc("/oauth/google/status", handleGoogleStatus)
	mux.HandleFunc("/oauth/google/disconnect", handleGoogleDisconnect)

	log.Printf("[GoogleHealth] OAuth routes registered (/oauth/google/connect, /callback, /status)")
}

func handleGoogleConnect(w http.ResponseWriter, r *http.Request) {
	if oauthConfig == nil {
		http.Error(w, "Google Health not configured", http.StatusServiceUnavailable)
		return
	}

	// Use "offline" access type to get a refresh token
	url := oauthConfig.AuthCodeURL("betadaemon-state",
		oauth2.AccessTypeOffline,
		oauth2.SetAuthURLParam("prompt", "consent"),
		oauth2.SetAuthURLParam("include_granted_scopes", "true"),
	)
	http.Redirect(w, r, url, http.StatusTemporaryRedirect)
}

func handleGoogleCallback(w http.ResponseWriter, r *http.Request) {
	if oauthConfig == nil {
		http.Error(w, "Google Health not configured", http.StatusServiceUnavailable)
		return
	}

	code := r.URL.Query().Get("code")
	if code == "" {
		http.Error(w, "Missing authorization code", http.StatusBadRequest)
		return
	}

	// Exchange auth code for tokens
	token, err := oauthConfig.Exchange(context.Background(), code)
	if err != nil {
		// OAuth error bodies can contain credential material. Never echo them.
		log.Printf("[GoogleHealth] Token exchange failed; reconnect to retry")
		http.Error(w, "Token exchange failed", http.StatusInternalServerError)
		return
	}
	// A token response may omit scope. Verify the actual grant rather than
	// assuming all requested permissions were accepted (granular consent).
	token = resolveGoogleTokenScopes(token, nil)

	// Save tokens to DB
	if err := saveTokenToDB(token); err != nil {
		log.Printf("[GoogleHealth] Failed to save token: %v", err)
		http.Error(w, "Failed to save token", http.StatusInternalServerError)
		return
	}

	log.Printf("[GoogleHealth] OAuth2 authorization successful! Token saved.")
	logGoogleSleepScope(token)
	if googleTokenHasScope(token, scopeSleepReadonly) {
		log.Printf("[GoogleHealth] Sleep scope granted; sleep.readonly authorized")
	}

	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<html><body>
		<h2>✅ Google Health Connected!</h2>
		<p>BetaDaemon will sync steps, heart rate, and sleep for the permissions you granted.</p>
		<p>You can close this tab.</p>
	</body></html>`)
}

func handleGoogleStatus(w http.ResponseWriter, r *http.Request) {
	token, err := loadTokenFromDB()
	connected := err == nil && token != nil && token.RefreshToken != ""

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]bool{"connected": connected})
}

func handleGoogleDisconnect(w http.ResponseWriter, r *http.Request) {
	err := ensureGoogleScopeSchema()
	if err == nil {
		var tx *sql.Tx
		tx, err = db.Begin()
		if err == nil {
			defer tx.Rollback()
			_, err = tx.Exec(`DELETE FROM google_health_oauth_scopes WHERE provider = ?`, oauthProvider)
			if err == nil {
				_, err = tx.Exec(`DELETE FROM oauth_tokens WHERE provider = ?`, oauthProvider)
			}
			if err == nil {
				err = tx.Commit()
			}
		}
	}
	if err != nil {
		http.Error(w, "Failed to clear token", http.StatusInternalServerError)
		return
	}
	log.Printf("[GoogleHealth] Token cleared — re-authorization required")

	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(map[string]string{"status": "disconnected"})
}

// GetGoogleHTTPClient returns an authenticated HTTP client using stored tokens.
// Returns nil, error if not authenticated.
func GetGoogleHTTPClient() (*http.Client, error) {
	client, _, err := getGoogleHTTPClientAndToken()
	return client, err
}

func getGoogleHTTPClientAndToken() (*http.Client, *oauth2.Token, error) {
	if oauthConfig == nil {
		return nil, nil, fmt.Errorf("OAuth config not loaded")
	}

	token, err := loadTokenFromDB()
	if err != nil {
		return nil, nil, fmt.Errorf("no stored token: %v", err)
	}

	// Persist refreshes performed both here and later by the HTTP transport.
	// ReuseTokenSource serializes access to the saving source and its metadata.
	tokenSource := oauth2.ReuseTokenSource(nil, &googleSavingTokenSource{
		source: oauthConfig.TokenSource(context.Background(), token), previous: token,
	})

	// Get the (possibly refreshed) token
	newToken, err := tokenSource.Token()
	if err != nil {
		return nil, nil, err
	}

	// Wrap the OAuth2 transport with a timeout to prevent stalling on slow API responses
	baseClient := oauth2.NewClient(context.Background(), tokenSource)
	return &http.Client{
		Transport: baseClient.Transport,
		Timeout:   30 * time.Second,
	}, newToken, nil
}

// Scope metadata is additive and separate from the existing token table. A
// missing row means UNKNOWN, never "all scopes in oauthConfig were granted".
// Lazy initialization also supports databases created before sleep collection.
func ensureGoogleScopeSchema() error {
	_, err := db.Exec(`CREATE TABLE IF NOT EXISTS google_health_oauth_scopes (
		provider TEXT PRIMARY KEY,
		granted_scopes TEXT NOT NULL
	)`)
	return err
}

func saveTokenToDB(token *oauth2.Token) error {
	if err := ensureGoogleScopeSchema(); err != nil {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO oauth_tokens (provider, access_token, refresh_token, token_type, expiry)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(provider) DO UPDATE SET
		access_token = excluded.access_token,
		refresh_token = CASE WHEN excluded.refresh_token = '' THEN oauth_tokens.refresh_token ELSE excluded.refresh_token END,
		token_type = excluded.token_type, expiry = excluded.expiry`,
		oauthProvider,
		token.AccessToken,
		token.RefreshToken,
		token.TokenType,
		token.Expiry.UTC().Format(time.RFC3339),
	)
	if err != nil {
		return err
	}
	if scopes, known := googleTokenScopes(token); known {
		_, err = tx.Exec(`INSERT INTO google_health_oauth_scopes (provider, granted_scopes)
			VALUES (?, ?) ON CONFLICT(provider) DO UPDATE SET granted_scopes = excluded.granted_scopes`, oauthProvider, scopes)
	} else {
		// Do not attach an old user's grant to a new, unverified authorization.
		_, err = tx.Exec(`DELETE FROM google_health_oauth_scopes WHERE provider = ?`, oauthProvider)
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func loadTokenFromDB() (*oauth2.Token, error) {
	var accessToken, refreshToken, tokenType, expiryStr string
	err := db.QueryRow(`SELECT access_token, refresh_token, token_type, expiry FROM oauth_tokens WHERE provider = ?`,
		oauthProvider).Scan(&accessToken, &refreshToken, &tokenType, &expiryStr)
	if err != nil {
		if err == sql.ErrNoRows {
			return nil, fmt.Errorf("no token found for provider %s", oauthProvider)
		}
		return nil, err
	}

	expiry, err := time.Parse(time.RFC3339, expiryStr)
	if err != nil {
		return nil, fmt.Errorf("failed to parse token expiry: %v", err)
	}

	token := &oauth2.Token{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		TokenType:    tokenType,
		Expiry:       expiry,
	}
	if err := ensureGoogleScopeSchema(); err != nil {
		return nil, err
	}
	var scopes string
	err = db.QueryRow(`SELECT granted_scopes FROM google_health_oauth_scopes WHERE provider = ?`, oauthProvider).Scan(&scopes)
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}
	if err == nil {
		token = token.WithExtra(map[string]interface{}{"scope": scopes})
	}
	return token, nil
}

func googleTokenScopes(token *oauth2.Token) (string, bool) {
	if token == nil {
		return "", false
	}
	scopes, known := token.Extra("scope").(string)
	return strings.Join(strings.Fields(scopes), " "), known
}

func googleTokenHasScope(token *oauth2.Token, scope string) bool {
	scopes, _ := googleTokenScopes(token)
	for _, granted := range strings.Fields(scopes) {
		if granted == scope {
			return true
		}
	}
	return false
}

// Google access tokens are opaque, not JWTs. Legacy cache rows have no scope
// metadata, so ask Google's token-info endpoint over TLS. POST keeps the token
// out of URLs, request logs, and URL-bearing errors. Never log response bodies.
func inspectGoogleTokenScopes(client *http.Client, endpoint, accessToken string) (string, error) {
	form := url.Values{"access_token": {accessToken}}
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return "", fmt.Errorf("token scope inspection request failed")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("token scope inspection unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("token scope inspection returned status %d", resp.StatusCode)
	}
	var info struct {
		Scope *string `json:"scope"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&info); err != nil || info.Scope == nil {
		return "", fmt.Errorf("token scope inspection returned no valid scope metadata")
	}
	return strings.Join(strings.Fields(*info.Scope), " "), nil
}

func resolveGoogleTokenScopes(token, previous *oauth2.Token) *oauth2.Token {
	if _, known := googleTokenScopes(token); known {
		return token
	}
	// RFC 6749: an omitted scope on refresh retains the original grant. Only
	// refresh callers pass previous; a new consent must be checked independently.
	if scopes, known := googleTokenScopes(previous); known {
		return token.WithExtra(map[string]interface{}{"scope": scopes})
	}
	scopes, err := inspectGoogleTokenScopes(&http.Client{Timeout: 10 * time.Second},
		"https://oauth2.googleapis.com/tokeninfo", token.AccessToken)
	if err != nil {
		sleepScopeUnknownLog.Do(func() {
			log.Printf("[GoogleHealth] Granted scopes could not be verified; sleep skipped; reconnect at /oauth/google/connect to authorize sleep.readonly")
		})
		return token
	}
	return token.WithExtra(map[string]interface{}{"scope": scopes})
}

func logGoogleSleepScope(token *oauth2.Token) {
	if _, known := googleTokenScopes(token); known && !googleTokenHasScope(token, scopeSleepReadonly) {
		sleepScopeMissingLog.Do(func() {
			log.Printf("[GoogleHealth] Sleep scope not granted; reconnect at /oauth/google/connect to authorize sleep.readonly")
		})
	}
}

type googleSavingTokenSource struct {
	source   oauth2.TokenSource
	previous *oauth2.Token
}

func (s *googleSavingTokenSource) Token() (*oauth2.Token, error) {
	token, err := s.source.Token()
	if err != nil {
		return nil, fmt.Errorf("Google OAuth token refresh failed; reconnect at /oauth/google/connect")
	}
	token = resolveGoogleTokenScopes(token, s.previous)
	oldScopes, oldKnown := googleTokenScopes(s.previous)
	scopes, known := googleTokenScopes(token)
	if s.previous == nil || token.AccessToken != s.previous.AccessToken || oldKnown != known || oldScopes != scopes {
		if err := saveTokenToDB(token); err != nil {
			log.Printf("[GoogleHealth] Warning: failed to save refreshed token/scope metadata")
		}
	}
	s.previous = token
	logGoogleSleepScope(token)
	return token, nil
}
