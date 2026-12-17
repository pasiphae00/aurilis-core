package web

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/pasiphae00/aurilis-core/internal/store"
)

// Signing in (RFC 0009). The daemon keeps a list of devices: browsers the owner has signed
// in. A device is added by opening a one-time link that only someone with a shell on the
// server, or an already signed-in device, can make. There are no passwords to guess or
// reuse, and nothing depends on what network the server is on.

var deviceMigrations = []string{
	`CREATE TABLE web_links (
  hash TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  expires_at INTEGER NOT NULL
);
CREATE TABLE web_devices (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  hash TEXT NOT NULL UNIQUE,
  created_at INTEGER NOT NULL,
  last_seen INTEGER NOT NULL,
  revoked_at INTEGER
)`,
}

const (
	// LinkTTL is how long a sign-in link works.
	LinkTTL = 10 * time.Minute
	// deviceTTL signs out a device that hasn't been used for this long.
	deviceTTL = 90 * 24 * time.Hour
	maxName   = 60
)

// Device is one signed-in browser.
type Device struct {
	ID       int64     `json:"id"`
	Name     string    `json:"name"`
	Created  time.Time `json:"created"`
	LastSeen time.Time `json:"last_seen"`
}

// Devices is the list of signed-in devices and the links that add to it.
type Devices struct {
	db  *store.DB
	now func() time.Time
}

// NewDevices returns the device list over db, creating its tables if needed.
func NewDevices(ctx context.Context, db *store.DB, now func() time.Time) (*Devices, error) {
	if err := db.Migrate(ctx, "web", deviceMigrations); err != nil {
		return nil, err
	}
	return &Devices{db: db, now: now}, nil
}

// secret returns a new 256-bit token and the hash it is stored under. Only the hash is
// kept, so reading the database doesn't let anyone sign in.
func secret() (token, hash string) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err) // the system has no randomness: nothing safe can be done
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	return token, digest(token)
}

func digest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func cleanName(name string) string {
	name = strings.Join(strings.Fields(name), " ")
	if name == "" {
		name = "device"
	}
	if len(name) > maxName {
		name = name[:maxName]
	}
	return name
}

// NewLink makes a one-time sign-in token for a device to be called name.
func (d *Devices) NewLink(ctx context.Context, name string) (string, error) {
	token, hash := secret()
	now := d.now()
	// Old links are cleared as new ones are made; nothing else needs to.
	if _, err := d.db.ExecContext(ctx, `DELETE FROM web_links WHERE expires_at <= ?`, store.Millis(now)); err != nil {
		return "", err
	}
	_, err := d.db.ExecContext(ctx, `INSERT INTO web_links(hash, name, expires_at) VALUES(?, ?, ?)`, hash, cleanName(name), store.Millis(now.Add(LinkTTL)))
	return token, err
}

// LinkName reports what device a link would sign in, without using it up.
func (d *Devices) LinkName(ctx context.Context, token string) (string, bool) {
	var name string
	err := d.db.QueryRowContext(ctx, `SELECT name FROM web_links WHERE hash = ? AND expires_at > ?`, digest(token), store.Millis(d.now())).Scan(&name)
	return name, err == nil
}

// errBadLink is deliberately one error for every reason a link fails.
var errBadLink = errors.New("that sign-in link has been used or has expired; make a new one")

// Redeem uses up a link and signs the device in, returning the token its cookie holds.
func (d *Devices) Redeem(ctx context.Context, link string) (string, error) {
	now := d.now()
	var token string
	err := d.db.Tx(ctx, func(tx *sql.Tx) error {
		var name string
		// Deleting is the claim: of two requests with the same link, one finds no row.
		err := tx.QueryRowContext(ctx, `DELETE FROM web_links WHERE hash = ? AND expires_at > ? RETURNING name`, digest(link), store.Millis(now)).Scan(&name)
		if err != nil {
			return errBadLink
		}
		var hash string
		token, hash = secret()
		_, err = tx.ExecContext(ctx, `INSERT INTO web_devices(name, hash, created_at, last_seen) VALUES(?, ?, ?, ?)`, name, hash, store.Millis(now), store.Millis(now))
		return err
	})
	return token, err
}

// Check says which device a cookie's token belongs to, if it is still signed in.
func (d *Devices) Check(ctx context.Context, token string) (Device, bool) {
	if token == "" {
		return Device{}, false
	}
	now := d.now()
	var dev Device
	var created, seen int64
	err := d.db.QueryRowContext(ctx, `SELECT id, name, created_at, last_seen FROM web_devices WHERE hash = ? AND revoked_at IS NULL AND last_seen > ?`,
		digest(token), store.Millis(now.Add(-deviceTTL))).Scan(&dev.ID, &dev.Name, &created, &seen)
	if err != nil {
		return Device{}, false
	}
	dev.Created, dev.LastSeen = store.Time(created), store.Time(seen)
	// Not on every request: once an hour is enough to know a device is in use.
	if now.Sub(dev.LastSeen) > time.Hour {
		d.db.ExecContext(ctx, `UPDATE web_devices SET last_seen = ? WHERE id = ?`, store.Millis(now), dev.ID)
	}
	return dev, true
}

// List returns the devices that are signed in.
func (d *Devices) List(ctx context.Context) ([]Device, error) {
	rows, err := d.db.QueryContext(ctx, `SELECT id, name, created_at, last_seen FROM web_devices WHERE revoked_at IS NULL AND last_seen > ? ORDER BY id`, store.Millis(d.now().Add(-deviceTTL)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		var dev Device
		var created, seen int64
		if err := rows.Scan(&dev.ID, &dev.Name, &created, &seen); err != nil {
			return nil, err
		}
		dev.Created, dev.LastSeen = store.Time(created), store.Time(seen)
		out = append(out, dev)
	}
	return out, rows.Err()
}

// Revoke signs a device out.
func (d *Devices) Revoke(ctx context.Context, id int64) error {
	res, err := d.db.ExecContext(ctx, `UPDATE web_devices SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, store.Millis(d.now()), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("no such device")
	}
	return nil
}

// Still reports whether a device is signed in now. A connection that stays open asks this
// as it goes, since it was only checked when it began.
func (d *Devices) Still(ctx context.Context, id int64) bool {
	var one int
	err := d.db.QueryRowContext(ctx, `SELECT 1 FROM web_devices WHERE id = ? AND revoked_at IS NULL AND last_seen > ?`, id, store.Millis(d.now().Add(-deviceTTL))).Scan(&one)
	return err == nil
}
