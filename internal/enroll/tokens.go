package enroll

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"time"
)

// DefaultTokenTTL is how long a minted token stays redeemable.
const DefaultTokenTTL = 10 * time.Minute

// DefaultTokenGrace is how long a terminal token's observation handle remains
// recoverable after redemption or expiry before being released.
const DefaultTokenGrace = 5 * time.Minute

// codeAlphabet has no look-alike characters (no 0/O, 1/I/L), so a code read
// aloud or typed from a screen survives. 8 characters of 31 symbols is about
// 40 bits; with the 10-minute lifetime and the failed-attempt limiter on the
// endpoint, guessing a live code is not practical.
const (
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen      = 8
)

// Token errors. The HTTP endpoint answers all of them with the same 401 so an
// unauthenticated caller learns nothing about which tokens exist.
var (
	ErrTokenInvalid = errors.New("enroll: unknown token")
	ErrTokenExpired = errors.New("enroll: token expired")
	ErrTokenUsed    = errors.New("enroll: token already used")
)

// Token is one enrollment token. It is a credential: it is never logged.
type Token struct {
	// Token is the long secret the script presents; Code is the short
	// human-typable form that identifies the same token (it fetches the
	// script, which carries the token). Handle is the opaque panel-only
	// observation capability returned to the issuing operator.
	Token  string
	Code   string
	Handle string
	// Role is what the machine enrolls as (worker|monitor).
	Role      string
	CreatedBy string
	CreatedAt time.Time
	ExpiresAt time.Time
	// RedeemedBy is the machine id the token bound to; empty until redeemed.
	RedeemedBy string
	RedeemedAt time.Time
	// Expired latches scheduled or observed expiration so terminal state never regresses.
	Expired bool
}

type tokenStore struct {
	mu      sync.Mutex
	now     func() time.Time
	ttl     time.Duration
	grace   time.Duration
	onEvent func(handle string, released bool)
	tokens  map[string]*Token      // by Token
	codes   map[string]*Token      // by Code
	handles map[string]*Token      // by Handle (bounded by grace)
	timers  map[string]*time.Timer // by Handle
	closed  bool
}

func newTokenStore(now func() time.Time, ttl, grace time.Duration, onEvent func(handle string, released bool)) *tokenStore {
	if now == nil {
		now = time.Now
	}
	if ttl <= 0 {
		ttl = DefaultTokenTTL
	}
	if grace <= 0 {
		grace = DefaultTokenGrace
	}
	return &tokenStore{
		now:     now,
		ttl:     ttl,
		grace:   grace,
		onEvent: onEvent,
		tokens:  map[string]*Token{},
		codes:   map[string]*Token{},
		handles: map[string]*Token{},
		timers:  map[string]*time.Timer{},
	}
}

func (s *tokenStore) mint(role, by string) (Token, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return Token{}, err
	}
	var handleRaw [32]byte
	if _, err := rand.Read(handleRaw[:]); err != nil {
		return Token{}, err
	}
	code, err := randomCode()
	if err != nil {
		return Token{}, err
	}
	handle := base64.RawURLEncoding.EncodeToString(handleRaw[:])
	s.mu.Lock()
	defer s.mu.Unlock()
	s.purgeLocked()
	for s.codes[code] != nil { // vanishingly rare; codes only need to be unique among live tokens
		if code, err = randomCode(); err != nil {
			return Token{}, err
		}
	}
	for s.handles[handle] != nil {
		if _, err := rand.Read(handleRaw[:]); err != nil {
			return Token{}, err
		}
		handle = base64.RawURLEncoding.EncodeToString(handleRaw[:])
	}
	now := s.now()
	t := &Token{
		Token: base64.RawURLEncoding.EncodeToString(raw[:]), Code: code, Handle: handle, Role: role, CreatedBy: by,
		CreatedAt: now, ExpiresAt: now.Add(s.ttl),
	}
	s.tokens[t.Token] = t
	s.codes[t.Code] = t
	s.handles[t.Handle] = t
	s.scheduleTimerLocked(t.Handle, t.ExpiresAt.Sub(now), func() { s.onExpiryTimer(t.Handle) })
	return *t, nil
}

func randomCode() (string, error) {
	var raw [codeLen]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	var b strings.Builder
	for _, x := range raw {
		b.WriteByte(codeAlphabet[int(x)%len(codeAlphabet)])
	}
	return b.String(), nil
}

// purgeLocked forgets tokens that expired a while ago (kept briefly so a late
// redemption reports "expired" rather than "unknown").
func (s *tokenStore) purgeLocked() {
	cut := s.now().Add(-time.Hour)
	for k, t := range s.tokens {
		if t.ExpiresAt.Before(cut) {
			delete(s.tokens, k)
			delete(s.codes, t.Code)
			if t.Handle != "" {
				s.stopTimerLocked(t.Handle)
				delete(s.handles, t.Handle)
			}
		}
	}
}

func (s *tokenStore) scheduleTimerLocked(handle string, d time.Duration, fn func()) {
	if s.closed || handle == "" {
		return
	}
	if old := s.timers[handle]; old != nil {
		old.Stop()
	}
	if d < 0 {
		d = 0
	}
	s.timers[handle] = time.AfterFunc(d, fn)
}

func (s *tokenStore) stopTimerLocked(handle string) {
	if tm := s.timers[handle]; tm != nil {
		tm.Stop()
		delete(s.timers, handle)
	}
}

func (s *tokenStore) onExpiryTimer(handle string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	t := s.handles[handle]
	if t == nil || t.RedeemedBy != "" || t.Expired {
		s.mu.Unlock()
		return
	}
	if s.now().Before(t.ExpiresAt) {
		s.mu.Unlock()
		return
	}
	t.Expired = true
	s.scheduleTimerLocked(handle, s.grace, func() { s.onGraceTimer(handle) })
	cb := s.onEvent
	s.mu.Unlock()
	if cb != nil {
		cb(handle, false)
	}
}

func (s *tokenStore) onGraceTimer(handle string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	t := s.handles[handle]
	if t == nil {
		delete(s.timers, handle)
		s.mu.Unlock()
		return
	}
	if t.RedeemedBy == "" && !t.Expired && s.now().Before(t.ExpiresAt) {
		s.mu.Unlock()
		return
	}
	delete(s.handles, handle)
	delete(s.timers, handle)
	cb := s.onEvent
	s.mu.Unlock()
	if cb != nil {
		cb(handle, true)
	}
}

func (s *tokenStore) expireDue() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	now := s.now()
	var expiredHandles []string
	for handle, t := range s.handles {
		if t.RedeemedBy == "" && !t.Expired && !now.Before(t.ExpiresAt) {
			t.Expired = true
			s.scheduleTimerLocked(handle, s.grace, func() { s.onGraceTimer(handle) })
			expiredHandles = append(expiredHandles, handle)
		}
	}
	cb := s.onEvent
	s.mu.Unlock()
	if cb != nil {
		for _, h := range expiredHandles {
			cb(h, false)
		}
	}
}

func (s *tokenStore) close() {
	s.mu.Lock()
	s.closed = true
	for handle, tm := range s.timers {
		tm.Stop()
		delete(s.timers, handle)
	}
	s.mu.Unlock()
}

// check validates a token without consuming it (downloads before the
// redemption). viaCode lets the short code stand for the token (the script
// fetch only).
func (s *tokenStore) check(cred string, viaCode bool) (Token, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.tokens[cred]
	if t == nil && viaCode {
		t = s.codes[strings.ToUpper(strings.TrimSpace(cred))]
	}
	return s.liveLocked(t)
}

func (s *tokenStore) liveLocked(t *Token) (Token, error) {
	switch {
	case t == nil:
		return Token{}, ErrTokenInvalid
	case t.RedeemedBy != "":
		return Token{}, ErrTokenUsed
	case t.Expired || !s.now().Before(t.ExpiresAt):
		return Token{}, ErrTokenExpired
	}
	return *t, nil
}

// redeem runs fn for a live token and, only if fn succeeds, binds the token to
// the machine id fn returns. The store is locked throughout, so two machines
// racing for one token cannot both win; a failure in fn (bad request, refused
// role) leaves the token usable until it expires.
func (s *tokenStore) redeem(secret string, fn func(Token) (string, error)) (string, error) {
	s.mu.Lock()
	t, err := s.liveLocked(s.tokens[secret]) // the secret only: the short code cannot redeem
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	id, err := fn(t)
	if err != nil {
		s.mu.Unlock()
		return "", err
	}
	live := s.tokens[secret]
	live.RedeemedBy = id
	live.RedeemedAt = s.now()
	handle := live.Handle
	s.stopTimerLocked(handle)
	s.scheduleTimerLocked(handle, s.grace, func() { s.onGraceTimer(handle) })
	s.mu.Unlock()
	return handle, nil
}

// Token states reported to the operator panel.
const (
	TokenPending = "pending"
	TokenUsed    = "used"
	TokenExpired = "expired"
)

// status reports where a token stands, found by its short code (the handle the
// operator already holds). Read-only: it never consumes or extends a token.
func (s *tokenStore) status(code string) (state, machineID string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.codes[strings.ToUpper(strings.TrimSpace(code))]
	return s.tokenStateLocked(t)
}

func (s *tokenStore) tokenStateLocked(t *Token) (state, machineID string, ok bool) {
	switch {
	case t == nil:
		return "", "", false
	case t.RedeemedBy != "":
		return TokenUsed, t.RedeemedBy, true
	case t.Expired || !s.now().Before(t.ExpiresAt):
		return TokenExpired, "", true
	}
	return TokenPending, "", true
}

func (s *tokenStore) authorizeHandle(handle, operator string) bool {
	if handle == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.handles[handle]
	if t == nil {
		return false
	}
	return t.CreatedBy == operator
}

func (s *tokenStore) statusByHandle(handle string) (state, machineID string, ok bool) {
	if handle == "" {
		return "", "", false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	t := s.handles[handle]
	return s.tokenStateLocked(t)
}

// TokenStatus is the operator-panel view of a minted token (by its short code):
// pending, used (with the machine it enrolled) or expired.
func (s *Service) TokenStatus(code string) (state, machineID string, ok bool) {
	return s.tokens.status(code)
}

// AuthorizeToken reports whether operator is authorized to observe handle.
func (s *Service) AuthorizeToken(handle, operator string) bool {
	return s.tokens.authorizeHandle(handle, operator)
}

// TokenStatusByHandle returns the token state for an active observation handle.
func (s *Service) TokenStatusByHandle(handle string) (state, machineID string, ok bool) {
	return s.tokens.statusByHandle(handle)
}

// ExpireDue transitions any pending tokens past their deadline and notifies observers.
func (s *Service) ExpireDue() {
	s.tokens.expireDue()
}

// Close stops background token timers.
func (s *Service) Close() {
	s.tokens.close()
}
