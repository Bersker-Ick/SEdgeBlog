package installation

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type tokenFile struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type consoleSession struct {
	CSRF       string
	Purpose    string
	ExpiresAt  time.Time
	Credential string
	Origin     string
}

func tokenHash(value string) string {
	h := sha256.Sum256([]byte(value))
	return hex.EncodeToString(h[:])
}

func atomicConsoleJSON(root, name string, value any) error {
	if err := privateDirectory(root); err != nil {
		return err
	}
	path := filepath.Join(root, name)
	if st, err := os.Lstat(path); err == nil {
		if !st.Mode().IsRegular() || st.Mode().Perm() != 0600 {
			return errors.New("invalid private console file")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(root, ".console-write-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(raw); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	return syncDirectory(root)
}

// IssueToken is an explicitly local recovery action. It never prints the token
// and cannot reset the owner or enable the first-install path on an existing DB.
func IssueToken(root, purpose string, ttl time.Duration) (string, error) {
	store, err := OpenStore(root)
	if err != nil {
		return "", err
	}
	if purpose != "setup" && purpose != "recovery" {
		return "", errors.New("purpose must be setup or recovery")
	}
	if ttl < time.Minute || (purpose == "recovery" && ttl > 30*time.Minute) || ttl > 24*time.Hour {
		return "", errors.New("token lifetime is outside the allowed range")
	}
	if purpose == "setup" {
		st, err := store.Load()
		if (err == nil && st.Initialized) || (err != nil && !errors.Is(err, os.ErrNotExist)) {
			return "", errors.New("initialization is already closed or needs recovery")
		}
	}
	name := purpose + "-token.json"
	if err = atomicConsoleJSON(store.Root, name, tokenFile{Token: randomSecret(), ExpiresAt: time.Now().UTC().Add(ttl)}); err != nil {
		return "", err
	}
	return filepath.Join(store.Root, name), nil
}

func (c *Console) readToken(purpose string) (tokenFile, error) {
	var token tokenFile
	raw, err := c.store.read(purpose + "-token.json")
	if err != nil {
		return token, err
	}
	if err = decode(raw, &token); err != nil || len(token.Token) != 64 || !token.ExpiresAt.After(time.Now()) {
		return tokenFile{}, errors.New("console credential has expired or is invalid")
	}
	return token, nil
}

func (c *Console) session(r *http.Request) (consoleSession, bool) {
	cookie, err := r.Cookie("sedge_console")
	if err != nil {
		return consoleSession{}, false
	}
	c.sessionsMu.Lock()
	defer c.sessionsMu.Unlock()
	key := tokenHash(cookie.Value)
	s, ok := c.sessions[key]
	if !ok || !s.ExpiresAt.After(time.Now()) || !strings.EqualFold(r.Host, hostForOrigin(s.Origin)) {
		delete(c.sessions, key)
		return consoleSession{}, false
	}
	if s.Purpose == "setup" || s.Purpose == "recovery" {
		token, err := c.readToken(s.Purpose)
		if err != nil || !constantEqual(s.Credential, tokenHash(token.Token)) {
			delete(c.sessions, key)
			return consoleSession{}, false
		}
		if s.Purpose == "setup" {
			state, err := c.store.Load()
			if (err == nil && state.Initialized) || (err != nil && !errors.Is(err, os.ErrNotExist)) {
				delete(c.sessions, key)
				return consoleSession{}, false
			}
		}
	}
	return s, true
}

func (c *Console) newSession(w http.ResponseWriter, r *http.Request, purpose, credential, csrf string, ttl time.Duration) consoleSession {
	if csrf == "" {
		csrf = randomSecret()
	}
	origin := c.requestOrigin(r)
	s := consoleSession{CSRF: csrf, Purpose: purpose, Credential: credential, Origin: origin, ExpiresAt: time.Now().Add(ttl)}
	value := randomSecret()
	c.sessionsMu.Lock()
	for key, session := range c.sessions {
		if !session.ExpiresAt.After(time.Now()) {
			delete(c.sessions, key)
		}
	}
	// Bound even authorized repeated unlock requests; evicting an old console
	// session never affects an account or a business session.
	if len(c.sessions) >= 32 {
		for key := range c.sessions {
			delete(c.sessions, key)
			break
		}
	}
	c.sessions[tokenHash(value)] = s
	c.sessionsMu.Unlock()
	http.SetCookie(w, &http.Cookie{Name: "sedge_console", Value: value, Path: "/", HttpOnly: true, Secure: strings.HasPrefix(origin, "https://"), SameSite: http.SameSiteStrictMode, MaxAge: int(ttl.Seconds())})
	return s
}

func (c *Console) clearSession(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie("sedge_console"); err == nil {
		c.sessionsMu.Lock()
		delete(c.sessions, tokenHash(cookie.Value))
		c.sessionsMu.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "sedge_console", Value: "", Path: "/", HttpOnly: true, Secure: strings.HasPrefix(c.requestOrigin(r), "https://"), SameSite: http.SameSiteStrictMode, MaxAge: -1})
}
