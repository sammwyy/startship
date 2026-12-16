package server

import (
	"bytes"
	"database/sql"
	"encoding/base64"
	"errors"
	"image/png"
	"net/http"
	"strconv"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
)

type totpState string

const (
	totpVerify       = totpState("verify")
	totpEnroll       = totpState("enroll")
	totpToken        = totpState("token")
	totpRequiredSQL  = `EXISTS (SELECT 1 FROM settings WHERE key='platform_policies' AND json_extract(value,'$.security.require_totp')='1')`
	totpSessionState = `CASE WHEN u.totp_secret_id IS NOT NULL THEN
		CASE WHEN s.totp_verified_secret_id=u.totp_secret_id THEN '' ELSE 'verify' END
		WHEN ` + totpRequiredSQL + ` THEN 'enroll' ELSE '' END`
	totpSecretPurpose = "account.totp"
)

func failTOTP(w http.ResponseWriter, state totpState) {
	message := "Complete two-factor authentication to continue."
	if state == totpToken {
		message = "Personal access tokens cannot be used with two-factor authentication. Sign in over HTTP instead."
	}
	reply(w, http.StatusForbidden, map[string]any{"error": message, "totp": state})
}

func (a *Server) totpIdentity(r *http.Request, s sessionIdentity) sessionIdentity {
	if s.userID != "" || localRequest(r) || bearerToken(r) != "" {
		return s
	}
	if c, err := r.Cookie(refreshCookie); err == nil && c.Value != "" {
		s.digest = digestToken(c.Value)
		a.store.DB.QueryRow(`SELECT s.user_id,s.id,s.expires,`+totpSessionState+`
			FROM sessions s JOIN users u ON u.id=s.user_id WHERE s.refresh_digest=? AND s.expires>?`,
			s.digest, time.Now().Unix()).Scan(&s.userID, &s.sessionID, &s.expires, &s.totp)
	}
	return s
}

func (a *Server) totpAPI(w http.ResponseWriter, r *http.Request, action string) {
	s := a.totpIdentity(r, a.authenticate(r))
	if s.sessionID == "" {
		fail(w, 401, "two-factor authentication requires an HTTP login session")
		return
	}
	if action == "" && r.Method == http.MethodGet {
		var enabled, required bool
		if err := a.store.DB.QueryRow(`SELECT totp_secret_id IS NOT NULL,`+totpRequiredSQL+` FROM users WHERE id=?`, s.userID).Scan(&enabled, &required); err != nil {
			fail(w, 500, "two-factor authentication unavailable")
			return
		}
		reply(w, 200, map[string]any{"totp": s.totp, "enabled": enabled, "required": required})
		return
	}
	if r.Method != http.MethodPost {
		fail(w, 405, "method not allowed")
		return
	}
	if action != "enroll" && action != "confirm" && action != "verify" && action != "disable" {
		fail(w, 404, "unknown two-factor operation")
		return
	}
	var input struct {
		Password string `json:"password"`
		Code     string `json:"code"`
	}
	if decode(w, r, &input) != nil {
		fail(w, 400, "invalid JSON")
		return
	}
	if wait := a.totpLimits.begin(s.userID, a.loginPeer(r)); wait > 0 {
		w.Header().Set("Retry-After", strconv.FormatInt(int64((wait+time.Second-1)/time.Second), 10))
		fail(w, 429, "too many two-factor attempts; try again later")
		return
	}
	defer a.totpLimits.done()
	if err := a.changeTOTP(w, r, s, action, input.Password, input.Code); err != nil {
		fail(w, 500, "two-factor authentication unavailable")
	}
}

func (a *Server) changeTOTP(w http.ResponseWriter, r *http.Request, s sessionIdentity, action, password, code string) error {
	tx, err := a.store.DB.BeginTx(r.Context(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var username, hash string
	var active, verified, enrollment sql.NullString
	var lastStep, expiry, enrollmentExpiry int64
	var required bool
	now := time.Now()
	if err := tx.QueryRow(`SELECT username,password,totp_secret_id,totp_last_step,`+totpRequiredSQL+`
		FROM users WHERE id=? FOR UPDATE`, s.userID).Scan(&username, &hash, &active, &lastStep, &required); err != nil {
		return err
	}
	if err := tx.QueryRow(`SELECT expires,totp_verified_secret_id,totp_enrollment_id,totp_enrollment_expires FROM sessions
		WHERE id=? AND user_id=? AND expires>? AND (refresh_digest=? OR EXISTS (
			SELECT 1 FROM session_access WHERE session_id=sessions.id AND digest=? AND expires>?)) FOR UPDATE`,
		s.sessionID, s.userID, now.Unix(), s.digest, s.digest, now.Unix()).Scan(&expiry, &verified, &enrollment, &enrollmentExpiry); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			fail(w, 401, "sign in again")
			return nil
		}
		return err
	}
	if (action == "enroll" || action == "confirm") && active.Valid ||
		(action == "verify" || action == "disable") && !active.Valid ||
		action == "verify" && verified.Valid && verified == active {
		fail(w, 409, "This two-factor step no longer applies.")
		return nil
	}
	if action == "disable" && (required || verified != active) {
		fail(w, 403, "Two-factor authentication is required or has not been verified.")
		return nil
	}
	if (action == "enroll" || action == "disable") && (len(password) > 72 || bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil) {
		fail(w, 400, "Current password is incorrect.")
		return nil
	}
	if action == "enroll" {
		return a.startTOTP(w, tx, s.sessionID, username, now, enrollment)
	}
	secretID := active.String
	if action == "confirm" {
		if !enrollment.Valid || enrollmentExpiry <= now.Unix() {
			fail(w, 409, "Enrollment expired. Start setup again.")
			return nil
		}
		secretID = enrollment.String
	}
	secret, err := a.readSecret(tx, secretID)
	if err != nil {
		return err
	}
	step := totpStep(secret, code, now, lastStep)
	if step < 0 {
		fail(w, 400, "Enter a valid, unused authenticator code.")
		return nil
	}
	if action == "disable" {
		if _, err = tx.Exec("UPDATE users SET totp_secret_id=NULL,totp_last_step=-1 WHERE id=?", s.userID); err != nil {
			return err
		}
		if _, err = tx.Exec("DELETE FROM secret_versions WHERE id=?", secretID); err != nil {
			return err
		}
		secretID = ""
	} else {
		if _, err = tx.Exec("UPDATE users SET totp_secret_id=?,totp_last_step=? WHERE id=?", secretID, step, s.userID); err != nil {
			return err
		}
	}
	if action != "verify" {
		if _, err = tx.Exec("DELETE FROM sessions WHERE user_id=? AND id<>?", s.userID, s.sessionID); err != nil {
			return err
		}
	}
	refresh := randomID()
	if _, err = tx.Exec(`UPDATE sessions SET totp_verified_secret_id=NULLIF(?,''),totp_enrollment_id=NULL,
		totp_enrollment_expires=0,refresh_digest=? WHERE id=?`, secretID, digestToken(refresh), s.sessionID); err != nil {
		return err
	}
	if _, err = tx.Exec("DELETE FROM session_access WHERE session_id=?", s.sessionID); err != nil {
		return err
	}
	token, tokenExpiry, err := issueAccess(tx, s.sessionID, now.Unix(), expiry)
	if err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	a.totpLimits.clearAccount(s.userID)
	a.audit(r.Context(), s.userID, "account.totp."+action, "Two-factor authentication", scopeAccount, s.userID, nil)
	a.publishAccount(s.userID)
	a.setAuthCookie(w, r, accessCookie, token, tokenExpiry)
	a.setAuthCookie(w, r, refreshCookie, refresh, expiry)
	reply(w, 200, map[string]bool{"enabled": secretID != ""})
	return nil
}

func (a *Server) startTOTP(w http.ResponseWriter, tx *sql.Tx, sid, username string, now time.Time, previous sql.NullString) error {
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "Startship", AccountName: username})
	if err != nil {
		return err
	}
	image, err := key.Image(224, 224)
	if err != nil {
		return err
	}
	var pngData bytes.Buffer
	if err := png.Encode(&pngData, image); err != nil {
		return err
	}
	secretID, err := a.sealSecret(tx, nil, totpSecretPurpose, key.Secret())
	if err != nil {
		return err
	}
	if _, err = tx.Exec("UPDATE sessions SET totp_enrollment_id=?,totp_enrollment_expires=? WHERE id=?", secretID, now.Add(10*time.Minute).Unix(), sid); err != nil {
		return err
	}
	if previous.Valid {
		if _, err = tx.Exec("DELETE FROM secret_versions WHERE id=?", previous.String); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	reply(w, 200, map[string]string{"secret": key.Secret(), "uri": key.URL(),
		"qr_png": base64.StdEncoding.EncodeToString(pngData.Bytes())})
	return nil
}

func totpStep(secret, code string, now time.Time, last int64) int64 {
	if len(code) != 6 {
		return -1
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return -1
		}
	}
	current := now.Unix() / 30
	for _, step := range []int64{current, current - 1, current + 1} {
		if step <= last {
			continue
		}
		match, err := totp.ValidateCustom(code, secret, time.Unix(step*30, 0),
			totp.ValidateOpts{Period: 30, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err == nil && match {
			return step
		}
	}
	return -1
}
