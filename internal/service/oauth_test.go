package service

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/martinsuchenak/rackd/internal/auth"
	"github.com/martinsuchenak/rackd/internal/log"
	"github.com/martinsuchenak/rackd/internal/storage"
	"github.com/martinsuchenak/rackd/pkg/model"
)

func init() {
	// Initialize logger for tests (discard output)
	log.Init("console", "error", io.Discard)
}

// mockOAuthStorage implements the subset of storage.ExtendedStorage needed by OAuth tests.
// It embeds storage.ExtendedStorage to satisfy the interface; unused methods will panic.
type mockOAuthStorage struct {
	storage.ExtendedStorage
	tokens    map[string]*model.OAuthToken             // by ID
	byHash    map[string]*model.OAuthToken             // by token hash
	clients   map[string]*model.OAuthClient            // by ID
	codes     map[string]*model.OAuthAuthorizationCode // by code hash
	users     map[string]*model.User                   // by ID
	perms     map[string]model.Permission              // by "resource:action"
	userPerms map[string][]string                      // userID -> []"resource:action"
}

func newMockOAuthStorage() *mockOAuthStorage {
	m := &mockOAuthStorage{
		tokens:    make(map[string]*model.OAuthToken),
		byHash:    make(map[string]*model.OAuthToken),
		clients:   make(map[string]*model.OAuthClient),
		codes:     make(map[string]*model.OAuthAuthorizationCode),
		users:     make(map[string]*model.User),
		perms:     make(map[string]model.Permission),
		userPerms: make(map[string][]string),
	}
	// Seed a small permission catalog used as scopes_supported.
	for _, s := range []string{"devices:read", "devices:list", "networks:read", "users:delete"} {
		m.perms[s] = model.Permission{Name: s, Resource: s[:strings.Index(s, ":")], Action: s[strings.Index(s, ":")+1:]}
	}
	return m
}

func (m *mockOAuthStorage) CreateOAuthToken(_ context.Context, token *model.OAuthToken) error {
	if token.ID == "" {
		token.ID = "token-" + time.Now().Format("20060102150405.000000000")
	}
	token.CreatedAt = time.Now().UTC()
	m.tokens[token.ID] = token
	m.byHash[token.TokenHash] = token
	return nil
}

func (m *mockOAuthStorage) GetOAuthTokenByHash(_ context.Context, tokenHash string) (*model.OAuthToken, error) {
	token, ok := m.byHash[tokenHash]
	if !ok {
		return nil, storage.ErrOAuthTokenNotFound
	}
	if token.RevokedAt != nil {
		return nil, storage.ErrOAuthTokenRevoked
	}
	if time.Now().After(token.ExpiresAt) {
		return nil, storage.ErrOAuthTokenExpired
	}
	return token, nil
}

func (m *mockOAuthStorage) GetOAuthTokenByHashIncludingRevoked(_ context.Context, tokenHash string) (*model.OAuthToken, error) {
	token, ok := m.byHash[tokenHash]
	if !ok {
		return nil, storage.ErrOAuthTokenNotFound
	}
	return token, nil
}

func (m *mockOAuthStorage) RevokeOAuthToken(_ context.Context, tokenID string) error {
	token, ok := m.tokens[tokenID]
	if !ok {
		return nil
	}
	now := time.Now().UTC()
	token.RevokedAt = &now
	return nil
}

func (m *mockOAuthStorage) ClaimOAuthToken(_ context.Context, tokenID string) (bool, error) {
	token, ok := m.tokens[tokenID]
	if !ok || token.RevokedAt != nil {
		return false, nil
	}
	now := time.Now().UTC()
	token.RevokedAt = &now
	return true, nil
}

func (m *mockOAuthStorage) RevokeOAuthTokenChain(_ context.Context, refreshTokenID string) error {
	now := time.Now().UTC()
	// Revoke the token and all its descendants.
	chain := map[string]bool{refreshTokenID: true}
	for grew := true; grew; {
		grew = false
		for id, token := range m.tokens {
			if !chain[id] && chain[token.ParentTokenID] {
				chain[id], grew = true, true
			}
		}
	}
	for id := range chain {
		if token, ok := m.tokens[id]; ok && token.RevokedAt == nil {
			token.RevokedAt = &now
		}
	}
	return nil
}

func (m *mockOAuthStorage) GetOAuthClient(_ context.Context, clientID string) (*model.OAuthClient, error) {
	client, ok := m.clients[clientID]
	if !ok {
		return nil, storage.ErrOAuthClientNotFound
	}
	return client, nil
}

// ListPermissions returns the test permission catalog (the scopes_supported).
func (m *mockOAuthStorage) ListPermissions(_ context.Context, _ *model.PermissionFilter) ([]model.Permission, error) {
	perms := make([]model.Permission, 0, len(m.perms))
	for _, p := range m.perms {
		perms = append(perms, p)
	}
	return perms, nil
}

// GetUserPermissions returns the permissions held by a user.
func (m *mockOAuthStorage) GetUserPermissions(_ context.Context, userID string) ([]model.Permission, error) {
	perms, ok := m.userPerms[userID]
	if !ok {
		return []model.Permission{}, nil
	}
	result := make([]model.Permission, 0, len(perms))
	for _, name := range perms {
		if p, ok := m.perms[name]; ok {
			result = append(result, p)
		}
	}
	return result, nil
}

func (m *mockOAuthStorage) GetUser(_ context.Context, userID string) (*model.User, error) {
	user, ok := m.users[userID]
	if !ok {
		return nil, storage.ErrUserNotFound
	}
	return user, nil
}

func (m *mockOAuthStorage) CreateOAuthClient(_ context.Context, client *model.OAuthClient) error {
	m.clients[client.ID] = client
	return nil
}

func (m *mockOAuthStorage) CreateUser(_ context.Context, user *model.User) error {
	m.users[user.ID] = user
	return nil
}

func (m *mockOAuthStorage) GetAuthorizationCode(_ context.Context, codeHash string) (*model.OAuthAuthorizationCode, error) {
	code, ok := m.codes[codeHash]
	if !ok {
		return nil, storage.ErrOAuthCodeNotFound
	}
	if code.Used {
		return nil, storage.ErrOAuthCodeUsed
	}
	if time.Now().After(code.ExpiresAt) {
		return nil, storage.ErrOAuthCodeExpired
	}
	return code, nil
}

func (m *mockOAuthStorage) CreateAuthorizationCode(_ context.Context, code *model.OAuthAuthorizationCode) error {
	m.codes[code.CodeHash] = code
	return nil
}

func (m *mockOAuthStorage) MarkAuthorizationCodeUsed(_ context.Context, codeHash string) error {
	code, ok := m.codes[codeHash]
	if !ok {
		return storage.ErrOAuthCodeNotFound
	}
	if code.Used {
		return storage.ErrOAuthCodeUsed
	}
	code.Used = true
	return nil
}

// TestRefreshTokenRotation tests that refresh token rotation works correctly:
// - A new refresh token is issued when using a refresh token
// - The old refresh token is revoked
// - The new refresh token is returned in the response
func TestRefreshTokenRotation(t *testing.T) {
	store := newMockOAuthStorage()
	ctx := context.Background()

	// Setup test data
	_ = store.CreateUser(ctx, &model.User{ID: "user1", Username: "test", PasswordHash: "hash", IsActive: true})
	store.userPerms["user1"] = []string{"devices:read", "devices:list", "networks:read", "users:delete"}
	_ = store.CreateOAuthClient(ctx, &model.OAuthClient{
		ID:           "client1",
		Name:         "Test Client",
		RedirectURIs: []string{"http://localhost/cb"},
	})

	// Create OAuth service
	oauthSvc := NewOAuthService(store, nil, "http://localhost")

	// Create initial refresh token
	refreshPlain, refreshHash, err := auth.GenerateOAuthToken()
	if err != nil {
		t.Fatalf("GenerateOAuthToken failed: %v", err)
	}

	refreshToken := &model.OAuthToken{
		TokenType: "refresh",
		TokenHash: refreshHash,
		ClientID:  "client1",
		UserID:    "user1",
		Scope:     "devices:read",
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := store.CreateOAuthToken(ctx, refreshToken); err != nil {
		t.Fatalf("CreateOAuthToken failed: %v", err)
	}

	// Use refresh token to get new access token
	resp, err := oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: refreshPlain,
		ClientID:     "client1",
	})
	if err != nil {
		t.Fatalf("RefreshAccessToken failed: %v", err)
	}

	// Verify response contains both access and refresh tokens
	if resp.AccessToken == "" {
		t.Error("expected access token in response")
	}
	if resp.RefreshToken == "" {
		t.Error("expected refresh token in response (rotation)")
	}
	if resp.TokenType != "Bearer" {
		t.Errorf("expected token type Bearer, got %s", resp.TokenType)
	}

	// Verify old refresh token is revoked
	oldToken, err := store.GetOAuthTokenByHashIncludingRevoked(ctx, refreshHash)
	if err != nil {
		t.Fatalf("GetOAuthTokenByHashIncludingRevoked failed: %v", err)
	}
	if oldToken.RevokedAt == nil {
		t.Error("expected old refresh token to be revoked")
	}

	// Verify old refresh token can no longer be used normally
	_, err = store.GetOAuthTokenByHash(ctx, refreshHash)
	if err != storage.ErrOAuthTokenRevoked {
		t.Errorf("expected ErrOAuthTokenRevoked for old token, got %v", err)
	}

	// Verify new refresh token is valid
	newToken, err := store.GetOAuthTokenByHash(ctx, auth.HashToken(resp.RefreshToken))
	if err != nil {
		t.Fatalf("GetOAuthTokenByHash for new refresh token failed: %v", err)
	}
	if newToken.RevokedAt != nil {
		t.Error("expected new refresh token to NOT be revoked")
	}
	if newToken.TokenType != "refresh" {
		t.Errorf("expected token type refresh, got %s", newToken.TokenType)
	}
}

// TestRefreshTokenReplayDetection tests that replay attacks are detected:
// - If a revoked refresh token is reused, it's detected as a replay attack
// - The token chain is revoked to prevent further abuse
func TestRefreshTokenReplayDetection(t *testing.T) {
	store := newMockOAuthStorage()
	ctx := context.Background()

	// Setup test data
	_ = store.CreateUser(ctx, &model.User{ID: "user1", Username: "test", PasswordHash: "hash", IsActive: true})
	store.userPerms["user1"] = []string{"devices:read", "devices:list", "networks:read", "users:delete"}
	_ = store.CreateOAuthClient(ctx, &model.OAuthClient{
		ID:           "client1",
		Name:         "Test Client",
		RedirectURIs: []string{"http://localhost/cb"},
	})

	// Create OAuth service
	oauthSvc := NewOAuthService(store, nil, "http://localhost")

	// Create initial refresh token
	refreshPlain, refreshHash, err := auth.GenerateOAuthToken()
	if err != nil {
		t.Fatalf("GenerateOAuthToken failed: %v", err)
	}

	refreshToken := &model.OAuthToken{
		ID:        "refresh-token-1",
		TokenType: "refresh",
		TokenHash: refreshHash,
		ClientID:  "client1",
		UserID:    "user1",
		Scope:     "devices:read",
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := store.CreateOAuthToken(ctx, refreshToken); err != nil {
		t.Fatalf("CreateOAuthToken failed: %v", err)
	}

	// First use - should succeed and rotate token
	resp1, err := oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: refreshPlain,
		ClientID:     "client1",
	})
	if err != nil {
		t.Fatalf("First RefreshAccessToken failed: %v", err)
	}
	if resp1.RefreshToken == "" {
		t.Error("expected rotated refresh token in first response")
	}

	// Create an access token that has the old refresh token as parent
	// (simulating what would happen in a real scenario)
	accessToken := &model.OAuthToken{
		ID:            "access-token-1",
		TokenType:     "access",
		TokenHash:     "access-hash-1",
		ClientID:      "client1",
		UserID:        "user1",
		Scope:         "devices:read",
		ExpiresAt:     time.Now().Add(1 * time.Hour),
		ParentTokenID: refreshToken.ID,
	}
	_ = store.CreateOAuthToken(ctx, accessToken)

	// Second use of the same (now revoked) refresh token - should be detected as replay
	_, err = oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: refreshPlain,
		ClientID:     "client1",
	})
	if err != storage.ErrOAuthTokenRevoked {
		t.Errorf("expected ErrOAuthTokenRevoked for replay attempt, got %v", err)
	}

	// Verify the access token in the chain was also revoked (replay mitigation)
	revokedAccess, err := store.GetOAuthTokenByHashIncludingRevoked(ctx, "access-hash-1")
	if err != nil {
		t.Fatalf("GetOAuthTokenByHashIncludingRevoked for access token failed: %v", err)
	}
	if revokedAccess.RevokedAt == nil {
		t.Error("expected access token in chain to be revoked after replay detection")
	}
}

// TestRefreshTokenInvalidClient tests that using wrong client ID fails
func TestRefreshTokenInvalidClient(t *testing.T) {
	store := newMockOAuthStorage()
	ctx := context.Background()

	// Setup test data
	_ = store.CreateUser(ctx, &model.User{ID: "user1", Username: "test", PasswordHash: "hash", IsActive: true})
	store.userPerms["user1"] = []string{"devices:read", "devices:list", "networks:read", "users:delete"}
	_ = store.CreateOAuthClient(ctx, &model.OAuthClient{
		ID:           "client1",
		Name:         "Test Client",
		RedirectURIs: []string{"http://localhost/cb"},
	})

	// Create OAuth service
	oauthSvc := NewOAuthService(store, nil, "http://localhost")

	// Create refresh token
	refreshPlain, refreshHash, err := auth.GenerateOAuthToken()
	if err != nil {
		t.Fatalf("GenerateOAuthToken failed: %v", err)
	}

	refreshToken := &model.OAuthToken{
		TokenType: "refresh",
		TokenHash: refreshHash,
		ClientID:  "client1",
		UserID:    "user1",
		Scope:     "devices:read",
		ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	if err := store.CreateOAuthToken(ctx, refreshToken); err != nil {
		t.Fatalf("CreateOAuthToken failed: %v", err)
	}

	// Try to use with wrong client ID
	_, err = oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: refreshPlain,
		ClientID:     "wrong-client",
	})
	if err != ErrOAuthInvalidClient {
		t.Errorf("expected ErrOAuthInvalidClient, got %v", err)
	}
}

// TestConfidentialClientSecretRequired verifies that confidential clients must
// authenticate with their client_secret at the token endpoint (RFC 6749 §4.1.3/§6),
// for both the authorization_code and refresh_token grants.
func TestConfidentialClientSecretRequired(t *testing.T) {
	store := newMockOAuthStorage()
	ctx := context.Background()

	secret := "super-secret-client-credential"
	secretHash := auth.HashToken(secret)
	_ = store.CreateOAuthClient(ctx, &model.OAuthClient{
		ID:             "confidential-client",
		Name:           "Confidential Client",
		RedirectURIs:   []string{"http://localhost/cb"},
		IsConfidential: true,
		SecretHash:     secretHash,
	})
	_ = store.CreateUser(ctx, &model.User{ID: "user1", Username: "test", PasswordHash: "hash", IsActive: true})
	store.userPerms["user1"] = []string{"devices:read", "devices:list", "networks:read", "users:delete"}

	oauthSvc := NewOAuthService(store, nil, "http://localhost")

	// Create an authorization code issued to the confidential client
	codePlain, codeHash, err := auth.GenerateOAuthToken()
	if err != nil {
		t.Fatalf("GenerateOAuthToken failed: %v", err)
	}
	if err := store.CreateAuthorizationCode(ctx, &model.OAuthAuthorizationCode{
		CodeHash:    codeHash,
		ClientID:    "confidential-client",
		UserID:      "user1",
		RedirectURI: "http://localhost/cb",
		Scope:       "devices:read",
		ExpiresAt:   time.Now().Add(10 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateAuthorizationCode failed: %v", err)
	}

	baseReq := model.OAuthTokenRequest{
		GrantType:   "authorization_code",
		Code:        codePlain,
		RedirectURI: "http://localhost/cb",
		ClientID:    "confidential-client",
	}

	// 1. Missing secret must fail
	req := baseReq
	if _, err := oauthSvc.ExchangeCode(ctx, &req); err != ErrOAuthInvalidClientSecret {
		t.Errorf("exchange without secret: expected ErrOAuthInvalidClientSecret, got %v", err)
	}
	if store.codes[codeHash].Used {
		t.Error("failed client auth must not burn the authorization code")
	}

	// 2. Wrong secret must fail
	req = baseReq
	req.ClientSecret = "wrong-secret"
	if _, err := oauthSvc.ExchangeCode(ctx, &req); err != ErrOAuthInvalidClientSecret {
		t.Errorf("exchange with wrong secret: expected ErrOAuthInvalidClientSecret, got %v", err)
	}
	if store.codes[codeHash].Used {
		t.Error("failed client auth must not burn the authorization code")
	}

	// 3. Correct secret must succeed
	req = baseReq
	req.ClientSecret = secret
	resp, err := oauthSvc.ExchangeCode(ctx, &req)
	if err != nil {
		t.Fatalf("exchange with correct secret failed: %v", err)
	}
	if resp.RefreshToken == "" {
		t.Fatal("expected refresh token in response")
	}

	// 4. Refresh grant also requires the secret
	_, err = oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: resp.RefreshToken,
		ClientID:     "confidential-client",
	})
	if err != ErrOAuthInvalidClientSecret {
		t.Errorf("refresh without secret: expected ErrOAuthInvalidClientSecret, got %v", err)
	}

	_, err = oauthSvc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
		GrantType:    "refresh_token",
		RefreshToken: resp.RefreshToken,
		ClientID:     "confidential-client",
		ClientSecret: secret,
	})
	if err != nil {
		t.Fatalf("refresh with correct secret failed: %v", err)
	}
}

func (m *mockOAuthStorage) RecordAudit(context.Context, string, string, string, any) {}

func (m *mockOAuthStorage) RecordAuditFailure(context.Context, string, string, string, any, string) {}

// A refresh may narrow its token's scope but never widen it: a requested
// scope that matches none of the token's scopes is refused, rather than read
// as "no restriction" and granting everything the user holds.
func TestRefreshTokenScopeNeverWidens(t *testing.T) {
	ctx := context.Background()
	newToken := func(t *testing.T, store *mockOAuthStorage, scope string) string {
		t.Helper()
		plain, hash, err := auth.GenerateOAuthToken()
		if err != nil {
			t.Fatal(err)
		}
		if err := store.CreateOAuthToken(ctx, &model.OAuthToken{
			TokenType: "refresh", TokenHash: hash, ClientID: "client1", UserID: "user1",
			Scope: scope, ExpiresAt: time.Now().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
		return plain
	}
	setup := func() (*mockOAuthStorage, *OAuthService) {
		store := newMockOAuthStorage()
		_ = store.CreateUser(ctx, &model.User{ID: "user1", Username: "test", PasswordHash: "hash", IsActive: true})
		store.userPerms["user1"] = []string{"devices:read", "devices:list", "networks:read", "users:delete"}
		_ = store.CreateOAuthClient(ctx, &model.OAuthClient{ID: "client1", Name: "c", RedirectURIs: []string{"http://localhost/cb"}})
		return store, NewOAuthService(store, nil, "http://localhost")
	}

	for _, requested := range []string{"*", "users:delete", "x:y", "users:delete networks:read"} {
		t.Run("refused "+requested, func(t *testing.T) {
			store, svc := setup()
			_, err := svc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
				GrantType: "refresh_token", RefreshToken: newToken(t, store, "devices:read"),
				ClientID: "client1", Scope: requested,
			})
			if !errors.Is(err, ErrOAuthInvalidScope) {
				t.Fatalf("refresh with scope %q = %v; want ErrOAuthInvalidScope", requested, err)
			}
		})
	}

	for requested, want := range map[string]string{
		"":                          "devices:read devices:list",
		"devices:list":              "devices:list",
		"devices:list users:delete": "devices:list",
	} {
		t.Run("narrows "+requested, func(t *testing.T) {
			store, svc := setup()
			resp, err := svc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
				GrantType: "refresh_token", RefreshToken: newToken(t, store, "devices:read devices:list"),
				ClientID: "client1", Scope: requested,
			})
			if err != nil {
				t.Fatal(err)
			}
			if resp.Scope != want {
				t.Errorf("refresh with scope %q granted %q; want %q", requested, resp.Scope, want)
			}
		})
	}

	// A legacy "*" token still collapses to what the user holds.
	t.Run("legacy wildcard", func(t *testing.T) {
		store, svc := setup()
		resp, err := svc.RefreshAccessToken(ctx, &model.OAuthTokenRequest{
			GrantType: "refresh_token", RefreshToken: newToken(t, store, "*"), ClientID: "client1",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got := auth.ParseScopes(resp.Scope); len(got) != 4 {
			t.Errorf("legacy wildcard refresh granted %q; want the user's 4 permissions", resp.Scope)
		}
	})
}
