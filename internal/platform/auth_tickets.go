package platform

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	authTokenPath    = "/api/v1/auth/token"
	ticketPrefix     = "rht_"
	ticketLifetime   = time.Hour
	pbkdf2Iterations = 100000
	pbkdf2SaltBytes  = 16
	pbkdf2KeyBytes   = 32
)

var (
	apiUsernamePattern = regexp.MustCompile(`^[A-Za-z0-9._-]{3,64}$`)
	dummyPasswordHash  = func() string {
		salt := make([]byte, pbkdf2SaltBytes)
		key, err := pbkdf2.Key(sha256.New, "rulehub-dummy-constant-time-password", salt, pbkdf2Iterations, pbkdf2KeyBytes)
		if err != nil {
			panic(err)
		}
		return formatPasswordHash(pbkdf2Iterations, salt, key)
	}()
)

type authTicketClaims struct {
	KeyID        string `json:"k"`
	TokenVersion int    `json:"v"`
	IssuedAt     int64  `json:"iat"`
	ExpiresAt    int64  `json:"exp"`
}

func invalidTicket() *problem {
	return issue(http.StatusUnauthorized, "INVALID_TICKET", "访问票据无效或已失效，请通过 POST /api/v1/auth/token 使用账号密码重新换票", "")
}

func ticketExpired() *problem {
	return issue(http.StatusUnauthorized, "TICKET_EXPIRED", "访问票据已过期，请通过 POST /api/v1/auth/token 使用账号密码重新换票", "")
}

func invalidCredentials() *problem {
	return issue(http.StatusUnauthorized, "INVALID_CREDENTIALS", "账号或密码错误，或凭据已撤销", "")
}

func formatPasswordHash(iterations int, salt, derived []byte) string {
	return fmt.Sprintf("pbkdf2-sha256$%d$%s$%s",
		iterations,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(derived),
	)
}

func hashPassword(password string) (string, error) {
	salt := make([]byte, pbkdf2SaltBytes)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, pbkdf2Iterations, pbkdf2KeyBytes)
	if err != nil {
		return "", err
	}
	return formatPasswordHash(pbkdf2Iterations, salt, derived), nil
}

func verifyPassword(encodedHash, password string) bool {
	parts := strings.Split(encodedHash, "$")
	if len(parts) != 4 || parts[0] != "pbkdf2-sha256" {
		return false
	}
	iterations, err := strconv.Atoi(parts[1])
	if err != nil || iterations < 10000 || iterations > 2000000 {
		return false
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[2])
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := base64.RawStdEncoding.DecodeString(parts[3])
	if err != nil || len(expected) == 0 {
		return false
	}
	derived, err := pbkdf2.Key(sha256.New, password, salt, iterations, len(expected))
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(derived, expected) == 1
}

func generateAPIUsername() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ak_" + hex.EncodeToString(b[:])
}

func generateAPIPassword() string {
	return randomToken()
}

func validateCustomPassword(password string) error {
	n := utf8.RuneCountInString(password)
	if n < 12 || n > 128 || strings.ContainsFunc(password, unicode.IsControl) {
		return invalid("密码须为 12 至 128 个可见字符", "/password")
	}
	return nil
}

func (s *Server) ticketCipher() cipher.AEAD {
	h := sha256.New()
	h.Write([]byte("rulehub/auth-ticket/v1\x00"))
	h.Write(s.cursorKey)
	derived := h.Sum(nil)
	block, err := aes.NewCipher(derived)
	if err != nil {
		panic(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		panic(err)
	}
	return gcm
}

func (s *Server) issueTicket(keyID string, tokenVersion int, now time.Time) (string, time.Time, error) {
	if keyID == "" || tokenVersion < 1 {
		return "", time.Time{}, errors.New("invalid ticket subject")
	}
	issuedAt := now.UTC().Truncate(time.Second)
	expiresAt := issuedAt.Add(ticketLifetime)
	claims := authTicketClaims{
		KeyID:        keyID,
		TokenVersion: tokenVersion,
		IssuedAt:     issuedAt.Unix(),
		ExpiresAt:    expiresAt.Unix(),
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", time.Time{}, err
	}
	gcm := s.ticketCipher()
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", time.Time{}, err
	}
	sealed := gcm.Seal(nonce, nonce, payload, nil)
	return ticketPrefix + base64.RawURLEncoding.EncodeToString(sealed), expiresAt, nil
}

func (s *Server) parseTicket(raw string, now time.Time) (authTicketClaims, error) {
	var claims authTicketClaims
	if !strings.HasPrefix(raw, ticketPrefix) {
		return claims, invalidTicket()
	}
	encoded := strings.TrimPrefix(raw, ticketPrefix)
	if encoded == "" || len(encoded) > 4096 {
		return claims, invalidTicket()
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return claims, invalidTicket()
	}
	gcm := s.ticketCipher()
	if len(data) <= gcm.NonceSize() {
		return claims, invalidTicket()
	}
	nonceSize := gcm.NonceSize()
	clear, err := gcm.Open(nil, data[:nonceSize], data[nonceSize:], nil)
	if err != nil {
		return claims, invalidTicket()
	}
	dec := json.NewDecoder(bytes.NewReader(clear))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&claims); err != nil {
		return authTicketClaims{}, invalidTicket()
	}
	if claims.KeyID == "" || claims.TokenVersion < 1 || claims.ExpiresAt <= 0 {
		return authTicketClaims{}, invalidTicket()
	}
	if now.UTC().Unix() >= claims.ExpiresAt {
		return authTicketClaims{}, ticketExpired()
	}
	return claims, nil
}

func extractBearerOrAPIKey(r *http.Request) string {
	if r == nil {
		return ""
	}
	auth := strings.Fields(r.Header.Get("Authorization"))
	if len(auth) == 2 && strings.EqualFold(auth[0], "Bearer") {
		return strings.TrimSpace(auth[1])
	}
	return strings.TrimSpace(r.Header.Get("X-API-Key"))
}

// authTokenLimiter provides bounded in-memory sliding-window rate limiting
// for POST /api/v1/auth/token against credential stuffing and brute-force attacks.
type authTokenLimiter struct {
	mu       sync.Mutex
	ipHits   map[string][]time.Time
	userFail map[string][]time.Time
}

const (
	authTokenWindow         = time.Minute
	authTokenMaxIPPerWindow = 60
	authTokenMaxUserFails   = 15
	authTokenMaxBuckets     = 1024
)

func pruneTimestamps(items []time.Time, cutoff time.Time) []time.Time {
	kept := items[:0]
	for _, ts := range items {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	return kept
}

func (l *authTokenLimiter) allow(ip, username string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	cutoff := now.Add(-authTokenWindow)
	if l.ipHits == nil {
		l.ipHits = map[string][]time.Time{}
	}
	if l.userFail == nil {
		l.userFail = map[string][]time.Time{}
	}
	if len(l.ipHits) > authTokenMaxBuckets {
		for k, v := range l.ipHits {
			if kept := pruneTimestamps(v, cutoff); len(kept) == 0 {
				delete(l.ipHits, k)
			} else {
				l.ipHits[k] = kept
			}
		}
	}
	if len(l.userFail) > authTokenMaxBuckets {
		for k, v := range l.userFail {
			if kept := pruneTimestamps(v, cutoff); len(kept) == 0 {
				delete(l.userFail, k)
			} else {
				l.userFail[k] = kept
			}
		}
	}
	if ip != "" {
		hits := pruneTimestamps(l.ipHits[ip], cutoff)
		if len(hits) >= authTokenMaxIPPerWindow {
			l.ipHits[ip] = hits
			return false
		}
		l.ipHits[ip] = append(hits, now)
	}
	if username != "" {
		fails := pruneTimestamps(l.userFail[username], cutoff)
		if len(fails) == 0 {
			delete(l.userFail, username)
		} else {
			l.userFail[username] = fails
		}
		if len(fails) >= authTokenMaxUserFails {
			return false
		}
	}
	return true
}

func (l *authTokenLimiter) recordFailure(username string, now time.Time) {
	if username == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.userFail == nil {
		l.userFail = map[string][]time.Time{}
	}
	cutoff := now.Add(-authTokenWindow)
	fails := pruneTimestamps(l.userFail[username], cutoff)
	l.userFail[username] = append(fails, now)
}

func (l *authTokenLimiter) clearFailure(username string) {
	if username == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.userFail, username)
}

func authClientIP(r *http.Request) string {
	if r == nil {
		return ""
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		return strings.TrimSpace(r.RemoteAddr)
	}
	return host
}

func (s *Server) exchangeAuthToken(rq *request) (body, error) {
	var input struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := rq.decode(&input); err != nil {
		return nil, err
	}
	username := strings.TrimSpace(input.Username)
	password := input.Password
	if username == "" {
		return nil, invalid("请输入换票账号 username", "/username")
	}
	if password == "" {
		return nil, invalid("请输入换票密码 password", "/password")
	}

	now := time.Now().UTC()
	if !s.tokenLimiter.allow(authClientIP(rq.r), username, now) {
		return nil, issue(http.StatusTooManyRequests, "RATE_LIMITED", "换票请求过于频繁，请稍后重试", "")
	}

	var keyID string
	var passwordHash sql.NullString
	var tokenVersion int
	var revokedAt *time.Time
	err := s.store.db.QueryRow(rq.r.Context(), `SELECT key_id, password_hash, token_version, revoked_at
		FROM rulehub_api_keys WHERE username=$1`, username).Scan(&keyID, &passwordHash, &tokenVersion, &revokedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		_ = verifyPassword(dummyPasswordHash, password)
		s.tokenLimiter.recordFailure(username, now)
		return nil, invalidCredentials()
	}
	if err != nil {
		return nil, err
	}

	valid := passwordHash.Valid && verifyPassword(passwordHash.String, password)
	if !valid || revokedAt != nil {
		s.tokenLimiter.recordFailure(username, now)
		return nil, invalidCredentials()
	}
	s.tokenLimiter.clearFailure(username)

	accessToken, expiresAt, err := s.issueTicket(keyID, tokenVersion, now)
	if err != nil {
		return nil, err
	}
	return body{
		"accessToken": accessToken,
		"tokenType":   "Bearer",
		"expiresIn":   int(ticketLifetime / time.Second),
		"expiresAt":   expiresAt.Format(time.RFC3339),
	}, nil
}
