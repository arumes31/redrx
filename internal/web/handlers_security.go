package web

import (
	"crypto/subtle"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/arumes31/redrx/internal/qr"
	"github.com/arumes31/redrx/internal/security"
	"github.com/arumes31/redrx/internal/store"
)

func (s *Server) handleTOTPLoginForm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if userFrom(r) != nil {
		http.Redirect(w, r, "/", http.StatusSeeOther)
		return
	}
	if _, ok := sessionFrom(r).PendingTwoFactor(); !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	data := s.newPageData(r)
	data.Data["errors"] = errorMap{}
	s.render(w, r, http.StatusOK, "login_totp.html", data)
}

func (s *Server) handleTOTPLogin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	sess := sessionFrom(r)
	pending, ok := sess.PendingTwoFactor()
	if !ok {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	user, err := s.db.UserByID(r.Context(), pending.UserID)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			s.log.Error("load pending 2FA user", "error", err)
		}
		sess.Logout()
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Sessions were revoked after the password was checked: the password proof
	// belongs to the revoked generation, so start over.
	if user.SessionEpoch != pending.Epoch {
		sess.Logout()
		sess.AddFlash("info", "Your login expired. Please log in again.")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	// Per account as well as per IP, so guessing codes from many addresses
	// still runs into a ceiling.
	if !s.allowAccount(w, r, "totp_account", strconv.FormatInt(user.ID, 10)) {
		return
	}
	valid, err := s.validateSecondFactor(r, user, r.PostFormValue("code"))
	if err != nil {
		s.log.Error("validate second factor", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if !valid {
		s.audit(r, "login_totp_failed", user.ID)
		data := s.newPageData(r)
		errs := errorMap{}
		errs.add("code", "Enter a valid authenticator or unused recovery code.")
		data.Data["errors"] = errs
		s.render(w, r, http.StatusOK, "login_totp.html", data)
		return
	}

	if err := sess.Login(user.ID, user.SessionEpoch); err != nil {
		s.log.Error("start session", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	s.audit(r, "login", user.ID)
	if isSafeRedirect(pending.Next) {
		http.Redirect(w, r, pending.Next, http.StatusSeeOther) // #nosec G710 -- validated by isSafeRedirect
		return
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleSecuritySettings(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data := s.newPageData(r)
	s.render(w, r, http.StatusOK, "security_settings.html", data)
}

// handleTOTPStart begins authenticator enrollment after reauthentication: it
// stores a pending encrypted secret and shows its QR code and manual code.
func (s *Server) handleTOTPStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user := userFrom(r)
	if user.TOTPEnabled {
		sessionFrom(r).AddFlash("info", "Two-factor authentication is already enabled.")
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	// Enrolling a factor locks every other session out and decides who can sign
	// in from now on, so a session cookie alone is not enough: whoever holds a
	// stolen cookie could otherwise bind their own authenticator and take the
	// account from its owner.
	switch s.reauthenticate(w, r, user.ID) {
	case reauthOK:
	case reauthFailed:
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	default:
		return
	}
	issuer := s.totpIssuer()
	key, err := totp.Generate(totp.GenerateOpts{
		Issuer: issuer, AccountName: user.Email, Period: 30,
		SecretSize: 20, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
	})
	if err != nil {
		s.log.Error("generate TOTP enrollment", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	encrypted, err := security.SealAccountSecret(s.cfg.SecretKey, key.Secret())
	if err != nil {
		s.log.Error("encrypt TOTP secret", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if err := s.db.SetTOTPPending(r.Context(), user.ID, user.SessionEpoch, encrypted); errors.Is(err, store.ErrStateChanged) {
		// 2FA was enabled, or this session revoked, since the request began.
		sessionFrom(r).AddFlash("info", "Two-factor authentication is already enabled.")
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	} else if err != nil {
		s.log.Error("store TOTP enrollment", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	qrData, err := qr.DataURLPayload(key.URL(), qr.Options{Foreground: "#000000", Background: "#ffffff"})
	if err != nil {
		s.log.Error("render TOTP QR", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	sessionFrom(r).BeginTOTPSetup()
	data := s.newPageData(r)
	data.Data["totp_secret"] = key.Secret()
	data.Data["totp_qr"] = qrData
	s.render(w, r, http.StatusOK, "security_settings.html", data)
}

func (s *Server) handleTOTPConfirm(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, err := s.db.UserByID(r.Context(), userFrom(r).ID)
	// An unfinished setup stays stored, and this handler shows its secret again
	// after a wrong code, so only the session that gave the password in
	// handleTOTPStart may continue it.
	if err != nil || user.TOTPSecret == "" || user.TOTPEnabled || !sessionFrom(r).TOTPSetupActive() {
		sessionFrom(r).AddFlash("warning", "Start two-factor setup before confirming it.")
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	secret, err := security.OpenAccountSecret(s.cfg.SecretKey, user.TOTPSecret)
	if err != nil {
		s.log.Error("decrypt pending TOTP secret", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	step, valid := matchTOTP(secret, r.PostFormValue("code"), time.Now())
	if !valid {
		sessionFrom(r).AddFlash("danger", "The authenticator code was invalid. Check the clock and try again.")
		qrData, qrErr := qr.DataURLPayload(s.totpURL(user, secret), qr.Options{Foreground: "#000000", Background: "#ffffff"})
		if qrErr != nil {
			s.log.Error("render pending TOTP QR", "error", qrErr)
			s.renderError(w, r, http.StatusInternalServerError)
			return
		}
		data := s.newPageData(r)
		data.Data["totp_secret"] = secret
		data.Data["totp_qr"] = qrData
		s.render(w, r, http.StatusOK, "security_settings.html", data)
		return
	}
	codes, err := security.GenerateRecoveryCodes(10)
	if err != nil {
		s.log.Error("generate recovery codes", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	hashes := make([]string, len(codes))
	for i, code := range codes {
		hashes[i] = security.RecoveryCodeHash(s.cfg.SecretKey, code)
	}
	// Activation is bound to the exact secret the code was checked against and
	// records the step, so the enrollment code cannot also be used to log in.
	err = s.db.EnableTOTP(r.Context(), user.ID, user.TOTPSecret, step, hashes)
	if errors.Is(err, store.ErrStateChanged) {
		// The pending secret was replaced, 2FA was enabled by another request,
		// or this code was already used.
		sessionFrom(r).AddFlash("warning", "Two-factor setup changed while confirming. Start setup again.")
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	if err != nil {
		s.log.Error("enable TOTP", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	// Enabling 2FA revoked every existing session; keep this one.
	if err := s.relogin(r, user.ID); err != nil {
		s.log.Error("refresh session after enabling TOTP", "user", user.ID, "error", err)
	}
	s.audit(r, "totp_enabled", user.ID)
	user.TOTPEnabled = true
	data := s.newPageData(r)
	data.User = user
	data.Data["recovery_codes"] = codes
	s.render(w, r, http.StatusOK, "security_settings.html", data)
}

// handleTOTPDisable removes the second factor after reauthentication with the
// password and a current authenticator or recovery code.
func (s *Server) handleTOTPDisable(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	user, err := s.db.UserByID(r.Context(), userFrom(r).ID)
	if err != nil {
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if !user.TOTPEnabled {
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	switch s.reauthenticate(w, r, user.ID) {
	case reauthOK:
	case reauthFailed:
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	default:
		return
	}
	if err := s.db.DisableTOTP(r.Context(), user.ID); err != nil {
		s.log.Error("disable TOTP", "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	if err := s.relogin(r, user.ID); err != nil {
		s.log.Error("refresh session after disabling TOTP", "user", user.ID, "error", err)
	}
	s.audit(r, "totp_disabled", user.ID)
	sessionFrom(r).AddFlash("success", "Two-factor authentication disabled.")
	http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
}

// handleChangePassword replaces the account password after reauthentication
// and signs out every other session, locking out whoever knew the old one.
func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	user, sess := userFrom(r), sessionFrom(r)
	// Checked before reauthentication, which spends a one-time code.
	newPassword := r.PostFormValue("new_password")
	if msg := passwordProblem(newPassword); msg != "" {
		sess.AddFlash("danger", "New password: "+msg)
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	}
	switch s.reauthenticate(w, r, user.ID) {
	case reauthOK:
	case reauthFailed:
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	default:
		return
	}
	hash, err := security.GeneratePasswordHash(newPassword)
	var epoch int64
	if err == nil {
		epoch, err = s.db.ChangePassword(r.Context(), user.ID, user.SessionEpoch, hash)
	}
	if errors.Is(err, store.ErrStateChanged) {
		// Sessions were revoked while this request ran, this one included.
		sess.Logout()
		sess.AddFlash("warning", "Your sessions changed while saving. Log in and try again.")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if err != nil {
		s.log.Error("change password", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	s.audit(r, "password_changed", user.ID)
	// The epoch this change produced, not whatever is stored by now. Login
	// signs the session out when it fails; the password is changed either way,
	// so say so rather than report an error.
	if err := sess.Login(user.ID, epoch); err != nil {
		s.log.Error("refresh session after password change", "user", user.ID, "error", err)
		sess.AddFlash("success", "Password changed. Log in with the new password.")
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	sess.AddFlash("success", "Password changed. Your other sessions were signed out.")
	http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
}

// handleDeleteAccount erases the account, its links and their analytics after
// reauthentication.
func (s *Server) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	user, sess := userFrom(r), sessionFrom(r)
	switch s.reauthenticate(w, r, user.ID) {
	case reauthOK:
	case reauthFailed:
		http.Redirect(w, r, "/settings/security", http.StatusSeeOther)
		return
	default:
		return
	}
	if err := s.db.DeleteUser(r.Context(), user.ID); err != nil {
		s.log.Error("delete account", "user", user.ID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return
	}
	s.audit(r, "account_deleted", user.ID)
	sess.Logout()
	sess.AddFlash("info", "Your account, its links and their statistics were deleted.")
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// audit records a security-relevant account event. ANONYMIZE_LOGS masks the
// address like any other.
func (s *Server) audit(r *http.Request, event string, userID int64) {
	s.log.Info("audit", "event", event, "user", userID, "ip", s.geo.ClientIP(r))
}

// reauthResult is the outcome of reauthenticate.
type reauthResult int

const (
	// reauthOK means the caller proved the account credentials.
	reauthOK reauthResult = iota
	// reauthFailed means the proof was wrong; a flash explains why and the
	// caller decides where to send the user.
	reauthFailed
	// reauthHandled means a response (429 or 500) was already written.
	reauthHandled
)

// reauthenticate demands fresh proof of the account's credentials before a
// sensitive change: the current password and, when two-factor authentication
// is enabled, a single-use authenticator or recovery code. A session cookie is
// a bearer token that can be stolen or left behind on a shared machine, so it
// must not by itself be enough to mint new long-lived credentials. Attempts are
// also counted per account, so guessing the password from many addresses runs
// into the same ceiling as the login form.
func (s *Server) reauthenticate(w http.ResponseWriter, r *http.Request, userID int64) reauthResult {
	if !s.allowAccount(w, r, "reauth_account", strconv.FormatInt(userID, 10)) {
		return reauthHandled
	}
	user, err := s.db.UserByID(r.Context(), userID)
	if err != nil {
		s.log.Error("load user for reauthentication", "user", userID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return reauthHandled
	}
	if !security.CheckPasswordHash(user.PasswordHash, r.PostFormValue("password")) {
		s.audit(r, "reauth_failed", userID)
		sessionFrom(r).AddFlash("danger", "The password was incorrect.")
		return reauthFailed
	}
	if !user.TOTPEnabled {
		return reauthOK
	}
	valid, err := s.validateSecondFactor(r, user, r.PostFormValue("code"))
	if err != nil {
		s.log.Error("validate second factor for reauthentication", "user", userID, "error", err)
		s.renderError(w, r, http.StatusInternalServerError)
		return reauthHandled
	}
	if !valid {
		s.audit(r, "reauth_failed", userID)
		sessionFrom(r).AddFlash("danger", "The authenticator or recovery code was invalid.")
		return reauthFailed
	}
	return reauthOK
}

// relogin re-reads the user's session epoch after an action that bumped it, so
// the session performing the action survives the revocation it triggered.
func (s *Server) relogin(r *http.Request, userID int64) error {
	user, err := s.db.UserByID(r.Context(), userID)
	if err != nil {
		return err
	}
	return sessionFrom(r).Login(user.ID, user.SessionEpoch)
}

func (s *Server) validateSecondFactor(r *http.Request, user *store.User, code string) (bool, error) {
	secret, err := security.OpenAccountSecret(s.cfg.SecretKey, user.TOTPSecret)
	if err != nil {
		return false, err
	}
	trimmed := strings.TrimSpace(code)
	if len(trimmed) == 6 && strings.IndexFunc(trimmed, func(r rune) bool { return r < '0' || r > '9' }) == -1 {
		if step, ok := matchTOTP(secret, trimmed, time.Now()); ok {
			// A code is good for one use: replaying it inside its ~90s window
			// (shoulder-surfed, phished, or a second racing request) fails.
			return s.db.ConsumeTOTPStep(r.Context(), user.ID, step)
		}
	}
	hash := security.RecoveryCodeHash(s.cfg.SecretKey, code)
	return s.db.ConsumeRecoveryCode(r.Context(), user.ID, hash)
}

const totpPeriod = 30

var totpOpts = totp.ValidateOpts{
	Period: totpPeriod, Skew: 1, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
}

// matchTOTP checks a code against the current time-step and one either side,
// returning the step it matched so the caller can reject its reuse.
// totp.ValidateCustom applies the same window but does not say which step
// matched.
func matchTOTP(secret, code string, now time.Time) (int64, bool) {
	code = strings.TrimSpace(code)
	if len(code) != int(totpOpts.Digits) {
		return 0, false
	}
	current := now.Unix() / totpPeriod
	for _, step := range []int64{current - 1, current, current + 1} {
		want, err := totp.GenerateCodeCustom(secret, time.Unix(step*totpPeriod, 0), totpOpts)
		if err != nil {
			return 0, false
		}
		if subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return step, true
		}
	}
	return 0, false
}

func (s *Server) totpIssuer() string {
	issuer := "Redrx"
	if host := s.cfg.CanonicalHost(); host != "" {
		issuer += " (" + host + ")"
	}
	return issuer
}

func (s *Server) totpURL(user *store.User, secret string) string {
	issuer := s.totpIssuer()
	query := url.Values{
		"secret":    {secret},
		"issuer":    {issuer},
		"period":    {"30"},
		"digits":    {"6"},
		"algorithm": {"SHA1"},
	}
	u := &url.URL{Scheme: "otpauth", Host: "totp", Path: "/" + issuer + ":" + user.Email, RawQuery: query.Encode()}
	return u.String()
}
