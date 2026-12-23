package server

import (
	"crypto/rand"
	"crypto/subtle"
	"strings"

	"github.com/sammwyy/startship/internal/config"
)

func (a *Server) setupComplete() bool {
	var n int
	return a.store.DB.QueryRow("SELECT count(*) FROM settings WHERE key='setup_completed'").Scan(&n) == nil && n > 0
}

func (a *Server) bootstrapAdmin(username, password string) error {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()

	var n int
	if err := a.store.DB.QueryRow("SELECT count(*) FROM users").Scan(&n); err != nil {
		return err
	}
	if n == 0 && (username == "" || password == "") {
		return a.rotateSetupToken()
	}
	if n == 0 {
		if _, err := a.createUser(username, password); err != nil {
			return err
		}
	} else {
		if a.setupComplete() {
			return nil
		}
		var pending bool
		if err := a.store.DB.QueryRow(`SELECT EXISTS(SELECT 1 FROM users u JOIN role_assignments a ON a.user_id=u.id
			WHERE a.role_id=? AND a.scope=? AND u.must_change_password=1)`, platformAdminRole, scopePlatform).Scan(&pending); err != nil {
			return err
		}
		if pending {
			return nil
		}
	}
	_, err := a.store.DB.Exec(markSetupCompleteSQL, nowStamp())
	return err
}

const markSetupCompleteSQL = "INSERT INTO settings VALUES('setup_completed',?) ON CONFLICT DO NOTHING"

// rotateSetupToken must be called with setupMu held.
func (a *Server) rotateSetupToken() error {
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	for i, raw := range b {
		b[i] = alphabet[int(raw)%len(alphabet)]
	}
	a.setupToken = strings.Join([]string{string(b[:4]), string(b[4:8]), string(b[8:12]), string(b[12:])}, "-")
	return nil
}

var setupTokenNormalizer = strings.NewReplacer("-", "", " ", "")

// validSetupToken must be called with setupMu held.
func (a *Server) validSetupToken(input string) bool {
	return a.setupToken != "" && subtle.ConstantTimeCompare(
		[]byte(setupTokenNormalizer.Replace(strings.ToUpper(input))),
		[]byte(setupTokenNormalizer.Replace(a.setupToken)),
	) == 1
}

func (a *Server) setupDashboardSettings(settings config.Daemon) config.Daemon {
	a.setupMu.Lock()
	defer a.setupMu.Unlock()
	if a.setupToken != "" && !a.setupComplete() && !settings.DashboardListenExplicit {
		settings.DashboardListen = []string{":" + config.DefaultDashboardPort}
	}
	return settings
}
