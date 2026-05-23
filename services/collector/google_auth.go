package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"
)

const (
	// Steps and activity data require the activity_and_fitness scope
	scopeActivityFitness = "https://www.googleapis.com/auth/googlehealth.activity_and_fitness.readonly"
	// Heart rate data requires the health_metrics scope
	scopeHealthMetrics = "https://www.googleapis.com/auth/googlehealth.health_metrics_and_measurements.readonly"
	oauthProvider      = "google_health"
)

var oauthConfig *oauth2.Config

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

	config, err := google.ConfigFromJSON(credBytes, scopeActivityFitness, scopeHealthMetrics)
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
		log.Printf("[GoogleHealth] Token exchange failed: %v", err)
		http.Error(w, fmt.Sprintf("Token exchange failed: %v", err), http.StatusInternalServerError)
		return
	}

	// Save tokens to DB
	if err := saveTokenToDB(token); err != nil {
		log.Printf("[GoogleHealth] Failed to save token: %v", err)
		http.Error(w, "Failed to save token", http.StatusInternalServerError)
		return
	}

	log.Printf("[GoogleHealth] OAuth2 authorization successful! Token saved.")

	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<html><body>
		<h2>✅ Google Health Connected!</h2>
		<p>BetaDaemon will now sync step count and heart rate data from your Pixel Watch.</p>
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
	_, err := db.Exec(`DELETE FROM oauth_tokens WHERE provider = ?`, oauthProvider)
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
	if oauthConfig == nil {
		return nil, fmt.Errorf("OAuth config not loaded")
	}

	token, err := loadTokenFromDB()
	if err != nil {
		return nil, fmt.Errorf("no stored token: %v", err)
	}

	// Create a token source that auto-refreshes
	tokenSource := oauthConfig.TokenSource(context.Background(), token)

	// Get the (possibly refreshed) token
	newToken, err := tokenSource.Token()
	if err != nil {
		return nil, fmt.Errorf("token refresh failed: %v", err)
	}

	// If the token was refreshed, save the new one
	if newToken.AccessToken != token.AccessToken {
		if err := saveTokenToDB(newToken); err != nil {
			log.Printf("[GoogleHealth] Warning: failed to save refreshed token: %v", err)
		}
	}

	// Wrap the OAuth2 transport with a timeout to prevent stalling on slow API responses
	baseClient := oauth2.NewClient(context.Background(), tokenSource)
	return &http.Client{
		Transport: baseClient.Transport,
		Timeout:   30 * time.Second,
	}, nil
}

func saveTokenToDB(token *oauth2.Token) error {
	_, err := db.Exec(`INSERT OR REPLACE INTO oauth_tokens (provider, access_token, refresh_token, token_type, expiry)
		VALUES (?, ?, ?, ?, ?)`,
		oauthProvider,
		token.AccessToken,
		token.RefreshToken,
		token.TokenType,
		token.Expiry.UTC().Format(time.RFC3339),
	)
	return err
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

	return &oauth2.Token{
		AccessToken:  accessToken,
		RefreshToken: refreshToken,
		TokenType:    tokenType,
		Expiry:       expiry,
	}, nil
}
