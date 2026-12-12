package channels

import "time"

type otpPending struct {
	email   string
	expires time.Time
}

// Each polling worker owns its own state: chats from different bots never share
// a draft. Restart/expiry closes the draft instead of ingesting unexpected text.
type telegramDrafts struct {
	chats   map[int64]time.Time
	lookups map[int64]time.Time
	assets  map[int64]string
	otp     map[int64]otpPending
	intake  *intakeDrafts
}

func newTelegramDrafts() *telegramDrafts {
	return &telegramDrafts{
		chats:   make(map[int64]time.Time),
		lookups: make(map[int64]time.Time),
		assets:  make(map[int64]string),
		otp:     make(map[int64]otpPending),
		intake:  newIntakeDrafts(),
	}
}
func (d *telegramDrafts) close(chat int64) {
	delete(d.chats, chat)
	delete(d.lookups, chat)
	delete(d.assets, chat)
	d.intake.close(chat)
}
func (d *telegramDrafts) setAsset(chat int64, assetID string) {
	if assetID == "" {
		delete(d.assets, chat)
		return
	}
	if d.assets == nil {
		d.assets = make(map[int64]string)
	}
	d.assets[chat] = assetID
}
func (d *telegramDrafts) asset(chat int64) string {
	if d.assets == nil {
		return ""
	}
	return d.assets[chat]
}
func (d *telegramDrafts) openOTP(chat int64, email string) {
	if d.otp == nil {
		d.otp = make(map[int64]otpPending)
	}
	d.otp[chat] = otpPending{email: email, expires: time.Now().Add(15 * time.Minute)}
}
func (d *telegramDrafts) pendingOTP(chat int64) (string, bool) {
	if d.otp == nil {
		return "", false
	}
	entry, ok := d.otp[chat]
	if !ok || !time.Now().Before(entry.expires) {
		delete(d.otp, chat)
		return "", false
	}
	return entry.email, true
}
func (d *telegramDrafts) clearOTP(chat int64) {
	delete(d.otp, chat)
}
func (d *telegramDrafts) openLookup(chat int64) {
	d.lookups[chat] = time.Now().Add(10 * time.Minute)
}
func (d *telegramDrafts) waitingLookup(chat int64) bool {
	expires, ok := d.lookups[chat]
	if !ok || !time.Now().Before(expires) {
		delete(d.lookups, chat)
		return false
	}
	return true
}
func (d *telegramDrafts) waiting(chat int64) bool {
	expires, ok := d.chats[chat]
	if !ok || !time.Now().Before(expires) || d.intake.expired(chat) {
		d.close(chat)
		return false
	}
	return true
}
func (d *telegramDrafts) open(chat int64) {
	if len(d.chats) >= 4096 {
		var oldest int64
		var expiry time.Time
		for id, until := range d.chats {
			if expiry.IsZero() || until.Before(expiry) {
				oldest, expiry = id, until
			}
		}
		d.close(oldest)
	}
	d.chats[chat] = time.Now().Add(30 * time.Minute)
}
