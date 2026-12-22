package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// SessionCookie is the admin session cookie name.
	SessionCookie = "session"
	sessionTTL    = 7 * 24 * time.Hour
	maxFailures   = 5
	failWindow    = 15 * time.Minute
	maxTracked    = 10000
)

type failEntry struct {
	count int
	first time.Time
}

// Admin authenticates the single admin user with a signed session cookie and
// rate-limits failed logins per client IP.
type Admin struct {
	user, pass []byte
	secret     []byte
	now        func() time.Time
	// trustProxy makes ClientIP use the last X-Forwarded-For entry.
	trustProxy bool

	mu    sync.Mutex
	fails map[string]*failEntry
}

// NewAdmin validates the credentials and secret strength. Sessions are signed
// with a key derived from both secret and password, so changing the password
// invalidates existing sessions.
func NewAdmin(user, password, secret string, trustProxy bool, now func() time.Time) (*Admin, error) {
	if user == "" {
		return nil, errors.New("ADMIN_USER must not be empty")
	}
	if len(password) < 12 {
		return nil, errors.New("ADMIN_PASSWORD must have at least 12 characters")
	}
	if len(secret) < 32 {
		return nil, errors.New("SESSION_SECRET must have at least 32 bytes")
	}
	if now == nil {
		now = time.Now
	}
	km := hmac.New(sha256.New, []byte(secret))
	km.Write([]byte("session:" + password))
	return &Admin{user: []byte(user), pass: []byte(password), secret: km.Sum(nil), now: now,
		trustProxy: trustProxy, fails: map[string]*failEntry{}}, nil
}

// ClientIP returns the client address used for rate limiting.
func (a *Admin) ClientIP(r *http.Request) string {
	if a.trustProxy {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			parts := strings.Split(xff, ",")
			if ip := strings.TrimSpace(parts[len(parts)-1]); ip != "" {
				return ip
			}
		}
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func ctEq(a, b []byte) int {
	// compare lengths and contents both in constant time
	l := subtle.ConstantTimeEq(int32(len(a)), int32(len(b)))
	return l & subtle.ConstantTimeCompare(a, b)
}

// CheckCredentials compares user and password in constant time.
func (a *Admin) CheckCredentials(user, password string) bool {
	u := ctEq([]byte(user), a.user)
	p := ctEq([]byte(password), a.pass)
	return u&p == 1
}

// Attempt atomically counts a login attempt for ip and reports whether it may
// proceed. At most maxFailures attempts are allowed per window unless
// ResetFailures is called after a successful login; further attempts (even
// with the right password) are refused until the window expires.
func (a *Admin) Attempt(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	if e := a.fails[ip]; e != nil {
		if now.Sub(e.first) < failWindow {
			if e.count >= maxFailures {
				return false
			}
			e.count++
			return true
		}
		delete(a.fails, ip)
	}
	if len(a.fails) >= maxTracked {
		for k, e := range a.fails {
			if now.Sub(e.first) >= failWindow {
				delete(a.fails, k)
			}
		}
		for k := range a.fails { // still full: drop arbitrary entries
			if len(a.fails) < maxTracked {
				break
			}
			delete(a.fails, k)
		}
	}
	a.fails[ip] = &failEntry{count: 1, first: now}
	return true
}

// ResetFailures clears the attempt counter for ip after a successful login.
func (a *Admin) ResetFailures(ip string) {
	a.mu.Lock()
	delete(a.fails, ip)
	a.mu.Unlock()
}

func (a *Admin) sign(payload string) string {
	m := hmac.New(sha256.New, a.secret)
	m.Write([]byte(payload))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}

func secureRequest(r *http.Request) bool {
	return r.TLS != nil || strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")
}

// SetSession issues the session cookie.
func (a *Admin) SetSession(w http.ResponseWriter, r *http.Request) {
	exp := a.now().Add(sessionTTL)
	payload := base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(exp.Unix(), 10)))
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: payload + "." + a.sign(payload), Path: "/",
		Expires: exp, MaxAge: int(sessionTTL.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secureRequest(r),
	})
}

// ClearSession expires the session cookie.
func (a *Admin) ClearSession(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name: SessionCookie, Value: "", Path: "/", MaxAge: -1, Expires: time.Unix(0, 0),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: secureRequest(r),
	})
}

// Valid reports whether the request carries a valid, unexpired session.
func (a *Admin) Valid(r *http.Request) bool {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return false
	}
	payload, sig, ok := strings.Cut(c.Value, ".")
	if !ok || !hmac.Equal([]byte(sig), []byte(a.sign(payload))) {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(payload)
	if err != nil {
		return false
	}
	exp, err := strconv.ParseInt(string(raw), 10, 64)
	if err != nil {
		return false
	}
	return a.now().Unix() < exp
}

// User returns the configured admin user name.
func (a *Admin) User() string { return string(a.user) }
