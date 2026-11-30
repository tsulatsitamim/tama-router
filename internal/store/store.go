package store

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

type Provider string

const (
	ProviderClaude Provider = "claude"
	ProviderCodex  Provider = "codex"
)

type Account struct {
	ID           string    `json:"id"`
	Provider     Provider  `json:"provider"`
	Label        string    `json:"label"`
	Email        string    `json:"email,omitempty"`
	AccountID    string    `json:"account_id,omitempty"`
	AccessToken  string    `json:"-"`
	RefreshToken string    `json:"-"`
	IDToken      string    `json:"-"`
	ExpiresAt    time.Time `json:"expires_at"`
	FiveHourUsed *float64  `json:"five_hour_used,omitempty"`
	SevenDayUsed *float64  `json:"seven_day_used,omitempty"`
	QuotaFetched *time.Time `json:"quota_fetched_at,omitempty"`
	CooldownUntil *time.Time `json:"cooldown_until,omitempty"`
	AuthError    string    `json:"auth_error,omitempty"`
	Enabled      bool      `json:"enabled"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// ErrAuthRejected wraps provider responses saying an account's OAuth credentials are no longer valid.
var ErrAuthRejected = errors.New("credentials rejected")

// AuthRejectedStatus reports whether an OAuth/usage HTTP status means the credentials are dead.
func AuthRejectedStatus(code int) bool { return code == 400 || code == 401 || code == 403 }

type ClientKey struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Key       string    `json:"key"`
	CreatedAt time.Time `json:"created_at"`
}

type OAuthPending struct {
	ID           string
	Provider     Provider
	Label        string
	State        string
	Verifier     string
	RedirectURI  string
	CreatedAt    time.Time
	ExpiresAt    time.Time
}

type Store struct {
	db *sql.DB
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "tama-router.db")
	db, err := sql.Open("sqlite", dbPath+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)")
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db}
	if err := s.migrate(); err != nil {
		_ = db.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) Close() error {
	return s.db.Close()
}

func (s *Store) migrate() error {
	_, err := s.db.Exec(`
CREATE TABLE IF NOT EXISTS accounts (
  id TEXT PRIMARY KEY,
  provider TEXT NOT NULL,
  label TEXT NOT NULL,
  email TEXT NOT NULL DEFAULT '',
  account_id TEXT NOT NULL DEFAULT '',
  access_token TEXT NOT NULL,
  refresh_token TEXT NOT NULL,
  id_token TEXT NOT NULL DEFAULT '',
  expires_at TEXT NOT NULL,
  five_hour_used REAL,
  seven_day_used REAL,
  quota_fetched_at TEXT,
  cooldown_until TEXT,
  enabled INTEGER NOT NULL DEFAULT 1,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS client_keys (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  key TEXT NOT NULL UNIQUE,
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
  key TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS oauth_pending (
  id TEXT PRIMARY KEY,
  provider TEXT NOT NULL,
  label TEXT NOT NULL,
  state TEXT NOT NULL UNIQUE,
  verifier TEXT NOT NULL,
  redirect_uri TEXT NOT NULL,
  created_at TEXT NOT NULL,
  expires_at TEXT NOT NULL
);
`)
	if err != nil {
		return err
	}
	// added after v1; ALTER fails harmlessly once the column exists
	if _, err := s.db.Exec(`ALTER TABLE accounts ADD COLUMN auth_error TEXT NOT NULL DEFAULT ''`); err != nil && !strings.Contains(err.Error(), "duplicate column") {
		return err
	}
	return nil
}

func newID(prefix string) string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func newSecret(prefix string) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return prefix + hex.EncodeToString(b)
}

func formatTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseTime(v string) time.Time {
	if v == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		t, err = time.Parse(time.RFC3339, v)
		if err != nil {
			return time.Time{}
		}
	}
	return t
}

func nullFloat(p *float64) any {
	if p == nil {
		return nil
	}
	return *p
}

func scanFloat(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	v := n.Float64
	return &v
}

func nullTime(p *time.Time) any {
	if p == nil || p.IsZero() {
		return nil
	}
	return formatTime(*p)
}

func scanTimePtr(n sql.NullString) *time.Time {
	if !n.Valid || n.String == "" {
		return nil
	}
	t := parseTime(n.String)
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *Store) CreateOAuthPending(provider Provider, label, state, verifier, redirectURI string, ttl time.Duration) (*OAuthPending, error) {
	now := time.Now().UTC()
	p := &OAuthPending{
		ID:          newID("oauth_"),
		Provider:    provider,
		Label:       label,
		State:       state,
		Verifier:    verifier,
		RedirectURI: redirectURI,
		CreatedAt:   now,
		ExpiresAt:   now.Add(ttl),
	}
	_, err := s.db.Exec(`INSERT INTO oauth_pending (id, provider, label, state, verifier, redirect_uri, created_at, expires_at)
VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		p.ID, p.Provider, p.Label, p.State, p.Verifier, p.RedirectURI, formatTime(p.CreatedAt), formatTime(p.ExpiresAt))
	if err != nil {
		return nil, err
	}
	return p, nil
}

func (s *Store) TakeOAuthPending(state string) (*OAuthPending, error) {
	row := s.db.QueryRow(`SELECT id, provider, label, state, verifier, redirect_uri, created_at, expires_at FROM oauth_pending WHERE state = ?`, state)
	var p OAuthPending
	var created, expires string
	if err := row.Scan(&p.ID, &p.Provider, &p.Label, &p.State, &p.Verifier, &p.RedirectURI, &created, &expires); err != nil {
		return nil, err
	}
	p.CreatedAt = parseTime(created)
	p.ExpiresAt = parseTime(expires)
	if time.Now().UTC().After(p.ExpiresAt) {
		_, _ = s.db.Exec(`DELETE FROM oauth_pending WHERE id = ?`, p.ID)
		return nil, fmt.Errorf("oauth session expired")
	}
	_, _ = s.db.Exec(`DELETE FROM oauth_pending WHERE id = ?`, p.ID)
	return &p, nil
}

func (s *Store) UpsertAccount(a *Account) error {
	now := time.Now().UTC()
	if a.ID == "" {
		a.ID = newID("acct_")
		a.CreatedAt = now
	}
	a.UpdatedAt = now
	if a.Label == "" {
		a.Label = string(a.Provider)
	}
	enabled := 0
	if a.Enabled {
		enabled = 1
	}
	_, err := s.db.Exec(`
INSERT INTO accounts (
  id, provider, label, email, account_id, access_token, refresh_token, id_token, expires_at,
  five_hour_used, seven_day_used, quota_fetched_at, cooldown_until, enabled, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(id) DO UPDATE SET
  provider=excluded.provider,
  label=excluded.label,
  email=excluded.email,
  account_id=excluded.account_id,
  access_token=excluded.access_token,
  refresh_token=excluded.refresh_token,
  id_token=excluded.id_token,
  expires_at=excluded.expires_at,
  five_hour_used=excluded.five_hour_used,
  seven_day_used=excluded.seven_day_used,
  quota_fetched_at=excluded.quota_fetched_at,
  cooldown_until=excluded.cooldown_until,
  enabled=excluded.enabled,
  updated_at=excluded.updated_at,
  auth_error=''
`, a.ID, a.Provider, a.Label, a.Email, a.AccountID, a.AccessToken, a.RefreshToken, a.IDToken, formatTime(a.ExpiresAt),
		nullFloat(a.FiveHourUsed), nullFloat(a.SevenDayUsed), nullTime(a.QuotaFetched), nullTime(a.CooldownUntil), enabled,
		formatTime(a.CreatedAt), formatTime(a.UpdatedAt))
	return err
}

const accountCols = `id, provider, label, email, account_id, access_token, refresh_token, id_token, expires_at,
five_hour_used, seven_day_used, quota_fetched_at, cooldown_until, enabled, created_at, updated_at, auth_error`

func (s *Store) scanAccount(scanner interface {
	Scan(dest ...any) error
}) (*Account, error) {
	var a Account
	var expires, created, updated string
	var five, seven sql.NullFloat64
	var quotaFetched, cooldown sql.NullString
	var enabled int
	if err := scanner.Scan(
		&a.ID, &a.Provider, &a.Label, &a.Email, &a.AccountID, &a.AccessToken, &a.RefreshToken, &a.IDToken, &expires,
		&five, &seven, &quotaFetched, &cooldown, &enabled, &created, &updated, &a.AuthError,
	); err != nil {
		return nil, err
	}
	a.ExpiresAt = parseTime(expires)
	a.CreatedAt = parseTime(created)
	a.UpdatedAt = parseTime(updated)
	a.FiveHourUsed = scanFloat(five)
	a.SevenDayUsed = scanFloat(seven)
	a.QuotaFetched = scanTimePtr(quotaFetched)
	a.CooldownUntil = scanTimePtr(cooldown)
	a.Enabled = enabled == 1
	return &a, nil
}

func (s *Store) ListAccounts() ([]*Account, error) {
	rows, err := s.db.Query(`SELECT ` + accountCols + ` FROM accounts ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Account
	for rows.Next() {
		a, err := s.scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetAccount(id string) (*Account, error) {
	row := s.db.QueryRow(`SELECT ` + accountCols + ` FROM accounts WHERE id = ?`, id)
	return s.scanAccount(row)
}

func (s *Store) ListAccountsByProvider(provider Provider) ([]*Account, error) {
	rows, err := s.db.Query(`SELECT ` + accountCols + ` FROM accounts WHERE provider = ? ORDER BY created_at ASC`, provider)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*Account
	for rows.Next() {
		a, err := s.scanAccount(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) DeleteAccount(id string) error {
	_, err := s.db.Exec(`DELETE FROM accounts WHERE id = ?`, id)
	return err
}

func (s *Store) UpdateAccountTokens(id, access, refresh, idToken string, expiresAt time.Time, email, accountID string) error {
	_, err := s.db.Exec(`UPDATE accounts SET access_token=?, refresh_token=?, id_token=?, expires_at=?, auth_error='', email=CASE WHEN ?='' THEN email ELSE ? END,
account_id=CASE WHEN ?='' THEN account_id ELSE ? END, updated_at=? WHERE id=?`,
		access, refresh, idToken, formatTime(expiresAt), email, email, accountID, accountID, formatTime(time.Now().UTC()), id)
	return err
}

func (s *Store) UpdateAccountQuota(id string, five, seven *float64) error {
	now := time.Now().UTC()
	_, err := s.db.Exec(`UPDATE accounts SET five_hour_used=?, seven_day_used=?, quota_fetched_at=?, auth_error='', updated_at=? WHERE id=?`,
		nullFloat(five), nullFloat(seven), formatTime(now), formatTime(now), id)
	return err
}

func (s *Store) GetSetting(key string) (string, bool, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (s *Store) PutSetting(key, value string) error {
	_, err := s.db.Exec(`INSERT INTO settings (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

func (s *Store) SetAuthError(id, msg string) error {
	_, err := s.db.Exec(`UPDATE accounts SET auth_error=?, updated_at=? WHERE id=?`, msg, formatTime(time.Now().UTC()), id)
	return err
}

func (s *Store) SetCooldown(id string, until time.Time) error {
	_, err := s.db.Exec(`UPDATE accounts SET cooldown_until=?, updated_at=? WHERE id=?`,
		formatTime(until), formatTime(time.Now().UTC()), id)
	return err
}

func (s *Store) SetAccountEnabled(id string, enabled bool) error {
	v := 0
	if enabled {
		v = 1
	}
	_, err := s.db.Exec(`UPDATE accounts SET enabled=?, updated_at=? WHERE id=?`, v, formatTime(time.Now().UTC()), id)
	return err
}

func (s *Store) SetAccountLabel(id, label string) error {
	label = strings.TrimSpace(label)
	if label == "" {
		return fmt.Errorf("label is required")
	}
	res, err := s.db.Exec(`UPDATE accounts SET label=?, updated_at=? WHERE id=?`, label, formatTime(time.Now().UTC()), id)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		return fmt.Errorf("account not found")
	}
	return nil
}

func (s *Store) CreateClientKey(name string) (*ClientKey, error) {
	k := &ClientKey{
		ID:        newID("ck_"),
		Name:      strings.TrimSpace(name),
		Key:       newSecret("tr_"),
		CreatedAt: time.Now().UTC(),
	}
	if k.Name == "" {
		k.Name = "default"
	}
	_, err := s.db.Exec(`INSERT INTO client_keys (id, name, key, created_at) VALUES (?, ?, ?, ?)`,
		k.ID, k.Name, k.Key, formatTime(k.CreatedAt))
	if err != nil {
		return nil, err
	}
	return k, nil
}

func (s *Store) ListClientKeys() ([]*ClientKey, error) {
	rows, err := s.db.Query(`SELECT id, name, key, created_at FROM client_keys ORDER BY created_at ASC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []*ClientKey
	for rows.Next() {
		var k ClientKey
		var created string
		if err := rows.Scan(&k.ID, &k.Name, &k.Key, &created); err != nil {
			return nil, err
		}
		k.CreatedAt = parseTime(created)
		out = append(out, &k)
	}
	return out, rows.Err()
}

func (s *Store) DeleteClientKey(id string) error {
	_, err := s.db.Exec(`DELETE FROM client_keys WHERE id = ?`, id)
	return err
}

func (s *Store) ValidClientKey(key string) (bool, error) {
	key = strings.TrimSpace(key)
	if key == "" {
		return false, nil
	}
	var n int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM client_keys WHERE key = ?`, key).Scan(&n)
	return n > 0, err
}

func RemainingPct(used *float64) float64 {
	if used == nil {
		return 100
	}
	r := 100 - *used
	if r < 0 {
		return 0
	}
	if r > 100 {
		return 100
	}
	return r
}

func (a *Account) Score() float64 {
	five := RemainingPct(a.FiveHourUsed)
	seven := RemainingPct(a.SevenDayUsed)
	if five < seven {
		return five
	}
	return seven
}

func (a *Account) Available(now time.Time) bool {
	if !a.Enabled || a.AuthError != "" {
		return false
	}
	if a.CooldownUntil != nil && now.Before(*a.CooldownUntil) {
		return false
	}
	if a.FiveHourUsed != nil && *a.FiveHourUsed >= 99.5 {
		return false
	}
	if a.SevenDayUsed != nil && *a.SevenDayUsed >= 99.5 {
		return false
	}
	return true
}
